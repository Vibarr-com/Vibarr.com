package db_test

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// On a large library the safety copy before an upgrade takes minutes while the web page does not answer
// yet, so the log must say what is going on before it starts and when it is done.
func TestUpgradeSafetyCopyIsAnnouncedInTheLog(t *testing.T) {
	mainPath, actPath, backupsDir, _ := seedRecoveryFixture(t)
	setUserVersion(t, mainPath, 0)

	var buf lockedBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	dbm, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.Close()

	out := buf.String()
	start := strings.Index(out, "upgrading the database")
	done := strings.Index(out, "safety copy saved")
	if start < 0 || done < start {
		t.Fatalf("upgrade progress not logged:\n%s", out)
	}

	buf = lockedBuffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	dbm, _, err = db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.Close()
	if strings.Contains(buf.String(), "upgrading the database") {
		t.Fatalf("a start without an upgrade logged one:\n%s", buf.String())
	}
}
