package downloads

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/unpack"
)

// nativeOutcomeSuffix names the small record kept in the state folder for every finished or
// failed built-in Usenet job, so the result is still known after a restart.
const nativeOutcomeSuffix = ".done.json"

type persistedNativeOutcome struct {
	CompletedDownload
	FinishedAt int64 `json:"finished_at"`
}

// SetNativeFinishedHook registers a function that is called, on its own goroutine, each time a
// built-in Usenet job finishes or fails.
func (s *Service) SetNativeFinishedHook(fn func()) {
	if s == nil || s.native == nil {
		return
	}
	s.native.mu.Lock()
	s.native.onFinished = fn
	s.native.mu.Unlock()
}

// DiscardImportedJob removes a finished built-in Usenet job and its staging folder once none of
// its tracked downloads is still waiting to be imported. Usenet has nothing to seed, so the
// staging copy would only take up space. It reports whether the job was removed.
func (s *Service) DiscardImportedJob(ctx context.Context, c CompletedDownload) bool {
	if s == nil || s.native == nil || s.db == nil || c.Kind != ClientKindVibarrUsenet || c.Failed || c.ExternalID == "" {
		return false
	}
	var pending int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM downloads WHERE client_id = ? AND lower(external_id) = lower(?) "+
			"AND "+nativePendingStatesSQL,
		c.ClientID, c.ExternalID,
	).Scan(&pending)
	if err != nil || pending > 0 {
		return false
	}
	return s.native.Remove(c.ExternalID, true) == nil
}

// unimportedJobRetention is how long a completed built-in job that no download still waits for
// stays in staging, so the owner can still import it by hand.
const unimportedJobRetention = 7 * 24 * time.Hour

// PruneFailedNativeJobs removes failed built-in Usenet jobs that finished more than keep ago,
// and completed ones that no tracked download waits for any more after unimportedJobRetention,
// together with whatever they left in staging, and returns how many were removed.
func (s *Service) PruneFailedNativeJobs(ctx context.Context, now time.Time, keep time.Duration) int {
	if s == nil || s.native == nil {
		return 0
	}
	e := s.native
	e.Restore(ctx)
	sdir := e.stateDir(ctx)
	entries, err := os.ReadDir(sdir)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-keep).UnixNano()
	unimportedCutoff := now.Add(-max(keep, unimportedJobRetention)).UnixNano()
	removed := 0
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), nativeOutcomeSuffix) {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(sdir, ent.Name()))
		if rerr != nil {
			continue
		}
		var out persistedNativeOutcome
		if json.Unmarshal(raw, &out) != nil || out.ExternalID+nativeOutcomeSuffix != ent.Name() {
			continue
		}
		if out.Failed {
			if out.FinishedAt > cutoff {
				continue
			}
		} else if out.FinishedAt > unimportedCutoff || !s.noDownloadAwaitsImport(ctx, out.ExternalID) {
			continue
		}
		if e.Remove(out.ExternalID, true) == nil {
			removed++
		}
	}
	return removed
}

// noDownloadAwaitsImport reports whether the database is readable and no download row for this
// job is still on its way to the library or preserving leftover partial-import files.
func (s *Service) noDownloadAwaitsImport(ctx context.Context, externalID string) bool {
	if s.db == nil || s.db.Main == nil {
		return false
	}
	var pending int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM downloads WHERE lower(external_id) = lower(?) "+
			"AND (state IN ('grabbed','downloading','completed','stable','unpacked') "+
			"OR (state = 'imported' AND last_error LIKE ?))",
		externalID, PartialImportPrefix+"%",
	).Scan(&pending)
	return err == nil && pending == 0
}

func (e *nativeUsenetEngine) persistOutcome(ctx context.Context, comp CompletedDownload) {
	sdir := e.stateDir(ctx)
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		return
	}
	raw, err := json.Marshal(persistedNativeOutcome{CompletedDownload: comp, FinishedAt: time.Now().UnixNano()})
	if err != nil {
		return
	}
	path := filepath.Join(sdir, comp.ExternalID+nativeOutcomeSuffix)
	tmp := path + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

const nativePendingStatesSQL = "state IN ('grabbed','downloading','completed','stable','unpacked')"

// pendingNativeIDs returns the IDs of finished jobs that a download row still waits for. ok is
// false when the database cannot be read; without a database nothing waits.
func (e *nativeUsenetEngine) pendingNativeIDs(ctx context.Context, comps []*CompletedDownload) (map[string]bool, bool) {
	pending := map[string]bool{}
	if e.svc == nil || e.svc.db == nil {
		return pending, true
	}
	for _, c := range comps {
		var n int
		if err := e.svc.db.ReadMain().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM downloads WHERE client_id = ? AND lower(external_id) = lower(?) "+
				"AND ("+nativePendingStatesSQL+" OR (state = 'imported' AND last_error LIKE ?))",
			c.ClientID, c.ExternalID, PartialImportPrefix+"%",
		).Scan(&n); err != nil {
			return nil, false
		}
		if n > 0 {
			pending[c.ExternalID] = true
		}
	}
	return pending, true
}

// trimCompleted drops the given entries from the completed list and their stored outcomes,
// except those a download row still waits for. If that cannot be checked, nothing is dropped.
func (e *nativeUsenetEngine) trimCompleted(ctx context.Context, over []*CompletedDownload) {
	if len(over) == 0 {
		return
	}
	pending, ok := e.pendingNativeIDs(ctx, over)
	if !ok {
		return
	}
	drop := map[*CompletedDownload]bool{}
	for _, c := range over {
		if !pending[c.ExternalID] {
			drop[c] = true
		}
	}
	if len(drop) == 0 {
		return
	}
	e.mu.Lock()
	kept := e.completed[:0]
	for _, c := range e.completed {
		if !drop[c] {
			kept = append(kept, c)
		}
	}
	e.completed = kept
	e.mu.Unlock()
	for c := range drop {
		e.deleteOutcome(ctx, c.ExternalID)
	}
}

func (e *nativeUsenetEngine) deleteOutcome(ctx context.Context, extID string) {
	_ = os.Remove(filepath.Join(e.stateDir(ctx), extID+nativeOutcomeSuffix))
}

// restoreOutcomes loads stored outcomes into the completed list, newest first, drops the ones
// beyond maxNativeCompletedKeep, and returns the IDs of every job that has already finished.
func (e *nativeUsenetEngine) restoreOutcomes(sdir string, entries []os.DirEntry) map[string]bool {
	var stored []persistedNativeOutcome
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), nativeOutcomeSuffix) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(sdir, ent.Name()))
		if err != nil {
			continue
		}
		var out persistedNativeOutcome
		if json.Unmarshal(raw, &out) != nil || !reVibarrNzbID.MatchString(out.ExternalID) ||
			out.ExternalID+nativeOutcomeSuffix != ent.Name() {
			continue
		}
		out.Kind = ClientKindVibarrUsenet
		stored = append(stored, out)
	}
	sort.SliceStable(stored, func(i, j int) bool { return stored[i].FinishedAt > stored[j].FinishedAt })

	finished := make(map[string]bool, len(stored))
	e.mu.Lock()
	known := make(map[string]bool, len(e.completed))
	for _, c := range e.completed {
		known[c.ExternalID] = true
	}
	var surplus []*CompletedDownload
	for i := range stored {
		id := stored[i].ExternalID
		finished[id] = true
		if known[id] {
			continue
		}
		comp := stored[i].CompletedDownload
		if len(e.completed) >= maxNativeCompletedKeep {
			surplus = append(surplus, &comp)
			continue
		}
		e.completed = append(e.completed, &comp)
	}
	e.mu.Unlock()

	if len(surplus) > 0 {
		pending, ok := e.pendingNativeIDs(context.Background(), surplus)
		e.mu.Lock()
		for _, c := range surplus {
			if !ok || pending[c.ExternalID] {
				e.completed = append(e.completed, c)
			}
		}
		e.mu.Unlock()
		for _, c := range surplus {
			if ok && !pending[c.ExternalID] {
				_ = os.Remove(filepath.Join(sdir, c.ExternalID+nativeOutcomeSuffix))
			}
		}
	}
	for id := range finished {
		_ = os.Remove(filepath.Join(sdir, id+".json"))
		_ = os.Remove(filepath.Join(sdir, id+".nzb"))
	}
	return finished
}

// localFaultError wraps an error caused by this install rather than by the release.
type localFaultError struct{ err error }

func (e *localFaultError) Error() string { return e.err.Error() }
func (e *localFaultError) Unwrap() error { return e.err }

func localFault(err error) error { return &localFaultError{err: err} }

func isLocalFault(err error) bool {
	var lf *localFaultError
	return errors.As(err, &lf) || unpack.IsLocalFault(err)
}

// failJobLocally fails a job for a reason that is this install's fault, so the release stays
// eligible to be grabbed again once the cause is fixed.
func (e *nativeUsenetEngine) failJobLocally(job *nativeUsenetJob, reason string) {
	job.mu.Lock()
	job.localFault = true
	job.mu.Unlock()
	e.finishJob(job, true, reason)
}
