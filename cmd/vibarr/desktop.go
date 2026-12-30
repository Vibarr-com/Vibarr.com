package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"github.com/vibarr/vibarr/internal/db"
)

// localURL is the address a browser on this computer uses to reach Vibarr.
func localURL(host string, port int, baseURL string) string {
	h := strings.TrimSpace(host)
	if h == "" || h == "0.0.0.0" || h == "::" {
		h = "localhost"
	}
	path := strings.Trim(baseURL, "/")
	if path != "" {
		path += "/"
	}
	return "http://" + net.JoinHostPort(h, strconv.Itoa(port)) + "/" + path
}

// setupURL adds the one-time setup token to the address while the owner account does not exist yet.
// The part after # stays in the browser: it is never sent to a server or written to a proxy's log.
func setupURL(base, token string) string {
	if token == "" {
		return base
	}
	return base + "#setup=" + url.PathEscape(token)
}

// shouldOpenBrowser is true when a person started Vibarr from a terminal window on a desktop,
// for example by double-clicking it. Services, containers and remote shells never open one.
func shouldOpenBrowser(goos string, interactive, noBrowserFlag bool, getenv func(string) string) bool {
	if !interactive || noBrowserFlag {
		return false
	}
	if v := strings.TrimSpace(getenv("VIBARR_NO_BROWSER")); v != "" && v != "0" && !strings.EqualFold(v, "false") {
		return false
	}
	if getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != "" {
		return false
	}
	switch goos {
	case "darwin", "windows":
		return true
	}
	return getenv("DISPLAY") != "" || getenv("WAYLAND_DISPLAY") != ""
}

func browserCommand(goos, url string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{url}
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}
	}
	return "xdg-open", []string{url}
}

func openBrowser(goos, url string) {
	name, args := browserCommand(goos, url)
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return
	}
	go func() { _ = cmd.Wait() }()
}

// startedFromTerminal reports whether standard output is a terminal window.
func startedFromTerminal() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

type startInfo struct {
	Version   string
	URL       string
	ConfigDir string
	MediaDir  string
	Staging   string
}

func printStartBanner(w io.Writer, in startInfo) {
	fmt.Fprintf(w, "\nVibarr %s is running.\n", in.Version)
	fmt.Fprintf(w, "  Open it in your browser:  %s\n", in.URL)
	fmt.Fprintf(w, "  Settings and database:    %s\n", in.ConfigDir)
	fmt.Fprintf(w, "  Library folder:           %s\n", in.MediaDir)
	fmt.Fprintf(w, "  Downloads folder:         %s\n", in.Staging)
	fmt.Fprintf(w, "Keep this window open while you use Vibarr. Press Ctrl+C to stop it.\n\n")
}

// missingToolsNotice says which video tools are not installed, or "" when both are found.
func missingToolsNotice(lookPath func(string) (string, error)) string {
	var missing []string
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := lookPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return strings.Join(missing, " and ") + " not found on this computer: Vibarr runs, but video cannot be checked or converted for playback. " +
		"To fix it, install ffmpeg (ffprobe comes with it) and restart Vibarr."
}

func portInUseMessage(port int, url string) string {
	return fmt.Sprintf("port %d is already used by another program, perhaps Vibarr itself. "+
		"If Vibarr is already running, open %s in your browser. "+
		"Otherwise start Vibarr with another port, for example --port %d.", port, url, port+1)
}

// listenErrorMessage turns a failure to open the web port into one sentence that says what to do.
func listenErrorMessage(host string, port int, url string, err error) string {
	low := strings.ToLower(err.Error())
	var dnsErr *net.DNSError
	switch {
	case isAddrInUse(err):
		return portInUseMessage(port, url)
	case errors.Is(err, syscall.EADDRNOTAVAIL), errors.As(err, &dnsErr),
		strings.Contains(low, "assign requested address"), strings.Contains(low, "not valid in its context"):
		return fmt.Sprintf("this computer has no network address %q, so Vibarr cannot listen on it. "+
			"Remove --host and VIBARR_HOST to listen on every address, or set it to one of this computer's own addresses.", host)
	case errors.Is(err, syscall.EACCES), strings.Contains(low, "permission denied"), strings.Contains(low, "forbidden by its access permissions"):
		other := port + 1
		if port < 1024 {
			other = 9705
		}
		return fmt.Sprintf("this account is not allowed to use port %d. "+
			"Start Vibarr with another port, for example --port %d.", port, other)
	}
	return fmt.Sprintf("cannot listen on %s: %v", net.JoinHostPort(host, strconv.Itoa(port)), err)
}

func isAddrInUse(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "address already in use") || strings.Contains(low, "only one usage of each socket address")
}

// savedFolder returns a folder chosen in Settings, or fallback when none was chosen.
func savedFolder(ctx context.Context, dbm *db.Manager, key, fallback string) string {
	var raw, dir string
	if dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'general' AND key = ?", key).Scan(&raw) == nil &&
		json.Unmarshal([]byte(raw), &dir) == nil && strings.TrimSpace(dir) != "" {
		return strings.TrimSpace(dir)
	}
	return fallback
}

// fatalf logs the error and exits. When the console window would close together with Vibarr,
// it first waits for Enter so the message can be read.
func fatalf(format string, args ...any) {
	log.Printf(format, args...)
	if ownsConsoleWindow() {
		fmt.Fprint(os.Stderr, "\nPress Enter to close this window.")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
	os.Exit(1)
}
