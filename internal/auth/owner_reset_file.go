package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// OwnerResetFileNames are the file names looked for in the config folder at start-up. A file with one
// of these names holds the new owner password on its first line. Creating it needs access to the
// machine's files, which is the proof of ownership; no network request can trigger a reset.
var OwnerResetFileNames = []string{"reset-owner-password", "reset-owner-password.txt"}

// OwnerResetResultFileName receives a short plain-text note about what the reset did.
const OwnerResetResultFileName = "reset-owner-password.result.txt"

const ownerResetMaxFileBytes = 4096

// OwnerResetOutcome describes what happened to a reset file found at start-up.
type OwnerResetOutcome struct {
	Found    bool
	Applied  bool
	Username string
	Detail   string
}

// isOwnerResetFileEnabled returns true only when owner_reset_file_enabled is explicitly set to true.
func (s *Service) isOwnerResetFileEnabled(ctx context.Context) bool {
	if s == nil || s.db == nil || s.db.Main == nil {
		return false
	}
	var raw string
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'owner_reset_file_enabled'",
	).Scan(&raw)
	if err != nil {
		return false
	}
	return strings.TrimSpace(raw) == "true"
}

// ConsumeOwnerResetFile applies a pending owner reset from the config folder, if one is waiting.
// Every reset file is deleted before the password is changed so that a reset can never repeat on the
// next start; when one cannot be deleted nothing is changed.
func (s *Service) ConsumeOwnerResetFile(ctx context.Context, configDir string) OwnerResetOutcome {
	paths := findOwnerResetFiles(configDir)
	if len(paths) == 0 {
		return OwnerResetOutcome{}
	}
	out := OwnerResetOutcome{Found: true}
	password, readErr := readOwnerResetPassword(paths[0])
	for _, path := range paths {
		if rmErr := os.Remove(path); rmErr != nil {
			out.Detail = fmt.Sprintf("Nothing was changed: %s could not be deleted (%v). Delete it yourself, then try again.", filepath.Base(path), rmErr)
			writeOwnerResetResult(configDir, out.Detail)
			return out
		}
	}
	discarded := ""
	for _, path := range paths[1:] {
		discarded += fmt.Sprintf(" %s was also found; it was deleted without being used.", filepath.Base(path))
	}
	if !s.isOwnerResetFileEnabled(ctx) {
		out.Detail = "Nothing was changed: local file password reset is permanently disabled on this server. It can only be enabled during initial setup."
		writeOwnerResetResult(configDir, out.Detail)
		return out
	}
	if readErr != nil {
		out.Detail = "Nothing was changed: " + readErr.Error()
		if discarded != "" {
			out.Detail += "." + discarded
		}
		writeOwnerResetResult(configDir, out.Detail)
		return out
	}
	username, disabledOthers, err := s.resetOwnerAccess(ctx, password)
	switch {
	case errors.Is(err, ErrNoOwner):
		out.Detail = "Nothing was changed: no owner account exists yet. Open Vibarr in a browser to run first-time setup."
	case err != nil:
		out.Detail = "Nothing was changed: " + err.Error() + "."
	default:
		out.Applied = true
		out.Username = username
		out.Detail = fmt.Sprintf("The password for owner %q was replaced, two-factor sign-in was switched off, its API keys and passkeys were removed and every session was signed out. Sign in with the new password, turn two-factor sign-in back on, then create new API keys for the apps that need them and add your passkeys again.", username)
		if disabledOthers > 0 {
			out.Detail += fmt.Sprintf(" %d other owner account(s) were disabled and had their sessions, API keys, and passkeys revoked.", disabledOthers)
		}
	}
	out.Detail += discarded
	writeOwnerResetResult(configDir, out.Detail)
	return out
}

func findOwnerResetFiles(configDir string) []string {
	var paths []string
	for _, name := range OwnerResetFileNames {
		path := filepath.Join(configDir, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		paths = append(paths, path)
	}
	return paths
}

func readOwnerResetPassword(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", errors.New("the reset file could not be read")
	}
	if info.Size() > ownerResetMaxFileBytes {
		return "", errors.New("the reset file is too large; it must hold only the new password on its first line")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("the reset file could not be read")
	}
	text := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	line, _, _ := strings.Cut(text, "\n")
	password := strings.TrimSpace(line)
	if err := ValidatePassword(password); err != nil {
		return "", fmt.Errorf("the first line of the reset file must be the new password (%v)", err)
	}
	return password, nil
}

func writeOwnerResetResult(configDir, detail string) {
	body := time.Now().UTC().Format(time.RFC3339) + "  " + detail + "\n"
	_ = os.WriteFile(filepath.Join(configDir, OwnerResetResultFileName), []byte(body), 0o600)
}
