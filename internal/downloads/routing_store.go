package downloads

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// RoutingMode returns the saved routing mode of a protocol (priority when nothing is saved).
func (s *Service) RoutingMode(ctx context.Context, protocol string) string {
	if s == nil || s.db == nil || s.db.Main == nil {
		return RoutingModePriority
	}
	return routingModeFrom(ctx, s.db.ReadMain(), protocol)
}

func routingModeFrom(ctx context.Context, q settingsReader, protocol string) string {
	var raw string
	if err := q.QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'general' AND key = ?", RoutingModeSettingKey(protocol),
	).Scan(&raw); err != nil {
		return RoutingModePriority
	}
	var saved string
	if json.Unmarshal([]byte(raw), &saved) != nil {
		return RoutingModePriority
	}
	mode, err := NormalizeRoutingMode(saved)
	if err != nil {
		return RoutingModePriority
	}
	return mode
}

// routingRow is the part of a download_clients row the level bookkeeping needs.
type routingRow struct {
	ID       int64
	Kind     string
	Enabled  bool
	Priority int
}

func loadRoutingRows(ctx context.Context, tx *sql.Tx) ([]routingRow, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, kind, enabled, priority FROM download_clients ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []routingRow
	for rows.Next() {
		var r routingRow
		var en int
		if err := rows.Scan(&r.ID, &r.Kind, &en, &r.Priority); err != nil {
			return nil, err
		}
		r.Enabled = en != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func rowsOfProtocol(rows []routingRow, protocol string) []routingRow {
	var out []routingRow
	for _, r := range rows {
		if ProtocolForKind(r.Kind) == protocol {
			out = append(out, r)
		}
	}
	return out
}

func sortRowsByLevel(rows []routingRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Priority != rows[j].Priority {
			return rows[i].Priority < rows[j].Priority
		}
		return rows[i].ID < rows[j].ID
	})
}

// ensureClientPriorities gives every client without a level one, so a database from before
// routing levels existed (or a restored backup of one) keeps sending downloads to the same
// clients in the same order as before.
func (s *Service) ensureClientPriorities(ctx context.Context) error {
	if s == nil || s.db == nil || s.db.Main == nil {
		return nil
	}
	var pending int
	if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM download_clients WHERE priority <= 0").Scan(&pending); err != nil || pending == 0 {
		return err
	}
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		return assignMissingPrioritiesTx(ctx, tx)
	})
}

// assignMissingPrioritiesTx numbers the clients that have no level yet.
//
// Clients without a level go after the highest existing level of their protocol, in the order they
// were added.
func assignMissingPrioritiesTx(ctx context.Context, tx *sql.Tx) error {
	all, err := loadRoutingRows(ctx, tx)
	if err != nil {
		return err
	}
	for _, protocol := range []string{"usenet", "torrent"} {
		rows := rowsOfProtocol(all, protocol)
		var missing []routingRow
		top := 0
		for _, r := range rows {
			if r.Priority <= 0 {
				missing = append(missing, r)
			} else if r.Priority > top {
				top = r.Priority
			}
		}
		if len(missing) == 0 {
			continue
		}
		for i, r := range missing {
			if _, err := tx.ExecContext(ctx, "UPDATE download_clients SET priority = ? WHERE id = ?", clampLevel(top+i+1), r.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func clampLevel(level int) int {
	if level < 1 {
		return 1
	}
	if level > MaxClientPriority {
		return MaxClientPriority
	}
	return level
}

// placeNewClientTx gives a client that was just inserted the level after every other client of its
// protocol. The owner can move it afterwards.
func placeNewClientTx(ctx context.Context, tx *sql.Tx, id int64, kind string) (int, error) {
	all, err := loadRoutingRows(ctx, tx)
	if err != nil {
		return 0, err
	}
	protocol := ProtocolForKind(kind)
	top := 0
	for _, r := range rowsOfProtocol(all, protocol) {
		if r.ID != id && r.Priority > top {
			top = r.Priority
		}
	}
	level := clampLevel(top + 1)
	if _, err := tx.ExecContext(ctx, "UPDATE download_clients SET priority = ? WHERE id = ?", level, id); err != nil {
		return 0, err
	}
	return level, resetRotationTx(ctx, tx, protocol)
}

func protocolKindsSQL(protocol string) string {
	if protocol == "torrent" {
		return "('" + ClientKindVibarrTorrent + "')"
	}
	return "('" + ClientKindVibarrUsenet + "')"
}

// resetRotationTx starts a protocol's ratio rotation afresh. It runs whenever the set of clients,
// their levels or their weights change, so shares are always counted from the moment of the change.
func resetRotationTx(ctx context.Context, tx *sql.Tx, protocol string) error {
	_, err := tx.ExecContext(ctx,
		"UPDATE download_clients SET route_credit = 0 WHERE route_credit <> 0 AND lower(kind) IN "+protocolKindsSQL(protocol))
	return err
}

// rotationCharge records one reserved turn so it can be handed back.
type rotationCharge struct {
	ids   []int64
	delta []int64
}

// reserveTurn picks which of the given clients takes the next download in ratio mode and charges
// the turn, in one write transaction, so two grabs running at the same time always get two
// different turns. The credits are read inside the transaction, never from a copy made earlier.
func (s *Service) reserveTurn(ctx context.Context, ids []int64) (int64, *rotationCharge, error) {
	if len(ids) == 0 {
		return 0, nil, errors.New("no client to route to")
	}
	var picked int64
	charge := &rotationCharge{}
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		members := make([]rotationMember, 0, len(ids))
		for _, id := range ids {
			m := rotationMember{ID: id}
			if err := tx.QueryRowContext(ctx, "SELECT weight, route_credit FROM download_clients WHERE id = ?", id).Scan(&m.Weight, &m.Credit); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return err
			}
			members = append(members, m)
		}
		pick, delta := rotationStep(members)
		if pick < 0 {
			return errors.New("no client to route to")
		}
		charge.ids = charge.ids[:0]
		charge.delta = delta
		for i, m := range members {
			charge.ids = append(charge.ids, m.ID)
			if delta[i] == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, "UPDATE download_clients SET route_credit = route_credit + ? WHERE id = ?", delta[i], m.ID); err != nil {
				return err
			}
		}
		picked = members[pick].ID
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return picked, charge, nil
}

// refundTurn hands a reserved turn back after the client that was picked could not take the
// download, so only a client that accepted a download is ever charged for one.
func (s *Service) refundTurn(ctx context.Context, charge *rotationCharge) {
	if charge == nil {
		return
	}
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for i, id := range charge.ids {
			if charge.delta[i] == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, "UPDATE download_clients SET route_credit = route_credit - ? WHERE id = ?", charge.delta[i], id); err != nil {
				return err
			}
		}
		return nil
	})
}

// ClientOrderInput sets the routing levels of one protocol: Levels[0] holds the clients tried
// first; clients listed together share a level.
type ClientOrderInput struct {
	Protocol string    `json:"protocol"`
	Levels   [][]int64 `json:"levels"`
}

// SetClientOrder saves the routing levels of one protocol in a single step. Clients of the
// protocol that are not listed keep their relative order after the listed ones.
func (s *Service) SetClientOrder(ctx context.Context, in ClientOrderInput) error {
	protocol, err := NormalizeProtocol(in.Protocol)
	if err != nil {
		return errors.New("protocol must be usenet or torrent")
	}
	if err := s.ensureClientPriorities(ctx); err != nil {
		return err
	}
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		all, err := loadRoutingRows(ctx, tx)
		if err != nil {
			return err
		}
		rows := rowsOfProtocol(all, protocol)
		known := make(map[int64]bool, len(rows))
		for _, r := range rows {
			known[r.ID] = true
		}
		seen := map[int64]bool{}
		level := 0
		assign := func(id int64, lvl int) error {
			_, err := tx.ExecContext(ctx, "UPDATE download_clients SET priority = ? WHERE id = ?", clampLevel(lvl), id)
			return err
		}
		for _, group := range in.Levels {
			if len(group) == 0 {
				continue
			}
			level++
			if level > MaxClientPriority {
				return fmt.Errorf("at most %d levels are supported", MaxClientPriority)
			}
			for _, id := range group {
				if !known[id] {
					return fmt.Errorf("download client %d is not a %s client", id, protocol)
				}
				if seen[id] {
					return fmt.Errorf("download client %d is listed twice", id)
				}
				seen[id] = true
				if err := assign(id, level); err != nil {
					return err
				}
			}
		}
		if len(seen) == 0 {
			return errors.New("list at least one download client")
		}
		sortRowsByLevel(rows)
		previous := -1
		for _, r := range rows {
			if seen[r.ID] {
				continue
			}
			if r.Priority != previous {
				level++
				previous = r.Priority
			}
			if err := assign(r.ID, level); err != nil {
				return err
			}
		}
		return resetRotationTx(ctx, tx, protocol)
	})
}

// validateRoutingPatch checks the routing fields of a client edit and returns the values to store.
func validateRoutingPatch(kind string, cur clientRouting, in PatchClientInput) (clientRouting, error) {
	next := cur
	if in.Priority != nil {
		if *in.Priority < 1 || *in.Priority > MaxClientPriority {
			return cur, fmt.Errorf("priority must be a whole number from 1 (tried first) to %d", MaxClientPriority)
		}
		next.Priority = *in.Priority
	}
	if in.Weight != nil {
		if *in.Weight < 1 || *in.Weight > MaxClientWeight {
			return cur, fmt.Errorf("weight must be a whole number from 1 to %d", MaxClientWeight)
		}
		next.Weight = *in.Weight
	}
	if in.ProviderRole != nil {
		role := strings.ToLower(strings.TrimSpace(*in.ProviderRole))
		if role != ProviderRolePrimary && role != ProviderRoleBackup {
			return cur, errors.New("provider role must be primary or backup")
		}
		if role == ProviderRoleBackup && kind != ClientKindVibarrUsenet {
			return cur, errors.New("only a built-in Usenet provider can be a backup provider")
		}
		next.Role = role
	}
	if kind != ClientKindVibarrUsenet {
		next.Role = ProviderRolePrimary
	}
	if in.MaxActive != nil {
		if *in.MaxActive < 0 || *in.MaxActive > MaxClientActive {
			return cur, fmt.Errorf("the limit on downloads at once must be from 0 (no limit) to %d", MaxClientActive)
		}
		next.MaxActive = *in.MaxActive
	}
	if in.MinSizeGB != nil {
		if *in.MinSizeGB < 0 || *in.MinSizeGB > MaxClientSizeGB {
			return cur, fmt.Errorf("the smallest download size must be from 0 (no limit) to %d GB", MaxClientSizeGB)
		}
		next.MinSizeGB = *in.MinSizeGB
	}
	if in.MaxSizeGB != nil {
		if *in.MaxSizeGB < 0 || *in.MaxSizeGB > MaxClientSizeGB {
			return cur, fmt.Errorf("the largest download size must be from 0 (no limit) to %d GB", MaxClientSizeGB)
		}
		next.MaxSizeGB = *in.MaxSizeGB
	}
	if next.MaxSizeGB > 0 && next.MinSizeGB > next.MaxSizeGB {
		return cur, errors.New("the smallest download size cannot be larger than the largest")
	}
	return next, nil
}

// saveRoutingPatchTx stores the routing fields of a client edit inside the edit's transaction.
func saveRoutingPatchTx(ctx context.Context, tx *sql.Tx, id int64, cur, next clientRouting, protocolBefore, protocolAfter string) error {
	if _, err := tx.ExecContext(ctx,
		"UPDATE download_clients SET priority = ?, weight = ?, provider_role = ?, max_active = ?, min_size_gb = ?, max_size_gb = ? WHERE id = ?",
		next.Priority, next.weight(), firstNonEmpty(next.Role, ProviderRolePrimary), next.MaxActive, next.MinSizeGB, next.MaxSizeGB, id); err != nil {
		return err
	}
	if cur.Priority == next.Priority && cur.weight() == next.weight() && cur.Role == next.Role && protocolBefore == protocolAfter {
		return nil
	}
	if err := resetRotationTx(ctx, tx, protocolAfter); err != nil {
		return err
	}
	if protocolBefore != protocolAfter {
		return resetRotationTx(ctx, tx, protocolBefore)
	}
	return nil
}

// grabRoute hands out the clients to try for one grab, in order, and keeps the ratio rotation
// honest while doing so.
type grabRoute struct {
	s       *Service
	mode    string
	groups  [][]clientCreds
	skipped []PushAttempt
	charge  *rotationCharge
	turn    bool
}

// planRoute works out which clients may take this grab and in which order they are tried:
// clients that are ready first, then clients that would only queue it (paused, disk nearly full,
// at their limit), then clients that failed moments ago, each by level. Clients whose size limits
// exclude this download are never tried; their reason is kept for the report.
func (s *Service) planRoute(ctx context.Context, protocol string, clients []clientCreds, sizeBytes int64) *grabRoute {
	route := &grabRoute{s: s, mode: s.RoutingMode(ctx, protocol)}
	states := s.clientStates(ctx, routableClients(clients, protocol), sizeBytes)
	for _, class := range []availability{availReady, availBusy, availCooling} {
		var members []clientCreds
		for _, st := range states {
			if st.Avail == class {
				members = append(members, st.Client)
			}
		}
		route.groups = append(route.groups, routingLevels(members)...)
	}
	for _, st := range states {
		if st.Avail == availBlocked {
			route.skipped = append(route.skipped, PushAttempt{
				ClientID: st.Client.ID, ClientName: st.Client.Name, OK: false, Detail: "not tried: " + st.Detail,
			})
		}
	}
	return route
}

// next returns the client to try now. In ratio mode the turn inside a level is reserved before
// the client is contacted.
func (r *grabRoute) next(ctx context.Context) (clientCreds, bool) {
	for len(r.groups) > 0 && len(r.groups[0]) == 0 {
		r.groups = r.groups[1:]
	}
	if len(r.groups) == 0 {
		return clientCreds{}, false
	}
	group := r.groups[0]
	idx := 0
	r.charge, r.turn = nil, false
	if r.mode == RoutingModeRatio && len(group) > 1 {
		ids := make([]int64, len(group))
		for i, c := range group {
			ids[i] = c.ID
		}
		if picked, charge, err := r.s.reserveTurn(ctx, ids); err == nil {
			for i, c := range group {
				if c.ID == picked {
					idx = i
				}
			}
			r.charge, r.turn = charge, true
		}
	}
	c := group[idx]
	r.groups[0] = append(append([]clientCreds{}, group[:idx]...), group[idx+1:]...)
	return c, true
}

// giveBack returns the reserved turn after the client just handed out could not take the download.
func (r *grabRoute) giveBack(ctx context.Context) {
	if r.charge != nil {
		r.s.refundTurn(context.WithoutCancel(ctx), r.charge)
		r.charge = nil
	}
}

// publishFailover records in the activity log that a download went to another client than the
// first choice, and why.
func (s *Service) publishFailover(ctx context.Context, releaseTitle, protocol string, chosen *clientCreds, attempts []PushAttempt) {
	if chosen == nil || len(attempts) < 2 {
		return
	}
	s.gateMu.RLock()
	evPub := s.events
	s.gateMu.RUnlock()
	if evPub == nil {
		return
	}
	_, _ = evPub.Publish(ctx, "download.client_failover", map[string]any{
		"source":        grabSourceFromContext(ctx),
		"release_title": releaseTitle,
		"protocol":      protocol,
		"client_id":     chosen.ID,
		"client_name":   chosen.Name,
		"attempts":      attempts,
	}, "download", protocol)
}

// RouteClientState describes one client in a routing preview.
type RouteClientState struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Enabled   bool   `json:"enabled"`
	Priority  int    `json:"priority"`
	Weight    int    `json:"weight"`
	Role      string `json:"provider_role"`
	SharePct  int    `json:"share_pct"`
	Status    string `json:"status"`
	Code      string `json:"code"`
	Detail    string `json:"detail"`
	IsNext    bool   `json:"is_next"`
	MaxActive int    `json:"max_active"`
	MinSizeGB int    `json:"min_size_gb"`
	MaxSizeGB int    `json:"max_size_gb"`
}

// RoutePreview answers "which client gets the next download of this protocol, and why".
type RoutePreview struct {
	Protocol   string             `json:"protocol"`
	Mode       string             `json:"mode"`
	NextID     int64              `json:"next_id"`
	NextName   string             `json:"next_name"`
	ReasonCode string             `json:"reason_code"`
	Reason     string             `json:"reason"`
	Clients    []RouteClientState `json:"clients"`
	CheckedAt  string             `json:"checked_at"`
}

// PreviewRoute reports which client would be handed the next download of the protocol without
// sending anything or changing the rotation. sizeBytes may be 0 when the size is not known.
func (s *Service) PreviewRoute(ctx context.Context, protocol string, sizeBytes int64) (RoutePreview, error) {
	norm, err := NormalizeProtocol(protocol)
	if err != nil {
		return RoutePreview{}, errors.New("protocol must be usenet or torrent")
	}
	if err := s.ensureClientPriorities(ctx); err != nil {
		return RoutePreview{}, err
	}
	all, err := s.listCreds(ctx)
	if err != nil {
		return RoutePreview{}, err
	}
	out := RoutePreview{
		Protocol:  norm,
		Mode:      s.RoutingMode(ctx, norm),
		Clients:   []RouteClientState{},
		CheckedAt: s.nowUTC().Format(time.RFC3339),
	}
	routable := routableClients(all, norm)
	states := s.clientStates(ctx, routable, sizeBytes)
	stateByID := make(map[int64]clientState, len(states))
	for _, st := range states {
		stateByID[st.Client.ID] = st
	}

	var group []clientCreds
	groupClass := availBlocked
	for _, class := range []availability{availReady, availBusy, availCooling} {
		var members []clientCreds
		for _, st := range states {
			if st.Avail == class {
				members = append(members, st.Client)
			}
		}
		if levels := routingLevels(members); len(levels) > 0 {
			group, groupClass = levels[0], class
			break
		}
	}
	shares := map[int64]int{}
	if len(group) > 0 {
		next := group[0]
		out.ReasonCode = "first_available"
		if len(routable) == 1 {
			out.ReasonCode = "only_client"
		}
		if out.Mode == RoutingModeRatio && len(group) > 1 {
			members := make([]rotationMember, len(group))
			total := 0
			for i, c := range group {
				members[i] = rotationMember{ID: c.ID, Weight: c.Routing.weight(), Credit: c.Routing.Credit}
				total += c.Routing.weight()
			}
			pick, _ := rotationStep(members)
			next = group[pick]
			out.ReasonCode = "ratio_turn"
			for _, c := range group {
				shares[c.ID] = int(float64(c.Routing.weight())*100/float64(total) + 0.5)
			}
		} else {
			shares[next.ID] = 100
		}
		if groupClass != availReady {
			out.ReasonCode = "last_resort"
		}
		out.NextID, out.NextName = next.ID, next.Name
	} else {
		out.ReasonCode = "no_client"
		if len(routable) > 0 {
			out.ReasonCode = "all_blocked"
		}
	}
	out.Reason = previewSentence(out, len(group))

	listed := make([]clientCreds, 0, len(all))
	for _, c := range all {
		if ProtocolForKind(c.Kind) == norm {
			listed = append(listed, c)
		}
	}
	sortByRoutingOrder(listed)
	for _, c := range listed {
		row := RouteClientState{
			ID: c.ID, Name: c.Name, Kind: c.Kind, Enabled: c.Enabled,
			Priority: c.Routing.Priority, Weight: c.Routing.weight(), Role: firstNonEmpty(c.Routing.Role, ProviderRolePrimary),
			SharePct: shares[c.ID], IsNext: c.ID == out.NextID && out.NextID != 0,
			MaxActive: c.Routing.MaxActive, MinSizeGB: c.Routing.MinSizeGB, MaxSizeGB: c.Routing.MaxSizeGB,
		}
		switch st, ok := stateByID[c.ID]; {
		case !c.Enabled:
			row.Status, row.Code = "off", "disabled"
		case ok:
			row.Status, row.Code, row.Detail = st.Avail.String(), st.Code, st.Detail
		default:
			row.Status, row.Code = "backup", "backup"
		}
		out.Clients = append(out.Clients, row)
	}
	return out, nil
}

func previewSentence(p RoutePreview, levelSize int) string {
	switch p.ReasonCode {
	case "only_client":
		return fmt.Sprintf("%s gets the next download: it is the only %s client that is switched on.", p.NextName, p.Protocol)
	case "first_available":
		return fmt.Sprintf("%s gets the next download: it is the first client in the order that can take it right now.", p.NextName)
	case "ratio_turn":
		return fmt.Sprintf("%s gets the next download: it is its turn among the %d clients sharing the top level.", p.NextName, levelSize)
	case "last_resort":
		return fmt.Sprintf("%s gets the next download as a last resort: no client is fully ready right now.", p.NextName)
	case "all_blocked":
		return "No client can take the next download right now. See the reason next to each client."
	default:
		return fmt.Sprintf("No %s client is switched on, so new downloads wait in the queue.", p.Protocol)
	}
}
