package unpack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// RepairWithPar2Tool hands each set CheckPar2 stopped at to the par2 tool, when it is installed,
// naming that set's own recovery file. A repair is accepted only once a full check of every set
// passes; otherwise the original damage error stands.
func RepairWithPar2Tool(ctx context.Context, dir string, report *Par2Report, damage error) (*Par2Report, error) {
	tried := map[string]bool{}
	purged := 0
	for report.DamagedSet != "" && !tried[report.DamagedSet] {
		tried[report.DamagedSet] = true
		// The tool writes into the folder; the recheck below removes the marker once all is verified.
		if _, found := FindTool("par2"); found {
			_ = os.WriteFile(filepath.Join(dir, repairMarkerName), []byte("repair in progress\n"), 0o644)
		}
		if ExternalPar2Repair(ctx, report.DamagedSet) != nil {
			if err := ctx.Err(); err != nil {
				return report, classify("the download", err)
			}
			return report, damage
		}
		// The tool deletes a set's recovery files once it has repaired and verified it.
		if _, statErr := os.Lstat(report.DamagedSet); errors.Is(statErr, os.ErrNotExist) {
			purged++
		}
		after, err := CheckPar2(ctx, dir, Par2Options{Repair: true})
		for p := range report.protected {
			after.protected[p] = true
		}
		if purged > 0 {
			after.Sets += purged
			after.Repaired = true
		}
		if err == nil {
			return after, nil
		}
		if !IsKind(err, KindCorrupt) {
			return after, err
		}
		report, damage = after, err
	}
	return report, damage
}

// RepairUnreadableWithPar2Tool hands the sets CheckPar2 could not read to the par2 tool and
// reports whether each was repaired and then verified by it.
func RepairUnreadableWithPar2Tool(ctx context.Context, report *Par2Report) bool {
	if len(report.UnreadableSets) == 0 {
		return false
	}
	for _, set := range report.UnreadableSets {
		if !unreadableSetsAreSafe(ctx, filepath.Dir(set)) {
			return false
		}
	}
	for _, set := range report.UnreadableSets {
		_, beforeErr := os.Stat(set)
		existedBefore := beforeErr == nil
		if ExternalPar2Repair(ctx, set) != nil {
			return false
		}
		// par2 repair -p deletes the .par2 file once recovery verifies cleanly; only skip the
		// extra verify pass when the file existed before repair and was purged by par2 -p.
		if _, afterErr := os.Stat(set); existedBefore && errors.Is(afterErr, os.ErrNotExist) {
			continue
		}
		if ExternalPar2Verify(ctx, set) != nil {
			return false
		}
	}
	return true
}

// unreadableSetsAreSafe reports whether every file named by the sets in dir that only the par2
// tool can read stays inside dir, is reached through no link and carries no reserved name.
func unreadableSetsAreSafe(ctx context.Context, dir string) bool {
	_, unreadable, _, err := loadPar2Sets(ctx, dir)
	if err != nil {
		return false
	}
	for _, set := range unreadable {
		if set.namesUnclear {
			return false
		}
		for _, f := range set.files {
			if f.name == "" {
				continue
			}
			p, ok := par2Path(dir, f.name)
			if !ok || throughLink(dir, p) {
				return false
			}
		}
	}
	return true
}
