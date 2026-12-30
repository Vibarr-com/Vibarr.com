package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// IntegrityReport is the result of CheckIntegrity. An empty field means that database passed.
type IntegrityReport struct {
	MainProblem     string `json:"main_problem,omitempty"`
	ActivityProblem string `json:"activity_problem,omitempty"`
}

// OK reports whether both databases passed.
func (r IntegrityReport) OK() bool { return r.MainProblem == "" && r.ActivityProblem == "" }

// CheckIntegrity runs PRAGMA quick_check on both database files through separate read-only connections,
// so a long check on a large database never holds the single connection the server works on.
func (m *Manager) CheckIntegrity(ctx context.Context) IntegrityReport {
	m.integrityRunMu.Lock()
	defer m.integrityRunMu.Unlock()
	return m.checkIntegrityLocked(ctx)
}

func (m *Manager) checkIntegrityLocked(ctx context.Context) IntegrityReport {
	var rep IntegrityReport
	if m == nil {
		return rep
	}
	if m.Main != nil && m.mainPath != "" {
		rep.MainProblem = quickCheckFile(ctx, m.mainPath)
	}
	if m.Activity != nil && m.activityPath != "" {
		rep.ActivityProblem = quickCheckFile(ctx, m.activityPath)
	}
	// Only a check that ran to the end and found nothing counts as a pass.
	passedAt := time.Time{}
	if rep.OK() && ctx.Err() == nil {
		passedAt = time.Now()
	}
	m.setIntegrityPassedAt(passedAt)
	return rep
}

// IntegrityWithin returns the integrity of both database files, reusing the last check when it passed
// no longer than maxAge ago and running a new one otherwise. A check reads every page of both files,
// so status pages that refresh often share one result instead of each paying for a full read. A
// failed check is never reused. checkedAt is when the returned result was established.
func (m *Manager) IntegrityWithin(ctx context.Context, maxAge time.Duration) (rep IntegrityReport, checkedAt time.Time) {
	if m == nil {
		return rep, time.Time{}
	}
	if at := m.integrityPassedAt(); !at.IsZero() && time.Since(at) <= maxAge {
		return rep, at
	}
	m.integrityRunMu.Lock()
	defer m.integrityRunMu.Unlock()
	// Another caller may have finished a check while this one waited for its turn.
	if at := m.integrityPassedAt(); !at.IsZero() && time.Since(at) <= maxAge {
		return rep, at
	}
	rep = m.checkIntegrityLocked(ctx)
	return rep, time.Now()
}

func (m *Manager) integrityPassedAt() time.Time {
	m.integrityMu.Lock()
	defer m.integrityMu.Unlock()
	return m.lastIntegrityPass
}

func (m *Manager) setIntegrityPassedAt(at time.Time) {
	m.integrityMu.Lock()
	m.lastIntegrityPass = at
	m.integrityMu.Unlock()
}

// quickCheckFile returns "" when the database at path passes quick_check, else what is wrong with it.
// A check cut short by ctx is not a finding.
func quickCheckFile(ctx context.Context, path string) string {
	conn, err := sql.Open("sqlite", SQLiteFileURI(path, true)+"&_pragma=busy_timeout(5000)")
	if err != nil {
		return err.Error()
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	var res string
	if err := conn.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&res); err != nil {
		if ctx.Err() != nil {
			return ""
		}
		return fmt.Sprintf("quick_check could not run: %v", err)
	}
	if !strings.EqualFold(strings.TrimSpace(res), "ok") {
		return res
	}
	return ""
}
