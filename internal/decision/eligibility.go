package decision

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	reStandaloneVersion = regexp.MustCompile(`(?:^|[ ._-])v([2-9])(?:[ ._\-\[(]|$)`)
	reEpisodeRevDigit   = regexp.MustCompile(`(?:^|[ ._-]|s\d{1,2}e)\d{1,4}v([2-9])(?:[ ._\-\[(]|$)`)
)

// parseReleaseRevision extracts a monotonic revision level from release tags:
// 1 = standard release, 2 = PROPER/REPACK/RERIP/v2, 3 = PROPER2/REPACK2/v3, 4 = REPACK3/PROPER3/v4, etc.
func parseReleaseRevision(techTail, low string) int {
	rev := 1
	bump := func(n int) {
		if n > rev {
			rev = n
		}
	}
	if containsToken(techTail, "repack") || containsToken(techTail, "proper") || containsToken(techTail, "rerip") {
		bump(2)
	}
	if containsToken(techTail, "repack2") || containsToken(techTail, "proper2") {
		bump(3)
	}
	if containsToken(techTail, "repack3") || containsToken(techTail, "proper3") {
		bump(4)
	}
	if containsToken(techTail, "real") {
		// REAL PROPER / REAL REPACK outranks a single PROPER/REPACK.
		if rev >= 2 {
			bump(rev + 1)
		} else {
			bump(2)
		}
	}
	if m := reStandaloneVersion.FindStringSubmatch(techTail); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			bump(v)
		}
	}
	if m := reEpisodeRevDigit.FindStringSubmatch(low); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			bump(v)
		}
	}
	return rev
}

// EligibilityPolicy configures operational acquisition gates (kept separate from pure quality scoring).
type EligibilityPolicy struct {
	// MinAgeMinutes delays grabbing brand-new Usenet posts so articles have time to propagate across servers.
	MinAgeMinutes int
	// MaxRetentionDays skips Usenet posts older than the configured Usenet provider retention.
	MaxRetentionDays int
	// FreeSpaceBytes is the known available disk space on the target volume (0 = unknown/unchecked).
	FreeSpaceBytes int64
	// ReserveSpaceBytes is the configured safety floor to preserve after grabbing the candidate.
	ReserveSpaceBytes int64
}

// Eligibility describes whether a candidate release is operationally ready to grab right now.
type Eligibility struct {
	Allowed    bool      `json:"allowed"`
	Deferred   bool      `json:"deferred,omitempty"`
	RetryAfter time.Time `json:"retry_after,omitempty"`
	ReasonCode string    `json:"reason_code,omitempty"`
	Detail     string    `json:"detail,omitempty"`
}

// ParsePublishTime parses RSS/Newznab/Torznab/RFC3339 publication dates into UTC.
func ParsePublishTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC1123Z,
		time.RFC1123,
		time.RFC822Z,
		time.RFC822,
		time.RFC3339,
		time.RFC3339Nano,
		"Mon, 2 Jan 2006 15:04:05 -0700",
		"Mon, 2 Jan 2006 15:04:05 MST",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// EvaluateEligibility checks operational acquisition rules (Usenet MinAge propagation delay,
// provider retention ceiling, and pre-grab free disk space) deterministically without touching I/O.
func EvaluateEligibility(now time.Time, rel ParsedRelease, publishDate string, policy EligibilityPolicy) Eligibility {
	nowUTC := now.UTC()
	proto := NormalizeProtocol(rel.Protocol)

	if proto == "usenet" && (policy.MinAgeMinutes > 0 || policy.MaxRetentionDays > 0) {
		if pub, ok := ParsePublishTime(publishDate); ok {
			age := nowUTC.Sub(pub)
			if policy.MinAgeMinutes > 0 {
				minAge := time.Duration(policy.MinAgeMinutes) * time.Minute
				if age < minAge {
					retryAt := pub.Add(minAge)
					// Clamp far-future indexer clock skew so posts still respect MinAge without stalling for hours.
					if age < -5*time.Minute {
						retryAt = nowUTC.Add(minAge)
					}
					waitMin := int(retryAt.Sub(nowUTC).Minutes()) + 1
					if waitMin < 1 {
						waitMin = 1
					}
					return Eligibility{
						Allowed:    false,
						Deferred:   true,
						RetryAfter: retryAt,
						ReasonCode: "min_age_wait",
						Detail:     fmt.Sprintf("Usenet propagation delay: waiting %dm more before grabbing (MinAge %dm)", waitMin, policy.MinAgeMinutes),
					}
				}
			}
			if policy.MaxRetentionDays > 0 {
				retDays := policy.MaxRetentionDays
				if retDays > 100000 {
					retDays = 100000
				}
				maxAge := time.Duration(retDays) * 24 * time.Hour
				if age > maxAge {
					ageDays := int(age.Hours() / 24)
					return Eligibility{
						Allowed:    false,
						Deferred:   false,
						ReasonCode: "beyond_retention",
						Detail:     fmt.Sprintf("Usenet post is %d days old (exceeds configured %d-day retention)", ageDays, policy.MaxRetentionDays),
					}
				}
			}
		}
	}

	if policy.FreeSpaceBytes > 0 && (rel.SizeGB > 0 || math.IsNaN(rel.SizeGB)) {
		availAfterReserve := policy.FreeSpaceBytes - policy.ReserveSpaceBytes
		needFloat := rel.SizeGB * float64(1<<30)
		var needBytes int64
		if math.IsNaN(needFloat) || math.IsInf(needFloat, 0) || needFloat >= float64(math.MaxInt64) {
			needBytes = math.MaxInt64
		} else {
			needBytes = int64(needFloat)
		}
		if availAfterReserve < needBytes {
			return Eligibility{
				Allowed:    false,
				Deferred:   false,
				ReasonCode: "insufficient_disk_space",
				Detail:     fmt.Sprintf("Release needs %.1f GB, only %.1f GB available above safety floor", rel.SizeGB, float64(max(availAfterReserve, 0))/float64(1<<30)),
			}
		}
	}

	return Eligibility{Allowed: true}
}

// IsRevisionUpgrade reports whether candidate is a strictly higher monotonic revision than current
// (e.g. v1 -> v2 -> v3, REPACK -> REPACK2 -> REPACK3) for the same media quality.
func IsRevisionUpgrade(current, candidate ParsedRelease) bool {
	curRev := current.Revision
	if curRev < 1 {
		curRev = 1
	}
	candRev := candidate.Revision
	if candRev < 1 {
		candRev = 1
	}
	return candRev > curRev
}
