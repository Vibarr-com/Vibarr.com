package decision

import (
	"math"
	"testing"
	"time"
)

func TestMonotonicRevisionOrdering(t *testing.T) {
	v1 := Parse("Frieren.S01E05.1080p.WEB-DL.H.264-SubsPlease.mkv", 1.2)
	v2 := Parse("Frieren.S01E05v2.1080p.WEB-DL.H.264-SubsPlease.mkv", 1.2)
	v3 := Parse("Frieren.S01E05v3.1080p.WEB-DL.H.264-SubsPlease.mkv", 1.2)
	if !(v1.Revision == 1 && v2.Revision == 2 && v3.Revision == 3) {
		t.Fatalf("expected revisions 1,2,3; got %d,%d,%d", v1.Revision, v2.Revision, v3.Revision)
	}
	if !IsRevisionUpgrade(v1, v2) || !IsRevisionUpgrade(v2, v3) || IsRevisionUpgrade(v3, v2) || IsRevisionUpgrade(v2, v2) {
		t.Fatalf("monotonic revision upgrade check failed")
	}

	std := Parse("Severance.S02E01.2160p.WEB-DL.DDP5.1-FLUX.mkv", 4.0)
	rp1 := Parse("Severance.S02E01.REPACK.2160p.WEB-DL.DDP5.1-FLUX.mkv", 4.0)
	rp2 := Parse("Severance.S02E01.REPACK2.2160p.WEB-DL.DDP5.1-FLUX.mkv", 4.0)
	rp3 := Parse("Severance.S02E01.REPACK3.2160p.WEB-DL.DDP5.1-FLUX.mkv", 4.0)
	if !(std.Revision == 1 && rp1.Revision == 2 && rp2.Revision == 3 && rp3.Revision == 4) {
		t.Fatalf("expected repack revisions 1,2,3,4; got %d,%d,%d,%d", std.Revision, rp1.Revision, rp2.Revision, rp3.Revision)
	}
}

func TestEvaluateEligibilityMinAgeRetentionAndDiskSpace(t *testing.T) {
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	rel := ParsedRelease{Raw: "Movie.2026.2160p.WEB-DL-GRP.mkv", Protocol: "usenet", SizeGB: 20}

	// 1. Young Usenet post (5 min old) with MinAge=20m -> deferred (NOT permanent block)
	youngPub := now.Add(-5 * time.Minute).Format(time.RFC1123Z)
	el := EvaluateEligibility(now, rel, youngPub, EligibilityPolicy{MinAgeMinutes: 20})
	if el.Allowed || !el.Deferred || el.ReasonCode != "min_age_wait" || el.RetryAfter.IsZero() {
		t.Fatalf("expected deferred min_age_wait, got %+v", el)
	}

	// 2. Torrent protocol is NOT delayed by Usenet MinAge
	torRel := rel
	torRel.Protocol = "torrent"
	if elT := EvaluateEligibility(now, torRel, youngPub, EligibilityPolicy{MinAgeMinutes: 20}); !elT.Allowed {
		t.Fatalf("torrent should not be deferred by Usenet MinAge, got %+v", elT)
	}

	// 3. Aged Usenet post (1500 days old) exceeds 1200-day retention
	oldPub := now.Add(-1500 * 24 * time.Hour).Format(time.RFC1123Z)
	elOld := EvaluateEligibility(now, rel, oldPub, EligibilityPolicy{MaxRetentionDays: 1200})
	if elOld.Allowed || elOld.Deferred || elOld.ReasonCode != "beyond_retention" {
		t.Fatalf("expected beyond_retention rejection, got %+v", elOld)
	}

	// 4. Insufficient disk space above reserve floor blocks grab
	elDisk := EvaluateEligibility(now, rel, now.Add(-2*time.Hour).Format(time.RFC1123Z), EligibilityPolicy{
		MinAgeMinutes:     20,
		FreeSpaceBytes:    25 << 30,
		ReserveSpaceBytes: 10 << 30, // only 15 GB usable for a 20 GB release
	})
	if elDisk.Allowed || elDisk.ReasonCode != "insufficient_disk_space" {
		t.Fatalf("expected insufficient_disk_space, got %+v", elDisk)
	}

	// 5. Healthy post with sufficient disk space is allowed
	elOK := EvaluateEligibility(now, rel, now.Add(-2*time.Hour).Format(time.RFC1123Z), EligibilityPolicy{
		MinAgeMinutes:     20,
		MaxRetentionDays:  1200,
		FreeSpaceBytes:    50 << 30,
		ReserveSpaceBytes: 10 << 30,
	})
	if !elOK.Allowed {
		t.Fatalf("expected allowed, got %+v", elOK)
	}

	// 6. Future-skewed Usenet timestamp (> 5m ahead) still respects MinAge and clamps retry window
	futurePub := now.Add(2 * time.Hour).Format(time.RFC1123Z)
	elFuture := EvaluateEligibility(now, rel, futurePub, EligibilityPolicy{MinAgeMinutes: 20})
	if elFuture.Allowed || !elFuture.Deferred || elFuture.ReasonCode != "min_age_wait" {
		t.Fatalf("expected future-skewed Usenet post to be deferred by min_age_wait, got %+v", elFuture)
	}
	if elFuture.RetryAfter.After(now.Add(21 * time.Minute)) {
		t.Fatalf("expected far-future retry timestamp clamped near MinAge, got %v", elFuture.RetryAfter)
	}
}

func TestEvaluateEligibilityHandlesSizeOverflowAndHugeRetention(t *testing.T) {
	now := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)
	pub := now.Add(-24 * time.Hour).Format(time.RFC1123Z)

	for _, badSize := range []float64{1e12, math.Inf(1), math.NaN()} {
		rel := ParsedRelease{Protocol: "usenet", SizeGB: badSize}
		el := EvaluateEligibility(now, rel, pub, EligibilityPolicy{
			FreeSpaceBytes:    500 << 30,
			ReserveSpaceBytes: 10 << 30,
		})
		if el.Allowed || el.ReasonCode != "insufficient_disk_space" {
			t.Fatalf("SizeGB=%v: expected insufficient_disk_space, got %+v", badSize, el)
		}
	}

	// Huge MaxRetentionDays must not overflow time.Duration negative and reject a 1-day-old post.
	relOK := ParsedRelease{Protocol: "usenet", SizeGB: 4}
	elRet := EvaluateEligibility(now, relOK, pub, EligibilityPolicy{MaxRetentionDays: 1_000_000})
	if !elRet.Allowed {
		t.Fatalf("expected huge MaxRetentionDays not to overflow and reject fresh post, got %+v", elRet)
	}
}
