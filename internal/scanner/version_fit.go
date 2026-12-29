package scanner

import (
	"context"
	"database/sql"
	"path"
	"strings"

	"github.com/vibarr/vibarr/internal/decision"
)

// VersionFit says how well a movie version with the given profile suits a file of a resolution:
// 3 its profile prefers it, 2 allows it, 1 takes any resolution, 0 does not want it.
func VersionFit(profileID, resolution string, profiles []decision.IntentProfile) int {
	for _, prof := range profiles {
		if prof.ID != profileID {
			continue
		}
		if prof.PreferredRes != "" && strings.EqualFold(prof.PreferredRes, resolution) {
			return 3
		}
		for _, res := range prof.AllowedRes {
			if strings.EqualFold(res, resolution) {
				return 2
			}
		}
		if len(prof.AllowedRes) > 0 {
			return 0
		}
		break
	}
	// A profile that no longer exists is treated like the default one, which takes anything.
	return 1
}

// OpenVersionFor returns the version of a movie without a file that suits a file best, and how well.
// Between equals the same edition wins, then the older version. A movie with a single version takes
// any file. id is 0 when no version fits.
func OpenVersionFor(ctx context.Context, tx *sql.Tx, titleID int64, resolution, edition string, profiles []decision.IntentProfile) (id int64, fit int, err error) {
	if edition == "" {
		edition = "Standard"
	}
	rows, err := tx.QueryContext(ctx, "SELECT id, profile, edition, status IN ('missing', 'grabbed') AND file_path = '' FROM slots WHERE title_id = ? ORDER BY id ASC", titleID)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	var only int64
	total, best := 0, 0
	for rows.Next() {
		var slotID int64
		var profile, slotEdition string
		var open bool
		if err := rows.Scan(&slotID, &profile, &slotEdition, &open); err != nil {
			return 0, 0, err
		}
		total++
		if !open {
			continue
		}
		only = slotID
		f := VersionFit(profile, resolution, profiles)
		if f == 0 {
			continue
		}
		rank := 2 * f
		if strings.EqualFold(strings.TrimSpace(slotEdition), edition) {
			rank++
		}
		if rank > best {
			id, fit, best = slotID, f, rank
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	if id == 0 && total == 1 {
		return only, 0, nil
	}
	return id, fit, nil
}

// openVersionNamed returns the version without a file whose label Vibarr put at the end of the file
// name, as in "Film (2020) - [Phone].mkv", so a file that was away for a while goes back to its own
// version. It is 0 when the name carries no such label.
func openVersionNamed(ctx context.Context, tx *sql.Tx, titleID int64, rel string) (int64, error) {
	stem := strings.TrimSuffix(path.Base(rel), path.Ext(rel))
	start := strings.LastIndex(stem, " - [")
	if start < 0 || !strings.HasSuffix(stem, "]") {
		return 0, nil
	}
	want := normRefreshTitle(stem[start:])
	if want == "" {
		return 0, nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT id, label FROM slots WHERE title_id = ? AND status IN ('missing', 'grabbed') AND file_path = '' ORDER BY id ASC", titleID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var label string
		if err := rows.Scan(&id, &label); err != nil {
			return 0, err
		}
		if normRefreshTitle(label) == want {
			return id, nil
		}
	}
	return 0, rows.Err()
}
