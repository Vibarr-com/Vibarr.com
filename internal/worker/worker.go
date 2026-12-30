package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/creators"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/email"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/importer"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/scheduler"
	"github.com/vibarr/vibarr/internal/webhooks"
)

type Status struct {
	Running           bool    `json:"running"`
	JobsProcessed     int64   `json:"jobs_processed"`
	JobsFailed        int64   `json:"jobs_failed"`
	LastSweepAt       string  `json:"last_sweep_at"`
	LowDiskBrakeOn    bool    `json:"low_disk_brake_on"`
	FreeDiskGB        float64 `json:"free_disk_gb"`
	WebhooksSent      int64   `json:"webhooks_sent"`
	WebhooksDropped   int64   `json:"webhooks_dropped"`
	WebhookQueueDepth int     `json:"webhook_queue_depth"`
}

// Engine runs Vibarr's durable background job processor, periodic health sweeps,
// Low-Disk Safety Brake monitor, and live outbound webhook dispatcher.
type Engine struct {
	dbm          *db.Manager
	queue        *jobs.Queue
	bus          *events.Bus
	indexers     *indexers.Service
	webhooks     *webhooks.Service
	emailSvc     *email.Service
	hookSink     WebhookSink
	whq          *webhookQueue
	downloads    *downloads.Service
	creators     *creators.Service
	cleanup      *cleanup.Service
	scheduler    *scheduler.Engine
	hunt         atomic.Pointer[hunt.Service]
	importer     atomic.Pointer[importer.Service]
	transcoder   *media.TranscodeStore
	runner       media.Runner
	configDir    string
	pathResolver func(context.Context) (stagingDir, mediaDir string)

	tcMu          sync.Mutex
	tcRunning     map[int64]context.CancelCauseFunc
	tcActivePaths map[string]struct{}
	tcSlotBusy    map[string]int
	tcInflight    atomic.Int32
	tcParallel    atomic.Int32
	paused        atomic.Bool
	lastMaintUnix atomic.Int64
	// lastIntegrityUnix is when the database files were last verified (boot counts as the first time).
	lastIntegrityUnix atomic.Int64

	// archiveDiskPoll is how often a running channel download re-checks the low-disk brake.
	archiveDiskPoll time.Duration

	// lanes tracks every background lane and in-flight transcode so Shutdown can wait for
	// child processes (ffmpeg / yt-dlp) to be stopped before the daemon exits.
	lanes sync.WaitGroup

	mu      sync.RWMutex
	baseCtx context.Context
	status  Status
}

var (
	ErrUserCancelled    = errors.New("cancelled by owner")
	ErrMaintenancePause = errors.New("paused for maintenance")
	ErrLowDisk          = errors.New("cancelled: low disk safety brake activated")
	ErrStalled          = errors.New("cancelled: ffmpeg made no progress for 10 minutes")
)

func NewEngine(dbm *db.Manager, queue *jobs.Queue, bus *events.Bus, idx *indexers.Service, wh *webhooks.Service, dl *downloads.Service, configDir string) *Engine {
	return &Engine{
		dbm:           dbm,
		queue:         queue,
		bus:           bus,
		indexers:      idx,
		webhooks:      wh,
		downloads:     dl,
		runner:        media.DefaultRunner(),
		tcRunning:     map[int64]context.CancelCauseFunc{},
		tcActivePaths: map[string]struct{}{},
		tcSlotBusy:    map[string]int{},
		configDir:     configDir,

		archiveDiskPoll: 30 * time.Second,
	}
}

func (e *Engine) SetTranscoder(store *media.TranscodeStore, rn media.Runner) {
	e.transcoder = store
	if rn.FFmpeg != "" || rn.FFprobe != "" {
		e.runner = rn
	}
}

func (e *Engine) SetPathResolver(fn func(context.Context) (stagingDir, mediaDir string)) {
	e.mu.Lock()
	e.pathResolver = fn
	e.mu.Unlock()
}

func (e *Engine) SetEmail(svc *email.Service) {
	e.mu.Lock()
	e.emailSvc = svc
	e.mu.Unlock()
}

func (e *Engine) CancelTranscode(id int64) bool {
	e.tcMu.Lock()
	cancel, ok := e.tcRunning[id]
	e.tcMu.Unlock()
	if ok && cancel != nil {
		cancel(ErrUserCancelled)
		return true
	}
	return false
}

func (e *Engine) CancelAllTranscodes() {
	e.cancelAllTranscodesWith(ErrUserCancelled)
}

func (e *Engine) cancelAllTranscodesWith(cause error) {
	e.tcMu.Lock()
	cancels := make([]context.CancelCauseFunc, 0, len(e.tcRunning))
	for _, fn := range e.tcRunning {
		cancels = append(cancels, fn)
	}
	e.tcMu.Unlock()
	for _, fn := range cancels {
		if fn != nil {
			fn(cause)
		}
	}
}

// Pause halts background job/scheduler ticks and interrupts active transcodes for requeueing (used during safe DB restore).
func (e *Engine) Pause() {
	e.paused.Store(true)
	e.cancelAllTranscodesWith(ErrMaintenancePause)
}

// Resume restarts background job/scheduler ticks after a paused maintenance operation.
func (e *Engine) Resume() {
	e.paused.Store(false)
}

func (e *Engine) IsPaused() bool {
	return e.paused.Load()
}

func (e *Engine) SetCreators(c *creators.Service) {
	e.creators = c
}

func (e *Engine) SetHunt(h *hunt.Service) {
	e.hunt.Store(h)
}

func (e *Engine) SetImporter(imp *importer.Service) {
	e.importer.Store(imp)
	if e.downloads != nil {
		e.downloads.SetNativeFinishedHook(func() { e.startImportSweep(context.Background()) })
	}
}

// startImportSweep launches a background import sweep unless the worker is paused or automatic
// import is switched off. It reports "off", "started" or "busy".
func (e *Engine) startImportSweep(ctx context.Context) string {
	imp := e.importer.Load()
	if imp == nil || e.IsPaused() || !e.readSettingBool(ctx, "auto_import_enabled", true) {
		return "off"
	}
	e.mu.RLock()
	bctx := e.baseCtx
	e.mu.RUnlock()
	if bctx == nil {
		bctx = context.Background()
	}
	return imp.SweepAsync(bctx)
}

func (e *Engine) readSettingBool(ctx context.Context, key string, fallback bool) bool {
	return e.dbm.GeneralBool(ctx, key, fallback)
}

// SetWebhookSink overrides the outbound webhook sink (primarily for unit tests).
func (e *Engine) SetWebhookSink(sink WebhookSink) {
	e.mu.Lock()
	e.hookSink = sink
	e.mu.Unlock()
}

var autoBackupRe = regexp.MustCompile(`^vibarr_auto_\d{8}_\d{6}(?:_[0-9a-f]{8})?\.db$`)

// SetScheduler attaches the persistent scheduler & cleanup service and registers all 6 built-in runners.
func (e *Engine) SetScheduler(sched *scheduler.Engine, cl *cleanup.Service) {
	e.scheduler = sched
	e.cleanup = cl
	if sched == nil {
		return
	}

	sched.Register("disk_sweep", func(ctx context.Context, _ map[string]any) (string, bool, error) {
		st := e.RunDiskSweep(ctx)
		impState := "idle"
		if e.downloads == nil || e.downloads.HasEnabledDownloadClients(ctx) {
			impState = e.startImportSweep(ctx)
		} else if active, err := e.downloads.ListActiveDownloads(ctx); err == nil && len(active) > 0 {
			impState = e.startImportSweep(ctx)
		}
		if e.downloads != nil && (e.downloads.HasEnabledNativeUsenet(ctx) || e.downloads.NativeEngineRestored()) {
			e.downloads.PruneFailedNativeJobs(ctx, time.Now(), failedJobRetention)
		}
		return fmt.Sprintf("free=%.1f GB brake=%v import=%s", st.FreeDiskGB, st.LowDiskBrakeOn, impState), false, nil
	}, 2*time.Minute)

	sched.Register("swaparr_sweep", func(ctx context.Context, _ map[string]any) (string, bool, error) {
		if e.downloads == nil || !e.downloads.GetSwaparrConfig(ctx).Enabled {
			return "swaparr disabled", true, nil
		}
		sw := e.RunSwaparr(ctx)
		return fmt.Sprintf("checked=%d stalled=%d swapped=%d removed=%d errors=%d", sw.Checked, sw.Stalled, sw.Swapped, sw.RemovedClient, len(sw.Errors)), false, nil
	}, 5*time.Minute)

	sched.Register("verified_backup", func(ctx context.Context, payload map[string]any) (string, bool, error) {
		// Backups are written to the settings drive; a full media or download drive must not stop them.
		if diagnostics.CheckDiskFloor(e.configDir, "", "", e.readDiskFloorGB(ctx)).BrakeOn {
			return "skipped: low disk safety brake active", true, nil
		}
		backupsDir := filepath.Join(e.configDir, "backups")
		name, sz, err := e.dbm.CreateVerifiedBackup(ctx, backupsDir, "auto")
		if err != nil {
			slog.Error("scheduled backup failed", "err", err)
			e.publishAlarm(ctx, "system.backup_failed", map[string]any{"error": err.Error(), "auto": true}, "backup", "auto")
			return "", false, err
		}
		keepLast := int(payloadInt64(payload, "keep_last"))
		if keepLast <= 0 {
			keepLast = 7
		} else if keepLast > 100 {
			keepLast = 100
		}
		e.pruneAutoBackups(backupsDir, keepLast)
		if mcfg := backup.LoadMirrorConfig(ctx, e.dbm); mcfg.Enabled && mcfg.HasPassphrase && mcfg.TargetDir != "" {
			if mres, merr := backup.SyncEncryptedMirror(ctx, e.dbm, e.configDir, backupsDir, config.Version, mcfg); merr != nil {
				slog.Warn("encrypted backup mirror sync failed", "err", merr)
			} else if e.bus != nil {
				_, _ = e.bus.Publish(ctx, "system.backup_mirrored", map[string]any{"filename": mres.Filename, "size_bytes": mres.SizeBytes, "auto": true}, "backup", mres.Filename)
			}
		}
		if e.bus != nil {
			_, _ = e.bus.Publish(ctx, "system.backup_created", map[string]any{"filename": name, "size_bytes": sz, "auto": true}, "backup", name)
		}
		return fmt.Sprintf("created %s (%d KB)", name, sz/1024), false, nil
	}, 30*time.Minute)

	sched.Register("smart_cleanup", func(ctx context.Context, payload map[string]any) (string, bool, error) {
		if e.cleanup == nil {
			return "cleanup service not attached", true, nil
		}
		if !e.readSettingBool(ctx, "module_cleanup", true) {
			// Deleting a title with its files works without the tool, so its recycle bin still has to empty.
			n, _, err := e.cleanup.PurgeExpiredRemovedTitles(ctx)
			if err != nil {
				return "", false, err
			}
			if n == 0 {
				return "cleanup disabled", true, nil
			}
			return fmt.Sprintf("%d expired recycle bin file(s) deleted", n), false, nil
		}
		cp := cleanup.SchedPayload{DryRun: true}
		if raw, err := json.Marshal(payload); err == nil {
			// Default DryRun=true unless payload explicitly sets dry_run=false
			var tmp struct {
				DryRun  *bool   `json:"dry_run"`
				RuleIDs []int64 `json:"rule_ids"`
			}
			if json.Unmarshal(raw, &tmp) == nil {
				if tmp.DryRun != nil {
					cp.DryRun = *tmp.DryRun
				}
				cp.RuleIDs = tmp.RuleIDs
			}
		}
		summary, err := e.cleanup.RunScheduled(ctx, cp)
		return summary, false, err
	}, 60*time.Minute)

	sched.Register("creator_sync", func(ctx context.Context, _ map[string]any) (string, bool, error) {
		if e.creators == nil || !e.readSettingBool(ctx, "module_creators", true) {
			return "creators disabled", true, nil
		}
		list, err := e.creators.List(ctx, nil)
		if err != nil {
			return "", false, err
		}
		if len(list) == 0 {
			return "no channels followed", true, nil
		}
		day := time.Now().UTC().Format("20060102")
		queued := 0
		for _, ch := range list {
			if !ch.Monitored {
				continue
			}
			_, qerr := e.queue.Enqueue(ctx, "channel.sync",
				map[string]any{"title_id": ch.ID, "origin": "scheduler.creator_sync"},
				2, fmt.Sprintf("sched-sync:%d:%s", ch.ID, day))
			if qerr == nil {
				queued++
			}
		}
		return fmt.Sprintf("queued %d channel sync(s)", queued), false, nil
	}, 5*time.Minute)

	sched.Register("missing_hunt", func(ctx context.Context, payload map[string]any) (string, bool, error) {
		h := e.hunt.Load()
		if h == nil {
			return "hunt service not attached", true, nil
		}
		if e.IsPaused() {
			return "skipped: queue paused", true, nil
		}
		if e.Snapshot().LowDiskBrakeOn {
			return "skipped: low disk safety brake active", true, nil
		}
		if qStart, qEnd, ok := parseQuietHours(payload); ok {
			nowLocal := time.Now().In(sched.Location())
			if inQuietHours(nowLocal.Hour(), qStart, qEnd) {
				return fmt.Sprintf("skipped: quiet hours active (%02d:00–%02d:00)", qStart, qEnd), true, nil
			}
		}
		opts := hunt.AutoHuntOptions{
			DryRun:          true,
			MaxItems:        3,
			Source:          "missing_hunt",
			MinRetryHours:   6,
			MaxActiveQueue:  10,
			DailyDownloadGB: 0,
			SearchDelay:     2 * time.Second,
		}
		if _, hasKey := payload["search_delay_ms"]; hasKey {
			ms := payloadInt64(payload, "search_delay_ms")
			if ms < 0 {
				ms = 0
			}
			if ms > 15000 {
				ms = 15000
			}
			opts.SearchDelay = time.Duration(ms) * time.Millisecond
		}
		if v, ok := payload["dry_run"].(bool); ok {
			opts.DryRun = v
		}
		if v, ok := payload["include_upgrades"].(bool); ok {
			opts.IncludeUpgrades = v
		}
		if n := payloadInt64(payload, "max_items_per_run"); n > 0 {
			if n > 10 {
				n = 10
			}
			opts.MaxItems = int(n)
		}
		if _, hasKey := payload["min_retry_hours"]; hasKey {
			n := payloadInt64(payload, "min_retry_hours")
			if n < 0 {
				n = 0
			}
			if n > 720 {
				n = 720
			}
			opts.MinRetryHours = int(n)
		}
		if _, hasKey := payload["max_active_queue"]; hasKey {
			n := payloadInt64(payload, "max_active_queue")
			if n < 0 {
				n = 0
			}
			if n > 500 {
				n = 500
			}
			opts.MaxActiveQueue = int(n)
		}
		if _, hasKey := payload["daily_download_gb"]; hasKey {
			n := payloadInt64(payload, "daily_download_gb")
			if n < 0 {
				n = 0
			}
			if n > 100000 {
				n = 100000
			}
			opts.DailyDownloadGB = int(n)
		}
		if ondemand.LoadConfig(ctx, e.dbm).DeliveryMode == ondemand.DeliveryModeOnDemand {
			return "skipped: zero-storage on-demand mode", true, nil
		}
		rep, err := h.AutoHunt(ctx, opts)
		if errors.Is(err, hunt.ErrNoIndexers) {
			return "skipped: no enabled indexers", true, nil
		}
		if err != nil {
			return "", false, err
		}
		return rep.Summary(), rep.Skipped || rep.Searched == 0, nil
	}, 20*time.Minute)
}

// parseQuietHours reads optional quiet_start_hour and quiet_end_hour (0..23) from a schedule payload.
// Returns ok=false when unset, negative, out of range, or equal (disabled).
func parseQuietHours(payload map[string]any) (startHour, endHour int, ok bool) {
	if payload == nil {
		return 0, 0, false
	}
	if _, hasStart := payload["quiet_start_hour"]; !hasStart {
		return 0, 0, false
	}
	if _, hasEnd := payload["quiet_end_hour"]; !hasEnd {
		return 0, 0, false
	}
	s := int(payloadInt64(payload, "quiet_start_hour"))
	e := int(payloadInt64(payload, "quiet_end_hour"))
	if s < 0 || s > 23 || e < 0 || e > 23 || s == e {
		return 0, 0, false
	}
	return s, e, true
}

// inQuietHours reports whether hour (0..23) falls within [startHour, endHour), supporting
// both same-day windows (e.g. 18..23) and overnight wrap-around windows (e.g. 22..6).
func inQuietHours(hour, startHour, endHour int) bool {
	if startHour == endHour {
		return false
	}
	if startHour < endHour {
		return hour >= startHour && hour < endHour
	}
	return hour >= startHour || hour < endHour
}

// keepBackupDays is how many days keep their newest automatic backup whatever keep_last says, so
// running the backup many times in a row cannot push out every older copy.
const keepBackupDays = 7

func (e *Engine) pruneAutoBackups(backupsDir string, keepLast int) {
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return
	}
	var autos []string
	for _, de := range entries {
		if !de.IsDir() && autoBackupRe.MatchString(de.Name()) {
			autos = append(autos, de.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(autos)))
	days := map[string]bool{}
	for i, name := range autos {
		day := name[len("vibarr_auto_"):][:8]
		newestOfDay := !days[day]
		days[day] = true
		if i < keepLast || (newestOfDay && len(days) <= keepBackupDays) {
			continue
		}
		_ = os.Remove(filepath.Join(backupsDir, name))
	}
}

func (e *Engine) Snapshot() Status {
	e.mu.RLock()
	s := e.status
	q := e.whq
	e.mu.RUnlock()
	if q != nil {
		s.WebhooksSent = q.sent.Load()
		s.WebhooksDropped = q.dropped.Load()
		s.WebhookQueueDepth = len(q.ch)
	}
	return s
}

// SetDiskStatusForTest overrides cached disk brake telemetry in deterministic tests.
func (e *Engine) SetDiskStatusForTest(brakeOn bool, freeGB float64) {
	e.mu.Lock()
	e.status.LowDiskBrakeOn = brakeOn
	e.status.FreeDiskGB = freeGB
	e.mu.Unlock()
}

// Start launches the job worker loop, dedicated creator archive lane, dedicated ffmpeg transcode lane, persistent scheduler loop, and live webhook listener.
func (e *Engine) Start(ctx context.Context) {
	e.mu.Lock()
	e.baseCtx = ctx
	e.status.Running = true
	e.mu.Unlock()

	// Clear any creator_channels stuck in 'syncing'/'archiving' from an unclean shutdown/restart.
	if e.dbm != nil && e.dbm.Main != nil {
		var stuck int
		if e.dbm.ReadMain().QueryRowContext(ctx,
			"SELECT 1 FROM creator_channels WHERE sync_state IN ('syncing', 'archiving') LIMIT 1",
		).Scan(&stuck) == nil && stuck == 1 {
			_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx,
					"UPDATE creator_channels SET sync_state = 'idle', last_error = 'Interrupted by server restart — click Sync or Archive to retry' WHERE sync_state IN ('syncing', 'archiving')",
				)
				return err
			})
		}
	}

	for _, lane := range []func(context.Context){
		e.runWebhookBridge, e.runEmailBridge, e.runJobLoop,
		e.runArchiveLane, e.runTranscodeLane, e.runSchedulerLoop, e.runImportWatch,
		func(c context.Context) {
			if e.downloads != nil {
				safely("cinema-priority", func() { e.downloads.CinemaPriority().Run(c, 5*time.Second) })
			}
		},
	} {
		e.lanes.Add(1)
		go func(run func(context.Context)) {
			defer e.lanes.Done()
			run(ctx)
		}(lane)
	}
}

// Shutdown waits (up to timeout) for every lane, in-flight transcode/archive job and scheduled
// task to return after the Start context was cancelled. Their exec contexts are cancelled at that
// point, so waiting here guarantees ffmpeg / yt-dlp process groups are killed and reaped instead of
// being orphaned when the process exits. Returns false if the timeout elapsed first.
func (e *Engine) Shutdown(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		e.lanes.Wait()
		if e.scheduler != nil {
			e.scheduler.Wait()
		}
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

const maxOverflowReplayPages = 5

func (e *Engine) latestEventID(ctx context.Context) (int64, bool) {
	if e.bus == nil || e.dbm == nil || e.dbm.Activity == nil {
		return 0, false
	}
	evts, err := e.bus.ListLatest(ctx, 1)
	if err != nil {
		return 0, false
	}
	if len(evts) == 0 {
		return 0, true
	}
	return evts[0].ID, true
}

func (e *Engine) replayPersistedEvents(ctx context.Context, lastID *int64, handle func(events.Event)) {
	if e.bus == nil || e.dbm == nil || e.dbm.Activity == nil {
		return
	}
	for page := 0; page < maxOverflowReplayPages; page++ {
		if ctx.Err() != nil {
			return
		}
		evts, err := e.bus.ListRecent(ctx, *lastID, 200)
		if err != nil || len(evts) == 0 {
			return
		}
		for _, ev := range evts {
			if ev.ID > 0 {
				if ev.ID <= *lastID {
					continue
				}
				*lastID = ev.ID
			}
			handle(ev)
		}
		if len(evts) < 200 {
			return
		}
	}
}

func (e *Engine) runWebhookBridge(ctx context.Context) {
	e.mu.RLock()
	sink := e.hookSink
	e.mu.RUnlock()
	if sink == nil {
		sink = e.webhooks
	}
	if e.bus == nil || sink == nil {
		return
	}

	lastID, hasBaseline := e.latestEventID(ctx)
	q := newWebhookQueue(sink, webhookQueueCap)
	e.mu.Lock()
	e.whq = q
	e.mu.Unlock()
	q.start(ctx, webhookWorkers)
	defer q.wait()

	dispatch := func(ev events.Event) {
		if !webhooks.IsDispatchable(ev.Type) {
			return
		}
		q.offer(webhookJob{
			typ:  ev.Type,
			data: maps.Clone(ev.Data),
		})
	}

	for {
		ch, cancel := e.bus.Subscribe()
		if hasBaseline || lastID > 0 {
			e.replayPersistedEvents(ctx, &lastID, dispatch)
		}
		e.drainWebhookChannel(ctx, ch, &lastID, dispatch)
		cancel()
		if ctx.Err() != nil {
			return
		}
		// Bus closed our channel after an event burst; resubscribe and replay any missed persisted events.
		log.Printf("[worker] webhook subscriber overflowed; resubscribing")
		t := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (e *Engine) runEmailBridge(ctx context.Context) {
	e.mu.RLock()
	svc := e.emailSvc
	e.mu.RUnlock()
	if e.bus == nil || svc == nil || e.dbm == nil || e.dbm.Main == nil {
		return
	}
	lastID, hasBaseline := e.latestEventID(ctx)
	ch, cancel := e.bus.Subscribe()
	defer func() {
		if cancel != nil {
			cancel()
		}
	}()

	// Bounded non-blocking buffer so slow SMTP handshakes can never stall the main event bus.
	jobsCh := make(chan events.Event, 64)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-jobsCh:
				if !ok {
					return
				}
				safely("email", func() { e.dispatchRequestEmail(ctx, svc, ev) })
			}
		}
	}()
	defer func() {
		close(jobsCh)
		wg.Wait()
	}()

	enqueueEmail := func(ev events.Event) {
		switch ev.Type {
		case "request.approved", "request.denied", "request.created":
			select {
			case jobsCh <- ev:
			default:
				log.Printf("[worker] email queue full; dropping %s notification", ev.Type)
			}
		}
	}

	if hasBaseline || lastID > 0 {
		e.replayPersistedEvents(ctx, &lastID, enqueueEmail)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				cancel()
				cancel = nil
				log.Printf("[worker] email subscriber overflowed; resubscribing")
				t := time.NewTimer(100 * time.Millisecond)
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
				ch, cancel = e.bus.Subscribe()
				if hasBaseline || lastID > 0 {
					e.replayPersistedEvents(ctx, &lastID, enqueueEmail)
				}
				continue
			}
			if ev.ID > 0 {
				if ev.ID <= lastID {
					continue
				}
				lastID = ev.ID
			}
			enqueueEmail(ev)
		}
	}
}

func (e *Engine) dispatchRequestEmail(ctx context.Context, svc *email.Service, ev events.Event) {
	if !svc.IsEnabled(ctx) {
		return
	}
	var status string
	switch ev.Type {
	case "request.approved":
		status = "approved"
	case "request.denied":
		status = "denied"
	case "request.created":
		status = "created"
	default:
		return
	}

	var reqID int64
	if ev.Entity != nil {
		reqID, _ = strconv.ParseInt(strings.TrimSpace(ev.Entity["id"]), 10, 64)
	}
	var (
		userID      int64
		requestedBy string
		mediaType   string
		title       string
		year        int
		notes       string
	)
	if reqID > 0 {
		_ = e.dbm.Main.QueryRowContext(
			ctx,
			"SELECT user_id, requested_by, media_type, title, year, notes FROM requests WHERE id = ?",
			reqID,
		).Scan(&userID, &requestedBy, &mediaType, &title, &year, &notes)
	}
	if title == "" {
		if t, ok := ev.Data["title"].(string); ok {
			title = t
		}
	}
	if requestedBy == "" {
		if b, ok := ev.Data["by"].(string); ok {
			requestedBy = b
		}
	}

	var recipientEmail string
	if status == "created" {
		// Notify an active owner's email if set on their user record.
		_ = e.dbm.Main.QueryRowContext(
			ctx,
			"SELECT email FROM users WHERE role = 'owner' AND disabled = 0 AND email != '' ORDER BY id ASC LIMIT 1",
		).Scan(&recipientEmail)
	} else {
		if userID > 0 {
			_ = e.dbm.Main.QueryRowContext(ctx, "SELECT email FROM users WHERE id = ?", userID).Scan(&recipientEmail)
		}
		if recipientEmail == "" && requestedBy != "" {
			_ = e.dbm.Main.QueryRowContext(ctx, "SELECT email FROM users WHERE lower(username) = lower(?)", requestedBy).Scan(&recipientEmail)
		}
	}
	recipientEmail = strings.TrimSpace(recipientEmail)
	if recipientEmail == "" {
		return
	}

	instanceName := "Vibarr"
	var rawName string
	if e.dbm.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'instance_name'").Scan(&rawName) == nil {
		var parsed string
		if json.Unmarshal([]byte(rawName), &parsed) == nil && strings.TrimSpace(parsed) != "" {
			instanceName = strings.TrimSpace(parsed)
		}
	}

	sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := svc.SendRequestStatus(sendCtx, email.RequestEmail{
		To:           recipientEmail,
		Username:     requestedBy,
		InstanceName: instanceName,
		Title:        title,
		Year:         year,
		MediaType:    mediaType,
		Status:       status,
		Notes:        notes,
	}); err != nil {
		log.Printf("[worker] request %s email failed: %s", status, email.SanitizeError(err))
	}
}

func (e *Engine) drainWebhookChannel(ctx context.Context, src <-chan events.Event, lastID *int64, dispatch func(events.Event)) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-src:
			if !ok {
				return
			}
			if lastID != nil && ev.ID > 0 {
				if ev.ID <= *lastID {
					continue
				}
				*lastID = ev.ID
			}
			dispatch(ev)
		}
	}
}

// pumpWebhooks drains src at memory speed into a bounded worker queue so slow outbound
// webhook HTTP calls can never back up or silently drop events on the main event bus.
func (e *Engine) pumpWebhooks(ctx context.Context, src <-chan events.Event) {
	e.mu.RLock()
	sink := e.hookSink
	e.mu.RUnlock()
	if sink == nil {
		if e.webhooks == nil {
			return
		}
		sink = e.webhooks
	}
	q := newWebhookQueue(sink, webhookQueueCap)
	e.mu.Lock()
	e.whq = q
	e.mu.Unlock()

	q.start(ctx, webhookWorkers)
	defer func() {
		close(q.ch)
		q.wait()
	}()

	e.drainWebhookChannel(ctx, src, nil, func(ev events.Event) {
		if !webhooks.IsDispatchable(ev.Type) {
			return
		}
		q.offer(webhookJob{
			typ:  ev.Type,
			data: maps.Clone(ev.Data),
		})
	})
}

func (e *Engine) runJobLoop(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			e.mu.Lock()
			e.status.Running = false
			e.mu.Unlock()
			return
		case <-ticker.C:
			if !e.IsPaused() {
				safely("jobs", func() { e.ProcessOne(ctx) })
			}
		}
	}
}

// failedJobRetention is how long a failed built-in Usenet job keeps its files in staging, so it
// can still be inspected or imported by hand, before it is cleaned up.
const failedJobRetention = 24 * time.Hour

// importWatchInterval is how often finished downloads are looked for while any are in flight.
// The scheduled disk sweep remains the fallback when nothing is being tracked.
const importWatchInterval = time.Minute

func (e *Engine) runImportWatch(ctx context.Context) {
	ticker := time.NewTicker(importWatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			safely("import-watch", func() { e.importWatchTick(ctx) })
		}
	}
}

// importWatchTick starts an import sweep when at least one tracked download is still in flight,
// so download clients are never polled while there is nothing to import. It reports "idle",
// "off", "started" or "busy".
func (e *Engine) importWatchTick(ctx context.Context) string {
	if e.downloads == nil || e.importer.Load() == nil || !e.readSettingBool(ctx, "auto_import_enabled", true) {
		return "off"
	}
	active, err := e.downloads.ListActiveDownloads(ctx)
	if err != nil || len(active) == 0 {
		return "idle"
	}
	return e.startImportSweep(ctx)
}

func (e *Engine) runSchedulerLoop(ctx context.Context) {
	if e.scheduler == nil {
		e.RunDiskSweep(ctx)
		return
	}
	e.scheduler.SetBaseContext(ctx)
	_ = e.scheduler.RecoverOnBoot(ctx)
	if err := e.scheduler.SeedDefaults(ctx); err != nil {
		log.Printf("[worker] scheduler seed error: %v", err)
	}
	safely("scheduler", func() { e.scheduler.Tick(ctx) })

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !e.IsPaused() {
				safely("scheduler", func() { e.scheduler.Tick(ctx) })
			}
		}
	}
}

// databaseIntegrityInterval is how often a running server re-verifies its database files.
const databaseIntegrityInterval = 24 * time.Hour

// CheckDatabaseIntegrity verifies both database files without blocking normal queries. A damaged file is
// logged and raised as a system.db_integrity_failed event so it is seen long before the next restart.
func (e *Engine) CheckDatabaseIntegrity(ctx context.Context) db.IntegrityReport {
	rep := e.dbm.CheckIntegrity(ctx)
	for _, f := range []struct{ name, problem string }{{"vibarr.db", rep.MainProblem}, {"activity.db", rep.ActivityProblem}} {
		if f.problem == "" {
			continue
		}
		detail := f.problem
		if len(detail) > 500 {
			detail = detail[:500]
		}
		slog.Error("database integrity check failed", "database", f.name, "detail", detail)
		e.publishAlarm(ctx, "system.db_integrity_failed", map[string]any{"database": f.name, "detail": detail}, "system", "sqlite")
	}
	return rep
}

// publishAlarm still sends the event when it cannot be saved: a full drive or a damaged activity
// database is often the very problem it reports.
func (e *Engine) publishAlarm(ctx context.Context, eventType string, data map[string]any, entityKind, entityID string) {
	if e.bus == nil {
		return
	}
	if _, err := e.bus.Publish(ctx, eventType, data, entityKind, entityID); err != nil {
		slog.Warn("alert could not be saved to the activity history", "event", eventType, "err", err)
		e.bus.PublishEphemeral(eventType, data, entityKind, entityID)
	}
}

const maintenanceInterval = 6 * time.Hour

// maintenanceStartDelay keeps start-up light: an overdue clean-up runs this long after start.
var maintenanceStartDelay = 2 * time.Minute

// initialMaintenanceMark picks the in-memory "last run" time from the one stored in the database, so
// restarts do not postpone the clean-up for ever.
func (e *Engine) initialMaintenanceMark(ctx context.Context, nowUnix int64) int64 {
	interval := int64(maintenanceInterval / time.Second)
	if last, ok := e.dbm.LastMaintenance(ctx); ok {
		if u := last.Unix(); u <= nowUnix && nowUnix-u < interval {
			return u
		}
	}
	return nowUnix - interval + int64(maintenanceStartDelay/time.Second)
}

// RunDiskSweep executes zero-write Low-Disk Safety Brake check & expired job lease reclaim,
// plus throttled (every 6h) SQLite maintenance (expired sessions, old jobs/events, PASSIVE WAL checkpoint).
func (e *Engine) RunDiskSweep(ctx context.Context) Status {
	_, _ = e.queue.ReclaimExpiredLeases(ctx)
	if e.dbm != nil && !e.IsPaused() {
		nowUnix := time.Now().UTC().Unix()
		last := e.lastMaintUnix.Load()
		if last == 0 {
			e.lastMaintUnix.CompareAndSwap(0, e.initialMaintenanceMark(ctx, nowUnix))
			last = e.lastMaintUnix.Load()
		}
		if nowUnix-last >= int64(maintenanceInterval/time.Second) && e.lastMaintUnix.CompareAndSwap(last, nowUnix) {
			_ = e.dbm.Maintain(ctx, time.Now().UTC())
		}
		lastCheck := e.lastIntegrityUnix.Load()
		if lastCheck == 0 {
			// Startup already verified both files.
			e.lastIntegrityUnix.CompareAndSwap(0, nowUnix)
		} else if nowUnix-lastCheck >= int64(databaseIntegrityInterval/time.Second) && e.lastIntegrityUnix.CompareAndSwap(lastCheck, nowUnix) {
			e.CheckDatabaseIntegrity(ctx)
		}
	}
	floorGB := e.readDiskFloorGB(ctx)

	e.mu.RLock()
	resolver := e.pathResolver
	e.mu.RUnlock()

	var stagingDir, mediaDir string
	if resolver != nil {
		stagingDir, mediaDir = resolver(ctx)
	}
	rep := diagnostics.CheckDiskFloor(e.configDir, stagingDir, mediaDir, floorGB)
	brakeOn := rep.BrakeOn
	anyVolumeErr := rep.Config.Err != "" || rep.Staging.Err != "" || (rep.Media != nil && rep.Media.Err != "")
	now := time.Now().UTC().Format(time.RFC3339)

	e.mu.Lock()
	wasBrake := e.status.LowDiskBrakeOn
	if wasBrake && anyVolumeErr {
		// Fail closed: never release an active low-disk brake while any monitored volume
		// (config, staging, or media) fails or times out its free-space probe.
		brakeOn = true
	}
	e.status.LastSweepAt = now
	e.status.LowDiskBrakeOn = brakeOn
	if rep.Config.Err == "" {
		e.status.FreeDiskGB = rep.MinFreeGB
	}
	snap := e.status
	e.mu.Unlock()

	if brakeOn && !wasBrake && e.bus != nil {
		_, _ = e.bus.Publish(ctx, "system.low_disk_brake", map[string]any{
			"free_gb":         rep.MinFreeGB,
			"floor_gb":        floorGB,
			"trigger":         rep.Trigger,
			"config_free_gb":  rep.Config.FreeGB,
			"staging_free_gb": rep.Staging.FreeGB,
		}, "system", "disk")
	} else if wasBrake && !brakeOn && e.bus != nil {
		_, _ = e.bus.Publish(ctx, "system.low_disk_cleared", map[string]any{
			"free_gb":  rep.MinFreeGB,
			"floor_gb": floorGB,
		}, "system", "disk")
	}
	return snap
}

// RunSwaparr executes one Swaparr stalled-download sweep if enabled.
func (e *Engine) RunSwaparr(ctx context.Context) downloads.SwaparrSweepReport {
	if e.downloads == nil {
		return downloads.SwaparrSweepReport{}
	}
	sw := e.downloads.RunSwaparrSweep(ctx)
	if sw.Swapped > 0 && e.bus != nil {
		_, _ = e.bus.Publish(ctx, "swaparr.swapped", map[string]any{"swapped": sw.Swapped}, "swaparr", "auto")
	}
	return sw
}

// RunSweep executes both disk sweep and Swaparr sweep (used by manual /system/worker/sweep).
func (e *Engine) RunSweep(ctx context.Context) Status {
	snap := e.RunDiskSweep(ctx)
	if e.downloads != nil && e.downloads.GetSwaparrConfig(ctx).Enabled {
		e.RunSwaparr(ctx)
	}
	return snap
}

// ProcessOne claims and executes a single fast/standard queued job (excludes long-running channel.% and media.transcode jobs).
func (e *Engine) ProcessOne(ctx context.Context) bool {
	job, err := e.queue.ClaimNextKinds(ctx, 60, "", "channel.%", "media.transcode")
	if err != nil || job == nil {
		return false
	}

	var execErr error
	switch job.Kind {
	case "system.sweep", "system.disk_check":
		e.RunSweep(ctx)
	default:
		execErr = fmt.Errorf("unsupported job kind %q", job.Kind)
	}

	if execErr != nil {
		_ = e.queue.FailWithLease(ctx, job.ID, job.LeaseToken, execErr.Error())
		e.mu.Lock()
		e.status.JobsFailed++
		e.mu.Unlock()
	} else {
		_ = e.queue.CompleteWithLease(ctx, job.ID, job.LeaseToken)
		e.mu.Lock()
		e.status.JobsProcessed++
		e.mu.Unlock()
	}
	return true
}

func (e *Engine) runArchiveLane(ctx context.Context) {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !e.IsPaused() && e.creators != nil && e.readSettingBool(ctx, "module_creators", true) {
				safely("archive", func() { e.ProcessOneArchive(ctx) })
			}
		}
	}
}

// ProcessOneArchive runs one creator channel sync/archive job on a dedicated single-concurrency lane
// with a 15-minute lease and 5-minute lease heartbeat. It reloads all channel config strictly from DB.
func (e *Engine) ProcessOneArchive(ctx context.Context) bool {
	if e.creators == nil || e.IsPaused() {
		return false
	}
	job, err := e.queue.ClaimNextKinds(ctx, 900, "channel.%", "")
	if err != nil || job == nil {
		return false
	}

	if e.Snapshot().LowDiskBrakeOn {
		reqCtx, reqCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer reqCancel()
		_ = e.queue.RequeueAfterWithLease(reqCtx, job.ID, job.LeaseToken, 30*time.Minute, "deferred: low disk safety brake active")
		return true
	}

	origin, _ := job.Payload["origin"].(string)
	if origin != "api.channels" && origin != "scheduler.creator_sync" {
		_ = e.queue.FailWithLease(ctx, job.ID, job.LeaseToken, "rejected channel job without trusted origin")
		e.mu.Lock()
		e.status.JobsFailed++
		e.mu.Unlock()
		return true
	}

	titleID := payloadInt64(job.Payload, "title_id")
	if titleID <= 0 {
		_ = e.queue.FailWithLease(ctx, job.ID, job.LeaseToken, "missing valid title_id")
		e.mu.Lock()
		e.status.JobsFailed++
		e.mu.Unlock()
		return true
	}

	hbCtx, hbCancel := context.WithCancel(ctx)
	// On a panic, fail the claimed job (instead of leaving it 'running') and always stop the lease
	// heartbeat; otherwise the heartbeat would keep extending the lease and the job could never be reclaimed.
	defer func() {
		if rec := recover(); rec != nil {
			_ = e.queue.FailWithLease(context.WithoutCancel(ctx), job.ID, job.LeaseToken, fmt.Sprintf("internal error: %v", rec))
			e.mu.Lock()
			e.status.JobsFailed++
			e.mu.Unlock()
			panic(rec)
		}
	}()
	defer hbCancel()
	runCtx, cancelRun := context.WithCancelCause(ctx)
	defer cancelRun(nil)
	go safely("archive-heartbeat", func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		disk := time.NewTicker(e.archiveDiskPoll)
		defer disk.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-t.C:
				_ = e.queue.HeartbeatWithLease(hbCtx, job.ID, job.LeaseToken, 900)
			case <-disk.C:
				if job.Kind == "channel.archive" && e.Snapshot().LowDiskBrakeOn {
					cancelRun(ErrLowDisk)
				}
			}
		}
	})

	mediaDir := e.readSettingString(ctx, "media_dir", config.DefaultMediaDir())
	ytdlpBin := e.readSettingString(ctx, "ytdlp_path", "")

	var execErr error
	switch job.Kind {
	case "channel.sync":
		_, execErr = e.creators.SyncChannel(ctx, titleID, mediaDir, ytdlpBin)
		if execErr == nil && e.bus != nil {
			_, _ = e.bus.Publish(ctx, "channel.synced", map[string]any{"title_id": titleID}, "channel", strconv.FormatInt(titleID, 10))
		}
	case "channel.archive":
		timeoutMin := e.readSettingInt(ctx, "archive_timeout_min", 180)
		if timeoutMin < 5 || timeoutMin > 720 {
			timeoutMin = 180
		}
		actx, acancel := context.WithTimeout(runCtx, time.Duration(timeoutMin)*time.Minute)
		var res creators.ArchiveResult
		res, execErr = e.creators.ArchiveChannel(actx, titleID, mediaDir, ytdlpBin)
		acancel()
		if execErr == nil && e.bus != nil {
			_, _ = e.bus.Publish(ctx, "channel.archived", map[string]any{
				"title_id": titleID,
				"archived": len(res.ArchivedRelPaths),
			}, "channel", strconv.FormatInt(titleID, 10))
		}
	default:
		execErr = errors.New("unsupported channel job kind: " + job.Kind)
	}
	hbCancel()

	// The result is written on a context that outlives shutdown, or the job would stay 'running'.
	termCtx, termCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer termCancel()
	switch {
	case execErr != nil && ctx.Err() != nil:
		// The server is shutting down: nothing is wrong with the job, so it waits for the next start.
		_ = e.queue.RequeueAfterWithLease(termCtx, job.ID, job.LeaseToken, 0, "stopped because Vibarr was shutting down")
	case execErr != nil && errors.Is(context.Cause(runCtx), ErrLowDisk):
		_ = e.queue.RequeueAfterWithLease(termCtx, job.ID, job.LeaseToken, 30*time.Minute, "deferred: low disk safety brake active")
		_ = e.dbm.WriteMain(termCtx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(termCtx,
				"UPDATE creator_channels SET sync_state = 'idle', last_error = 'Paused: disk space is low. The download continues once there is enough free space.' WHERE title_id = ?", titleID)
			return err
		})
	case execErr != nil:
		_ = e.queue.FailWithLease(termCtx, job.ID, job.LeaseToken, execErr.Error())
		e.mu.Lock()
		e.status.JobsFailed++
		e.mu.Unlock()
	default:
		_ = e.queue.CompleteWithLease(termCtx, job.ID, job.LeaseToken)
		e.mu.Lock()
		e.status.JobsProcessed++
		e.mu.Unlock()
	}
	return true
}

func payloadInt64(m map[string]any, key string) int64 {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case string:
		p, _ := strconv.ParseInt(n, 10, 64)
		return p
	default:
		return 0
	}
}

func (e *Engine) readSettingString(ctx context.Context, key, fallback string) string {
	var raw string
	if err := e.dbm.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = ?", key).Scan(&raw); err == nil {
		var s string
		if json.Unmarshal([]byte(raw), &s) == nil && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return fallback
}

func (e *Engine) readSettingInt(ctx context.Context, key string, fallback int) int {
	var raw string
	if err := e.dbm.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = ?", key).Scan(&raw); err == nil {
		var n int
		if json.Unmarshal([]byte(raw), &n) == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func (e *Engine) readDiskFloorGB(ctx context.Context) float64 {
	var raw string
	if err := e.dbm.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'disk_floor_gb'").Scan(&raw); err == nil {
		var v float64
		if json.Unmarshal([]byte(raw), &v) == nil && v > 0 {
			return v
		}
	}
	return 10.0
}
