package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/bootstrap"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/logring"
	"github.com/vibarr/vibarr/internal/unpack"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "backup" {
		os.Exit(runBackupCLI(os.Args[2:], os.Stdout, os.Stderr))
	}
	hostFlag := flag.String("host", "", "Bind host (default 0.0.0.0 or VIBARR_HOST)")
	portFlag := flag.Int("port", 0, "Bind port (default 9705 or VIBARR_PORT)")
	configDirFlag := flag.String("config-dir", "", "Config/DB directory (overrides VIBARR_CONFIG_DIR)")
	devResetFlag := flag.Bool("dev-reset", false, "Enable localhost-only data reset button on Login screen (testing only)")
	versionFlag := flag.Bool("version", false, "Print the version and exit")
	noBrowserFlag := flag.Bool("no-browser", false, "Do not open the browser when started from a terminal window (or VIBARR_NO_BROWSER=1)")
	flag.Parse()
	if err := extraArgsError(flag.Args()); err != nil {
		fatalf("[vibarr] %v", err)
	}
	if *versionFlag {
		fmt.Println("vibarr " + config.Version)
		return
	}

	// Mirror all structured slog (and stdlib log.Printf) output into the in-memory ring for the System Logs console.
	slog.SetDefault(slog.New(logring.NewSlogHandler(slog.NewTextHandler(os.Stderr, nil), logring.Default())))
	slog.Info("vibarr starting", "version", config.Version)
	// Soft Go heap target so long-running servers recycle memory after bursts instead of growing RSS for weeks.
	slog.Info("go soft memory limit", "mib", applySoftMemoryLimit(os.Getenv)>>20, "from_env", os.Getenv("GOMEMLIMIT") != "")

	cfg, err := config.Load(*hostFlag, *portFlag, *configDirFlag)
	if err != nil {
		fatalf("[vibarr] config error: %v", err)
	}
	if err := checkBaseURL(cfg.BaseURL); err != nil {
		fatalf("[vibarr] config error: %v", err)
	}
	url := localURL(cfg.Host, cfg.Port, cfg.BaseURL)
	openBrowserNow := shouldOpenBrowser(runtime.GOOS, startedFromTerminal(), *noBrowserFlag, os.Getenv)
	unpack.SetToolsConfigDir(cfg.ConfigDir)
	if *devResetFlag {
		cfg.DevReset = true
	}

	configLock, err := db.LockConfigDirWait(cfg.ConfigDir, lockWaitRunning, lockWaitStopping, func(holder string, stopping bool) {
		log.Printf("[vibarr] %s", lockWaitNotice(holder, stopping, cfg.ConfigDir))
	})
	var inUse *db.ConfigDirInUseError
	if errors.As(err, &inUse) && inUse.Stopping {
		fatalf("[vibarr] %v", err)
	}
	if errors.Is(err, db.ErrConfigDirInUse) {
		if openBrowserNow {
			openBrowser(runtime.GOOS, url)
		}
		fatalf("[vibarr] Vibarr is already running with this settings folder; open %s in your browser. (%v)", url, err)
	}
	if err != nil {
		fatalf("[vibarr] %v", err)
	}
	if rec, err := backup.ReconcileInterruptedRestore(cfg.ConfigDir); err != nil {
		fatalf("[vibarr] interrupted restore: %v", err)
	} else if rec.Found {
		slog.Warn("finished an interrupted backup restore", "phase", rec.Phase, "action", rec.Action, "detail", rec.Detail)
	}

	dbm, recRep, err := db.OpenWithRecovery(cfg.MainDBPath(), cfg.ActivityDBPath(), cfg.BackupsDir())
	if err != nil {
		fatalf("[vibarr] database error: %v", err)
	}
	besideData, err := dataFolderBesideConfig(context.Background(), dbm, cfg.ConfigDirChosen, config.HasContainerDataRoot())
	if err != nil {
		fatalf("[vibarr] database error: %v", err)
	}
	if besideData {
		config.UseDataFolderBeside(cfg.ConfigDir)
	}
	if recRep != nil && recRep.MainRecovered {
		slog.Warn("recovered corrupt main database from verified backup",
			"restored_from", recRep.MainRestoredFrom,
			"backup_time", recRep.MainBackupTime,
			"newer_backups_failed", recRep.MainSkippedNewer,
			"quarantined", recRep.MainQuarantine,
			"reason", recRep.MainError,
		)
	}
	if recRep != nil && recRep.ActivityRecovered {
		slog.Warn("quarantined and recreated corrupt activity database", "quarantined", recRep.ActivityQuarant)
	}

	// Nothing can be mid-export/verify/restore before the server starts, so sweep every leftover in
	// backups/.tmp now: a crash mid-verify can leave a decrypted plaintext DB copy (vfy_*.db, *.decstream).
	if n := backup.CleanStaleTempFiles(cfg.BackupsDir(), 0); n > 0 {
		slog.Info("removed leftover backup temp files", "count", n)
	}

	ctx := context.Background()
	queue := jobs.NewQueue(dbm)
	reclaimed, err := queue.ReclaimExpiredLeases(ctx)
	if err != nil {
		log.Printf("[vibarr] lease reclaim warning: %v", err)
	}

	bus := events.NewBus(dbm)
	authSvc := auth.NewService(dbm, cfg.SessionTTLHours)
	if reset := authSvc.ConsumeOwnerResetFile(ctx, cfg.ConfigDir); reset.Found {
		if reset.Applied {
			slog.Warn("owner password reset from the file in the config folder", "username", reset.Username)
			_, _ = bus.Publish(ctx, "auth.owner_access_reset", map[string]any{"username": reset.Username}, "user", reset.Username)
		} else {
			slog.Warn("owner password reset file was not applied", "detail", reset.Detail)
		}
	}
	if recRep != nil && (recRep.MainRecovered || recRep.ActivityRecovered) {
		_, _ = bus.Publish(ctx, "system.db_recovered", map[string]any{
			"main_recovered":     recRep.MainRecovered,
			"main_restored_from": recRep.MainRestoredFrom,
			"main_backup_time":   recRep.MainBackupTime,
			"main_skipped_newer": recRep.MainSkippedNewer,
			"activity_recovered": recRep.ActivityRecovered,
		}, "system", "database")
	}
	_, _ = bus.Publish(ctx, "system.started", map[string]any{
		"version":        config.Version,
		"reclaimed_jobs": reclaimed,
	}, "system", "vibarr")

	app := bootstrap.NewApp(cfg, dbm, authSvc, bus, queue)
	srv := app.Server
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	ln, err := listenTCPWithIPv4Fallback(cfg.Host, addr)
	if err != nil {
		slog.Error("failed to bind http listener", "addr", addr, "error", err)
		fatalf("[vibarr] %s", listenErrorMessage(cfg.Host, cfg.Port, url, err))
	}
	ln = limitConnsPerIP(ln, maxConnsPerIP(os.Getenv))
	httpSrv := newHTTPServer(addr, srv.Handler())

	// Main-thread signal handling (clean shutdown across Linux, macOS, Windows, Docker)
	sigCtx, stop := signal.NotifyContext(context.Background(), stopSignals(signal.Ignored)...)
	defer stop()

	// Start durable background job worker, periodic health sweeper, library refresh & live webhook dispatcher
	app.Start(sigCtx)

	requestCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	httpSrv.BaseContext = func(net.Listener) context.Context { return requestCtx }
	httpSrv.Handler = endStalledResponsesOnStop(requestCtx, httpSrv.Handler)

	startURL := setupURL(url, app.Server.SetupToken())
	printStartBanner(os.Stdout, startInfo{
		Version:   config.Version,
		URL:       startURL,
		ConfigDir: cfg.ConfigDir,
		MediaDir:  savedFolder(ctx, dbm, "media_dir", config.DefaultMediaDir()),
		Staging:   savedFolder(ctx, dbm, "staging_dir", config.DefaultStagingDir()),
	})
	if notice := missingToolsNotice(exec.LookPath); notice != "" {
		slog.Warn(notice)
	}
	if openBrowserNow {
		openBrowser(runtime.GOOS, startURL)
	}

	serveErr := make(chan error, 1)
	go func() {
		log.Printf("[vibarr] v%s listening on http://%s (config: %s)", config.Version, addr, cfg.ConfigDir)
		slog.Info("http server listening", "addr", addr, "config_dir", cfg.ConfigDir, "version", config.Version)
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			serveErr <- err
		}
	}()

	var fatalServeErr error
	select {
	case <-sigCtx.Done():
	case fatalServeErr = <-serveErr:
		slog.Error("http server stopped unexpectedly", "err", fatalServeErr)
		log.Printf("[vibarr] serve error: %v", fatalServeErr)
		stop()
	}
	defer forceExitAfter(shutdownBudget+500*time.Millisecond, os.Exit)()
	configLock.MarkStopping()
	slog.Info("vibarr shutting down gracefully")
	log.Printf("[vibarr] shutting down gracefully...")
	// Background lanes were cancelled by the signal. Wait for them while the HTTP side drains, so
	// cancelled ffmpeg / yt-dlp process groups are killed and reaped (they run in their own
	// process group and would otherwise outlive the daemon).
	rep := runShutdown(shutdownSteps{
		stopWorkers: app.Shutdown,
		stopHTTP:    func() { stopHTTP(httpSrv, cancelRequests, requestGrace, httpStopTimeout) },
		closeDB:     dbm.Close,
		releaseLock: configLock.Release,
	}, workerStopTimeout, shutdownBudget)
	slog.Info("vibarr stopped", "http_ms", rep.HTTP.Milliseconds(), "workers_ms", rep.Workers.Milliseconds(),
		"database_ms", rep.Database.Milliseconds(), "total_ms", rep.Total.Milliseconds())
	if len(rep.Late) > 0 {
		slog.Warn("shutdown ran out of time; exiting anyway", "still_running", strings.Join(rep.Late, ", "), "budget", shutdownBudget.String())
		log.Printf("[vibarr] stopped without waiting for: %s", strings.Join(rep.Late, ", "))
	}
	if fatalServeErr != nil {
		os.Exit(1)
	}
}

// listenTCPWithIPv4Fallback binds addr before starting background workers and gracefully falls
// back to IPv4 (tcp4) on IPv6-disabled Linux kernels when binding a wildcard or localhost address.
func listenTCPWithIPv4Fallback(host, addr string) (net.Listener, error) {
	h := strings.TrimSpace(host)
	if h == "" || h == "0.0.0.0" || h == "::" {
		if err := ipv4PortInUse(addr); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}
	isWildcardOrLocal := h == "" || h == "0.0.0.0" || h == "::" || strings.EqualFold(h, "localhost")
	if isWildcardOrLocal && isIPv6UnsupportedErr(err) {
		fallbackAddr := addr
		if h == "::" {
			_, port, perr := net.SplitHostPort(addr)
			if perr == nil {
				fallbackAddr = net.JoinHostPort("0.0.0.0", port)
			}
		}
		if ln4, err4 := net.Listen("tcp4", fallbackAddr); err4 == nil {
			slog.Warn("IPv6 unavailable on host; bound IPv4 listener", "addr", fallbackAddr)
			return ln4, nil
		}
	}
	return nil, err
}

// ipv4PortInUse reports a port that another program holds on IPv4 only. Some systems let a
// listener for every address open beside it, and browsers would then reach the other program.
func ipv4PortInUse(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "0" {
		return nil
	}
	probe, err := net.Listen("tcp4", net.JoinHostPort("0.0.0.0", port))
	if err != nil {
		if isAddrInUse(err) {
			return err
		}
		return nil
	}
	return probe.Close()
}

func isIPv6UnsupportedErr(err error) bool {
	if errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EPROTONOSUPPORT) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "address family not supported") || strings.Contains(low, "protocol not supported")
}

// extraArgsError reports a word that is not an option. Option parsing stops at such a word, so
// an option written after it (a config folder, a port) would be dropped without a message.
func extraArgsError(extra []string) error {
	if len(extra) == 0 {
		return nil
	}
	return fmt.Errorf("%q is not an option Vibarr knows, and nothing written after it is read: remove it, or run Vibarr with --help to see the options", extra[0])
}

func checkBaseURL(raw string) error {
	if _, err := api.NormalizeBaseURL(raw); err != nil {
		return fmt.Errorf("VIBARR_BASE_URL=%q: %w", raw, err)
	}
	return nil
}
