package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBlocklistRedactsIndexerAndReasonForMembers(t *testing.T) {
	f := newCloudflareFixture(t)
	ctx := context.Background()
	if err := f.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, ?, 'movie', ?, ?)",
			"Dune.2021.1080p-BAD", "PrivateTrackerVIP", "corrupt archive from internal client", time.Now().UTC().Format(time.RFC3339),
		)
		return err
	}); err != nil {
		t.Fatalf("seed blocklist: %v", err)
	}

	// Member sees release_title but indexer_name and reason are redacted.
	mReq := httptest.NewRequest(http.MethodGet, "/api/v1/blocklist", nil)
	mReq.RemoteAddr = cfLANClient
	mReq.AddCookie(f.member)
	mRec := httptest.NewRecorder()
	f.h.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK {
		t.Fatalf("member GET blocklist = %d: %s", mRec.Code, mRec.Body.String())
	}
	var mItems []map[string]any
	if err := json.Unmarshal(mRec.Body.Bytes(), &mItems); err != nil || len(mItems) != 1 {
		t.Fatalf("member items decode err=%v items=%v", err, mItems)
	}
	if mItems[0]["indexer_name"] != "" || mItems[0]["reason"] != "" {
		t.Fatalf("expected member indexer_name & reason redacted, got %+v", mItems[0])
	}

	// Owner receives full details.
	oReq := httptest.NewRequest(http.MethodGet, "/api/v1/blocklist", nil)
	oReq.RemoteAddr = cfLANClient
	oReq.AddCookie(f.owner)
	oRec := httptest.NewRecorder()
	f.h.ServeHTTP(oRec, oReq)
	if oRec.Code != http.StatusOK {
		t.Fatalf("owner GET blocklist = %d: %s", oRec.Code, oRec.Body.String())
	}
	var oItems []map[string]any
	if err := json.Unmarshal(oRec.Body.Bytes(), &oItems); err != nil || len(oItems) != 1 {
		t.Fatalf("owner items decode err=%v items=%v", err, oItems)
	}
	if oItems[0]["indexer_name"] != "PrivateTrackerVIP" || oItems[0]["reason"] == "" {
		t.Fatalf("expected owner to see full blocklist metadata, got %+v", oItems[0])
	}
}
