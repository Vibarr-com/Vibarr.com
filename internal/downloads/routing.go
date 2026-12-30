package downloads

import (
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
)

// Routing decides which download client receives a new download.
//
// Every client has a priority level (1 is tried first) and a weight. Each protocol has a mode:
//
//	priority  the first available client of the best level takes every download; the next one is
//	          used only while the first cannot take it.
//	ratio     clients on the same level share downloads by weight (3 and 1 means three of every
//	          four go to the first); lower levels are used only while the whole level above cannot
//	          take the download.
//
// Shares are counted per download, not per gigabyte.
const (
	RoutingModePriority = "priority"
	RoutingModeRatio    = "ratio"

	ProviderRolePrimary = "primary"
	ProviderRoleBackup  = "backup"

	MaxClientPriority = 99
	MaxClientWeight   = 100
	MaxClientActive   = 1000
	MaxClientSizeGB   = 100000
)

// NormalizeRoutingMode validates a routing mode; an empty value means the default (priority).
func NormalizeRoutingMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", RoutingModePriority:
		return RoutingModePriority, nil
	case RoutingModeRatio:
		return RoutingModeRatio, nil
	default:
		return "", errors.New("routing mode must be priority or ratio")
	}
}

// RoutingModeSettingKey names the general setting that stores a protocol's routing mode.
func RoutingModeSettingKey(protocol string) string {
	return protocol + "_routing_mode"
}

// clientRouting holds the routing columns of a download_clients row.
type clientRouting struct {
	Priority  int
	Weight    int
	Role      string
	Credit    int64
	MaxActive int
	MinSizeGB int
	MaxSizeGB int
}

const clientRoutingColumns = "priority, weight, provider_role, route_credit, max_active, min_size_gb, max_size_gb"

func (r *clientRouting) scanDest() []any {
	return []any{&r.Priority, &r.Weight, &r.Role, &r.Credit, &r.MaxActive, &r.MinSizeGB, &r.MaxSizeGB}
}

func (r clientRouting) weight() int {
	if r.Weight < 1 {
		return 1
	}
	return r.Weight
}

func (c clientCreds) isBackupProvider() bool {
	return c.Kind == ClientKindVibarrUsenet && c.Routing.Role == ProviderRoleBackup
}

// sortByRoutingOrder orders clients by level, then by the order they were added.
func sortByRoutingOrder(clients []clientCreds) {
	sort.SliceStable(clients, func(i, j int) bool {
		if clients[i].Routing.Priority != clients[j].Routing.Priority {
			return clients[i].Routing.Priority < clients[j].Routing.Priority
		}
		return clients[i].ID < clients[j].ID
	})
}

// routableClients returns the enabled clients of protocol that may be handed a new download, in
// routing order. Built-in backup providers only fill in missing articles, so they are left out
// unless no primary provider is enabled.
func routableClients(all []clientCreds, protocol string) []clientCreds {
	out := make([]clientCreds, 0, len(all))
	var backups []clientCreds
	primaryProvider := false
	for _, c := range all {
		if !c.Enabled || ProtocolForKind(c.Kind) != protocol {
			continue
		}
		if c.isBackupProvider() {
			backups = append(backups, c)
			continue
		}
		if c.Kind == ClientKindVibarrUsenet {
			primaryProvider = true
		}
		out = append(out, c)
	}
	if !primaryProvider {
		out = append(out, backups...)
	}
	sortByRoutingOrder(out)
	return out
}

// routingLevels groups clients that are already in routing order by priority level.
func routingLevels(ordered []clientCreds) [][]clientCreds {
	var levels [][]clientCreds
	for _, c := range ordered {
		if n := len(levels); n > 0 && levels[n-1][0].Routing.Priority == c.Routing.Priority {
			levels[n-1] = append(levels[n-1], c)
			continue
		}
		levels = append(levels, []clientCreds{c})
	}
	return levels
}

// rotationMember is one client taking part in a weighted rotation.
type rotationMember struct {
	ID     int64
	Weight int
	Credit int64
}

// rotationStep runs one step of a smooth weighted rotation: every member earns its weight, the
// member with the most credit takes the download and pays the sum of all weights. Over any run of
// downloads each member's count stays within one of its exact share, and turns are interleaved
// rather than served in blocks. It returns the index of the member whose turn it is and the credit
// change of every member; members is not modified. A member left out of a step (because it cannot
// take downloads right now) keeps its credit, so it neither loses its place nor gets a burst of
// downloads when it returns.
func rotationStep(members []rotationMember) (pick int, delta []int64) {
	delta = make([]int64, len(members))
	if len(members) == 0 {
		return -1, delta
	}
	var total, best int64
	pick = -1
	for i, m := range members {
		w := int64(m.Weight)
		if w < 1 {
			w = 1
		}
		total += w
		delta[i] = w
		if credit := m.Credit + w; pick < 0 || credit > best {
			pick, best = i, credit
		}
	}
	delta[pick] -= total
	return pick, delta
}

// addFault says whose fault a refused or failed add was, which decides whether another client may
// be tried.
type addFault int

const (
	// faultClient: this client could not take the release; another client may.
	faultClient addFault = iota
	// faultRelease: the release itself is unusable; no client would take it.
	faultRelease
	// faultUnknownOutcome: the client was sent the release but never answered, so it may have
	// accepted it. Sending it to another client could download it twice.
	faultUnknownOutcome
)

var releaseFaultTokens = []string{
	"invalid torrent", "corrupt torrent", "bad torrent", "invalid magnet", "hybrid torrent",
	"padding mismatch", "malformed", "not a valid", "invalid nzb", "corrupt nzb", "empty nzb",
	"built-in usenet rejected nzb", "rejected the nzb", "refused the nzb", "rejected the torrent",
	"refused the torrent", "blocked dangerous file", "http 415",
}

var neverSentTokens = []string{
	"dial tcp", "connection refused", "no such host", "network is unreachable", "no route to host",
	"invalid dial ip", "blocked link-local", "blocked metadata", "unsupported protocol scheme",
}

var unknownOutcomeTokens = []string{
	"deadline exceeded", "timeout", "timed out", "connection reset", "broken pipe", "unexpected eof",
	"server closed", "eof",
}

// classifyAddError decides whose fault a failed add was.
func classifyAddError(err error) addFault {
	if err == nil {
		return faultClient
	}
	low := strings.ToLower(err.Error())
	for _, tok := range releaseFaultTokens {
		if strings.Contains(low, tok) {
			return faultRelease
		}
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return faultClient
	}
	for _, tok := range neverSentTokens {
		if strings.Contains(low, tok) {
			return faultClient
		}
	}
	for _, tok := range unknownOutcomeTokens {
		if strings.Contains(low, tok) {
			return faultUnknownOutcome
		}
	}
	return faultClient
}

// isUnreachableError reports whether err means the client could not be contacted at all.
func isUnreachableError(err error) bool {
	if err == nil {
		return false
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, tok := range neverSentTokens {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// pushFailureSentence is the one plain sentence a failed grab reports: every client with its reason.
func pushFailureSentence(attempts []PushAttempt) string {
	type entry struct {
		name   string
		detail string
	}
	var order []int64
	last := map[int64]entry{}
	for _, a := range attempts {
		if a.OK {
			continue
		}
		if _, seen := last[a.ClientID]; !seen {
			order = append(order, a.ClientID)
		}
		last[a.ClientID] = entry{name: a.ClientName, detail: strings.TrimRight(strings.TrimSpace(a.Detail), ".")}
	}
	if len(order) == 0 {
		return ErrClientPushFailed.Error()
	}
	parts := make([]string, 0, len(order))
	for _, id := range order {
		parts = append(parts, fmt.Sprintf("%s: %s", last[id].name, last[id].detail))
	}
	if len(parts) == 1 {
		return "The download client could not take this release (" + parts[0] + ")."
	}
	return fmt.Sprintf("None of the %d download clients could take this release (%s).", len(parts), strings.Join(parts, "; "))
}
