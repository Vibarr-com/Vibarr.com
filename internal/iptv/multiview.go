package iptv

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"weak"
)

const (
	// MaxMultiviewTiles caps a single Multiview grid so one viewer cannot exhaust provider
	// connections or all server remux slots, even when signed in as the owner.
	MaxMultiviewTiles = 4

	// DefaultMultiviewGroupTTL bounds how long an idle prepared Multiview reservation holds
	// screen capacity before its tile streams connect (or after all tiles stop).
	DefaultMultiviewGroupTTL = 45 * time.Second

	multiviewTagSep = "\x1f"
)

// ErrScreensInUse reports that household screen capacity cannot fit the requested Multiview grid.
var ErrScreensInUse = errors.New("not enough Live TV screens are free for this multiview layout")

// ScreensInUseError carries the screen counts behind an ErrScreensInUse refusal.
type ScreensInUseError struct {
	Needed    int
	Available int
	Max       int
}

func (e *ScreensInUseError) Error() string {
	return fmt.Sprintf("multiview needs %d Live TV screens, but only %d of %d household screens are free", e.Needed, e.Available, e.Max)
}

func (e *ScreensInUseError) Unwrap() error { return ErrScreensInUse }

// MultiviewTile describes one validated channel tile in a prepared Multiview grid.
type MultiviewTile struct {
	ChannelID  int64    `json:"channel_id"`
	Name       string   `json:"name"`
	Number     string   `json:"number"`
	GroupTitle string   `json:"group_title"`
	LogoURL    string   `json:"logo_url"`
	KidSafe    bool     `json:"kid_safe,omitempty"`
	StreamPath string   `json:"stream_path"`
	OnNow      *Program `json:"on_now,omitempty"`
	UpNext     *Program `json:"up_next,omitempty"`
}

// MultiviewLayout is returned once a Multiview channel grid passes policy, visibility, and screen admission.
type MultiviewLayout struct {
	GroupID    string          `json:"multiview_group_id"`
	Layout     string          `json:"layout"`
	ChannelIDs []int64         `json:"channel_ids"`
	Tiles      []MultiviewTile `json:"tiles"`
	MaxTiles   int             `json:"max_tiles"`
}

// MultiviewGroup tracks an admitted N-tile grid for one viewer so sibling tiles never evict each other.
type MultiviewGroup struct {
	ID         string
	Viewer     string
	UserID     int64
	IsOwner    bool
	ChannelIDs []int64
	channels   map[string]bool
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// HasChannel reports whether channelKey (for example "ch:42") belongs to this Multiview group.
func (g *MultiviewGroup) HasChannel(channelKey string) bool {
	if g == nil {
		return false
	}
	return g.channels[channelKey]
}

// MultiviewTracker coordinates multi-tile screen reservations on top of ViewerSlots.
type MultiviewTracker struct {
	slots    *ViewerSlots
	groupTTL time.Duration
	groups   map[string]*MultiviewGroup // guarded by slots.mu
}

// NewMultiviewTracker builds a tracker bound to slots.
func NewMultiviewTracker(slots *ViewerSlots) *MultiviewTracker {
	if slots == nil {
		slots = NewViewerSlots()
	}
	return &MultiviewTracker{
		slots:    slots,
		groupTTL: DefaultMultiviewGroupTTL,
		groups:   map[string]*MultiviewGroup{},
	}
}

var (
	mvRegistryMu   sync.Mutex
	mvSlotTrackers = map[weak.Pointer[ViewerSlots]]*MultiviewTracker{}
	mvServiceSlots = map[weak.Pointer[Service]]*ViewerSlots{}
)

// Multiview returns the MultiviewTracker associated with v, creating one lazily if needed.
func (v *ViewerSlots) Multiview() *MultiviewTracker {
	mvRegistryMu.Lock()
	defer mvRegistryMu.Unlock()
	for k := range mvSlotTrackers {
		if k.Value() == nil {
			delete(mvSlotTrackers, k)
		}
	}
	wp := weak.Make(v)
	if tr, ok := mvSlotTrackers[wp]; ok {
		return tr
	}
	tr := NewMultiviewTracker(v)
	mvSlotTrackers[wp] = tr
	return tr
}

// AttachViewerSlots binds a shared household ViewerSlots limiter to s.
func (s *Service) AttachViewerSlots(slots *ViewerSlots) {
	if s == nil || slots == nil {
		return
	}
	mvRegistryMu.Lock()
	defer mvRegistryMu.Unlock()
	for k := range mvServiceSlots {
		if k.Value() == nil {
			delete(mvServiceSlots, k)
		}
	}
	mvServiceSlots[weak.Make(s)] = slots
}

// ViewerSlots returns the household ViewerSlots bound to s, creating a default instance if none was attached.
func (s *Service) ViewerSlots() *ViewerSlots {
	mvRegistryMu.Lock()
	defer mvRegistryMu.Unlock()
	for k := range mvServiceSlots {
		if k.Value() == nil {
			delete(mvServiceSlots, k)
		}
	}
	wp := weak.Make(s)
	if slots, ok := mvServiceSlots[wp]; ok && slots != nil {
		return slots
	}
	slots := NewViewerSlots()
	mvServiceSlots[wp] = slots
	return slots
}

func multiviewTileViewerKey(baseViewer, groupID, channelKey string) string {
	return baseViewer + multiviewTagSep + "mv:" + groupID + multiviewTagSep + channelKey
}

func splitViewerTag(slotViewer string) (baseViewer, groupID string) {
	i := strings.Index(slotViewer, multiviewTagSep)
	if i < 0 {
		return slotViewer, ""
	}
	baseViewer = slotViewer[:i]
	rest := slotViewer[i+len(multiviewTagSep):]
	if strings.HasPrefix(rest, "mv:") {
		rest = rest[3:]
		if j := strings.Index(rest, multiviewTagSep); j >= 0 {
			groupID = rest[:j]
		} else {
			groupID = rest
		}
	}
	return baseViewer, groupID
}

func normalizeMultiviewChannelIDs(channelIDs []int64) ([]int64, error) {
	if len(channelIDs) == 0 {
		return nil, inputErr("select at least one channel for multiview")
	}
	if len(channelIDs) > MaxMultiviewTiles {
		return nil, inputErr("multiview supports at most %d channels at once", MaxMultiviewTiles)
	}
	seen := make(map[int64]bool, len(channelIDs))
	out := make([]int64, 0, len(channelIDs))
	for _, id := range channelIDs {
		if id <= 0 {
			return nil, inputErr("invalid channel id in multiview layout")
		}
		if seen[id] {
			return nil, inputErr("each multiview tile must use a distinct channel")
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, nil
}

func multiviewLayoutCode(n int) string {
	switch {
	case n <= 1:
		return "1x1"
	case n == 2:
		return "1x2"
	default:
		return "2x2"
	}
}

func newMultiviewGroupID() string {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(raw[:])
}

// pruneLocked removes expired viewer slots and expired Multiview groups. Caller must hold t.slots.mu.
func (t *MultiviewTracker) pruneLocked(now time.Time) {
	for k, slot := range t.slots.viewers {
		if slot.active == 0 && !now.Before(slot.until) {
			delete(t.slots.viewers, k)
		}
	}
	activeByGroup := map[string]bool{}
	for _, slot := range t.slots.viewers {
		if slot.active > 0 || now.Before(slot.until) {
			if _, gid := splitViewerTag(slot.viewer); gid != "" {
				activeByGroup[gid] = true
			}
		}
	}
	for gid, g := range t.groups {
		if activeByGroup[gid] {
			ttl := t.groupTTL
			if ttl <= 0 {
				ttl = DefaultMultiviewGroupTTL
			}
			if exp := now.Add(ttl); exp.After(g.ExpiresAt) {
				g.ExpiresAt = exp
			}
			continue
		}
		if !now.Before(g.ExpiresAt) {
			delete(t.groups, gid)
		}
	}
}

// otherHouseholdScreensLocked counts screens held or reserved by household viewers other than viewer.
// Caller must hold t.slots.mu and have called pruneLocked(now).
func (t *MultiviewTracker) otherHouseholdScreensLocked(viewer string, now time.Time) int {
	perViewerActual := map[string]int{}
	for _, slot := range t.slots.viewers {
		if slot.active == 0 && !now.Before(slot.until) {
			continue
		}
		base, _ := splitViewerTag(slot.viewer)
		if base == viewer {
			continue
		}
		perViewerActual[base]++
	}
	perViewerReserved := map[string]int{}
	for _, g := range t.groups {
		if g.IsOwner || g.Viewer == viewer || !now.Before(g.ExpiresAt) {
			continue
		}
		if n := len(g.ChannelIDs); n > perViewerReserved[g.Viewer] {
			perViewerReserved[g.Viewer] = n
		}
	}
	total := 0
	seen := map[string]bool{}
	for base, actual := range perViewerActual {
		seen[base] = true
		if res := perViewerReserved[base]; res > actual {
			total += res
		} else {
			total += actual
		}
	}
	for base, res := range perViewerReserved {
		if !seen[base] {
			total += res
		}
	}
	return total
}

// WouldAdmitMultiview performs a non-mutating atomic dry-run check reporting whether viewer can fit
// len(channelIDs) tiles inside maxHouseholdScreens without evicting another viewer's stream.
func (v *ViewerSlots) WouldAdmitMultiview(viewer string, isOwner bool, channelIDs []int64, maxHouseholdScreens int) bool {
	cleanIDs, err := normalizeMultiviewChannelIDs(channelIDs)
	if err != nil {
		return false
	}
	if isOwner {
		return true
	}
	if maxHouseholdScreens <= 0 {
		return false
	}
	tr := v.Multiview()
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.Now()
	tr.pruneLocked(now)
	others := tr.otherHouseholdScreensLocked(viewer, now)
	avail := maxHouseholdScreens - others
	return avail >= len(cleanIDs)
}

// AdmitMultiviewGroup atomically checks screen capacity for all N tiles before admitting the group.
// If capacity is insufficient, no existing stream of viewer (or anyone else) is evicted.
// Once admitted, any old slots of viewer for channels outside channelIDs are cancelled, while any
// already-running tile for a channel inside channelIDs is kept alive.
func (v *ViewerSlots) AdmitMultiviewGroup(viewer string, userID int64, isOwner bool, channelIDs []int64, maxHouseholdScreens int) (*MultiviewGroup, error) {
	cleanIDs, err := normalizeMultiviewChannelIDs(channelIDs)
	if err != nil {
		return nil, err
	}
	if viewer == "" {
		viewer = "user:" + strconv.FormatInt(userID, 10)
	}
	tr := v.Multiview()
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.Now()
	tr.pruneLocked(now)

	needed := len(cleanIDs)
	if !isOwner {
		if maxHouseholdScreens <= 0 {
			return nil, &ScreensInUseError{Needed: needed, Available: 0, Max: maxHouseholdScreens}
		}
		others := tr.otherHouseholdScreensLocked(viewer, now)
		avail := maxHouseholdScreens - others
		if avail < 0 {
			avail = 0
		}
		if needed > avail {
			return nil, &ScreensInUseError{Needed: needed, Available: avail, Max: maxHouseholdScreens}
		}
	}

	chSet := make(map[string]bool, needed)
	for _, id := range cleanIDs {
		chSet["ch:"+strconv.FormatInt(id, 10)] = true
	}

	// Replace any older Multiview group owned by this viewer and stop only streams of this viewer
	// whose channels are not part of the newly admitted grid.
	for gid, existing := range tr.groups {
		if existing.Viewer == viewer {
			delete(tr.groups, gid)
		}
	}
	gid := newMultiviewGroupID()
	for k, slot := range v.viewers {
		base, _ := splitViewerTag(slot.viewer)
		if base != viewer {
			continue
		}
		if chSet[slot.channel] {
			// Migrate the surviving channel slot into the new Multiview group so sibling tiles cannot evict it.
			tileViewer := multiviewTileViewerKey(viewer, gid, slot.channel)
			tileKey := viewerSlotKey(tileViewer, slot.channel)
			if kept, dup := v.viewers[tileKey]; !dup || kept == slot {
				delete(v.viewers, k)
				slot.viewer = tileViewer
				v.viewers[tileKey] = slot
				continue
			}
			// A second stream of the same channel cannot share the tile's screen: stop it below.
		}
		delete(v.viewers, k)
		slot.gone = true
		for _, cancel := range slot.cancels {
			cancel()
		}
	}

	ttl := tr.groupTTL
	if ttl <= 0 {
		ttl = DefaultMultiviewGroupTTL
	}
	grp := &MultiviewGroup{
		ID:         gid,
		Viewer:     viewer,
		UserID:     userID,
		IsOwner:    isOwner,
		ChannelIDs: append([]int64(nil), cleanIDs...),
		channels:   chSet,
		CreatedAt:  now,
		ExpiresAt:  now.Add(ttl),
	}
	tr.groups[gid] = grp
	return grp, nil
}

// ActiveMultiviewGroup returns a copy of an active Multiview group if it has not expired.
func (v *ViewerSlots) ActiveMultiviewGroup(groupID string) (*MultiviewGroup, bool) {
	if groupID == "" {
		return nil, false
	}
	tr := v.Multiview()
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.Now()
	tr.pruneLocked(now)
	g, ok := tr.groups[groupID]
	if !ok {
		return nil, false
	}
	cp := *g
	cp.ChannelIDs = append([]int64(nil), g.ChannelIDs...)
	return &cp, true
}

// MultiviewGroupForChannel returns the id of viewer's live Multiview group that holds channel.
// Playlist sub-requests do not carry the group id, so the tile is found by viewer and channel.
func (v *ViewerSlots) MultiviewGroupForChannel(viewer, channel string) (string, bool) {
	tr := v.Multiview()
	v.mu.Lock()
	defer v.mu.Unlock()
	tr.pruneLocked(v.Now())
	for gid, g := range tr.groups {
		if g.Viewer == viewer && g.HasChannel(channel) {
			return gid, true
		}
	}
	return "", false
}

// ReleaseMultiviewGroup cancels all active tile slots in groupID and frees its screen reservation.
func (v *ViewerSlots) ReleaseMultiviewGroup(groupID string) {
	if groupID == "" {
		return
	}
	tr := v.Multiview()
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(tr.groups, groupID)
	for k, slot := range v.viewers {
		if _, gid := splitViewerTag(slot.viewer); gid == groupID {
			delete(v.viewers, k)
			slot.gone = true
			for _, cancel := range slot.cancels {
				cancel()
			}
		}
	}
}

// ClaimMultiviewChannel claims a household screen for one tile inside an admitted MultiviewGroup.
// Unlike ClaimChannel, it never steals a lingering slot from or evicts a sibling tile in the same group.
func (v *ViewerSlots) ClaimMultiviewChannel(parent context.Context, viewer, groupID, channel string, max int) (context.Context, func(linger bool), bool) {
	tr := v.Multiview()
	v.mu.Lock()
	now := v.Now()
	tr.pruneLocked(now)
	g, ok := tr.groups[groupID]
	if !ok || g.Viewer != viewer || !g.HasChannel(channel) {
		v.mu.Unlock()
		return nil, nil, false
	}
	ttl := tr.groupTTL
	if ttl <= 0 {
		ttl = DefaultMultiviewGroupTTL
	}
	if exp := now.Add(ttl); exp.After(g.ExpiresAt) {
		g.ExpiresAt = exp
	}
	tileViewer := multiviewTileViewerKey(viewer, groupID, channel)
	v.mu.Unlock()

	// Use takeOver=false with a per-tile viewer identity so sibling tiles never steal or evict each other.
	return v.acquire(parent, tileViewer, channel, max, false)
}

// MultiviewPrepareInput holds the caller context and parameters for PrepareMultiview.
type MultiviewPrepareInput struct {
	UserID              int64
	Viewer              string
	IsOwner             bool
	KidsOnly            bool
	ChannelIDs          []int64
	MaxHouseholdScreens int
	Slots               *ViewerSlots
}

// ValidateMultiviewLayout verifies that channelIDs (1..4) exist, are enabled (and kid-safe if userID is
// a kid account), and atomically checks household screen capacity before admitting a MultiviewGroup.
func (s *Service) ValidateMultiviewLayout(ctx context.Context, userID int64, isOwner bool, channelIDs []int64, maxHouseholdScreens int) (*MultiviewLayout, error) {
	kidsOnly := false
	if !isOwner && s != nil && s.db != nil && s.db.Main != nil && userID > 0 {
		var role string
		var disabled int
		err := s.db.Main.QueryRowContext(ctx, "SELECT role, disabled FROM users WHERE id = ?", userID).Scan(&role, &disabled)
		if err == nil {
			if disabled != 0 {
				return nil, inputErr("user account is disabled")
			}
			if role == "kid" {
				kidsOnly = true
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return s.PrepareMultiview(ctx, MultiviewPrepareInput{
		UserID:              userID,
		Viewer:              "user:" + strconv.FormatInt(userID, 10),
		IsOwner:             isOwner,
		KidsOnly:            kidsOnly,
		ChannelIDs:          channelIDs,
		MaxHouseholdScreens: maxHouseholdScreens,
		Slots:               s.ViewerSlots(),
	})
}

// PrepareMultiview validates every channel in in.ChannelIDs (1..4), attaches live OnNow/UpNext guide
// entries, and atomically admits the group against in.Slots without self-evicting sibling tiles.
func (s *Service) PrepareMultiview(ctx context.Context, in MultiviewPrepareInput) (*MultiviewLayout, error) {
	cleanIDs, err := normalizeMultiviewChannelIDs(in.ChannelIDs)
	if err != nil {
		return nil, err
	}
	slots := in.Slots
	if slots == nil {
		slots = s.ViewerSlots()
	}
	viewer := strings.TrimSpace(in.Viewer)
	if viewer == "" {
		viewer = "user:" + strconv.FormatInt(in.UserID, 10)
	}

	// Perform a read-only capacity check before loading channel rows and EPG programs.
	if !in.IsOwner {
		if in.MaxHouseholdScreens <= 0 {
			return nil, &ScreensInUseError{Needed: len(cleanIDs), Available: 0, Max: in.MaxHouseholdScreens}
		}
		if !slots.WouldAdmitMultiview(viewer, false, cleanIDs, in.MaxHouseholdScreens) {
			tr := slots.Multiview()
			slots.mu.Lock()
			now := slots.Now()
			tr.pruneLocked(now)
			avail := in.MaxHouseholdScreens - tr.otherHouseholdScreensLocked(viewer, now)
			slots.mu.Unlock()
			if avail < 0 {
				avail = 0
			}
			return nil, &ScreensInUseError{Needed: len(cleanIDs), Available: avail, Max: in.MaxHouseholdScreens}
		}
	}

	chans := make([]Channel, 0, len(cleanIDs))
	for _, id := range cleanIDs {
		c, gerr := s.GetChannel(ctx, id, ChannelFilter{KidsOnly: in.KidsOnly})
		if gerr != nil {
			return nil, gerr
		}
		if _, uerr := ValidateURL(c.streamURL); uerr != nil {
			return nil, ErrNotFound
		}
		chans = append(chans, c)
	}

	now := s.now()
	until := now.Add(6 * time.Hour)
	if idx, lerr := s.loadPrograms(ctx, now, until, chans, newChannelMatcher(chans), false); lerr == nil && idx != nil {
		for i := range chans {
			chans[i].OnNow, chans[i].UpNext = pickNowNext(shiftedPrograms(idx.programsFor(chans[i]), chans[i].guideShift, now, until), now)
		}
	}

	grp, err := slots.AdmitMultiviewGroup(viewer, in.UserID, in.IsOwner, cleanIDs, in.MaxHouseholdScreens)
	if err != nil {
		return nil, err
	}

	tiles := make([]MultiviewTile, 0, len(chans))
	for _, c := range chans {
		logo := ""
		if c.LogoURL != "" {
			logo = LogoPath(c.ID)
		}
		tiles = append(tiles, MultiviewTile{
			ChannelID:  c.ID,
			Name:       c.Name,
			Number:     c.Number,
			GroupTitle: c.GroupTitle,
			LogoURL:    logo,
			KidSafe:    c.KidSafe,
			StreamPath: "/api/v1/player/iptv/stream/" + strconv.FormatInt(c.ID, 10) + "?mv=" + grp.ID,
			OnNow:      c.OnNow,
			UpNext:     c.UpNext,
		})
	}

	return &MultiviewLayout{
		GroupID:    grp.ID,
		Layout:     multiviewLayoutCode(len(cleanIDs)),
		ChannelIDs: cleanIDs,
		Tiles:      tiles,
		MaxTiles:   MaxMultiviewTiles,
	}, nil
}
