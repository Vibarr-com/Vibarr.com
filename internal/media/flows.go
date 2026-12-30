package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	convertFlowsNamespace = "convert_flows"
	convertFlowsKey       = "flows"

	MaxConvertFlows       = 16
	MaxFlowNodes          = 12
	maxFlowPredicates     = 8
	maxFlowLanguages      = 8
	maxFlowTextLen        = 64
	maxFlowDescriptionLen = 220
	maxFlowReasonLen      = 120
)

// Flow node kinds.
const (
	FlowNodeCondition = "condition"
	FlowNodeAction    = "action"
)

// Allowlisted flow actions. Flows can only chain these built-in steps; nothing runs a user command.
const (
	FlowActionTranscodePreset   = "transcode_preset"
	FlowActionRemuxMP4HVC1      = "remux_mp4_hvc1"
	FlowActionTidyAudioSubs     = "tidy_audio_subs"
	FlowActionDetectSkipMarkers = "detect_skip_markers"
	FlowActionReplaceOrSidecar  = "replace_or_sidecar"
	FlowActionSkipFile          = "skip_file"
)

var (
	ErrFlowInvalid   = errors.New("invalid convert flow")
	ErrFlowCycle     = errors.New("convert flow loops back on itself")
	ErrFlowAction    = errors.New("unsupported flow action")
	ErrFlowPredicate = errors.New("unsupported flow condition")
	ErrFlowLimit     = errors.New("convert flow limit reached")
	ErrFlowNotFound  = errors.New("convert flow not found")
)

var (
	reFlowID       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,47}$`)
	reFlowNodeID   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	reFlowCodec    = regexp.MustCompile(`^[a-z0-9_]{2,16}$`)
	reFlowLanguage = regexp.MustCompile(`^[a-z]{2,3}$`)
)

// FlowPredicate is one test inside a condition gate. String fields use Value, numeric fields use Number.
type FlowPredicate struct {
	Field  string  `json:"field"`
	Op     string  `json:"op"`
	Value  string  `json:"value,omitempty"`
	Number float64 `json:"number,omitempty"`
}

// FlowActionParams holds the settings an action block accepts; each action reads only its own fields.
type FlowActionParams struct {
	Preset    string   `json:"preset,omitempty"`
	Languages []string `json:"languages,omitempty"`
	Mode      string   `json:"mode,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

// FlowNode is a condition gate (IF with AND/OR, then/else branches) or an action block (next).
type FlowNode struct {
	ID         string           `json:"id"`
	Type       string           `json:"type"`
	Label      string           `json:"label,omitempty"`
	Combinator string           `json:"combinator,omitempty"`
	Predicates []FlowPredicate  `json:"predicates,omitempty"`
	Then       string           `json:"then,omitempty"`
	Else       string           `json:"else,omitempty"`
	Action     string           `json:"action,omitempty"`
	Params     FlowActionParams `json:"params,omitempty"`
	Next       string           `json:"next,omitempty"`
}

// ConvertFlow is an ordered set of stages starting at Start (the first node when empty).
type ConvertFlow struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Builtin     bool       `json:"builtin"`
	Start       string     `json:"start,omitempty"`
	Nodes       []FlowNode `json:"nodes"`
}

// FlowSettings is what the owner saves: their own flows and the flow used for the library.
type FlowSettings struct {
	Flows        []ConvertFlow `json:"flows"`
	ActiveFlowID string        `json:"active_flow_id"`
}

// PresetLookup resolves a conversion profile id (built-in or custom).
type PresetLookup func(id string) (OptimizerPreset, bool)

type flowFieldSpec struct {
	numeric bool
	ops     map[string]bool
	min     float64
	max     float64
	values  map[string]bool
}

var flowFields = map[string]flowFieldSpec{
	"video_codec":   {ops: map[string]bool{"eq": true, "neq": true}},
	"height":        {numeric: true, ops: map[string]bool{"gte": true, "lte": true}, min: 0, max: 8640},
	"size_gb":       {numeric: true, ops: map[string]bool{"gte": true, "lte": true}, min: 0, max: 1000},
	"hdr":           {ops: map[string]bool{"is": true, "is_not": true}, values: map[string]bool{"any": true, "hdr10": true, "hlg": true, "dv": true}},
	"audio_streams": {numeric: true, ops: map[string]bool{"gte": true}, min: 0, max: 64},
	"container":     {ops: map[string]bool{"eq": true, "neq": true}, values: map[string]bool{"mkv": true, "mp4": true, "mov": true, "avi": true, "webm": true, "ts": true, "m2ts": true, "wmv": true, "mpg": true}},
	"media_kind":    {ops: map[string]bool{"eq": true, "neq": true}, values: map[string]bool{"movie": true, "episode": true, "any": true}},
}

var flowActions = map[string]bool{
	FlowActionTranscodePreset:   true,
	FlowActionRemuxMP4HVC1:      true,
	FlowActionTidyAudioSubs:     true,
	FlowActionDetectSkipMarkers: true,
	FlowActionReplaceOrSidecar:  true,
	FlowActionSkipFile:          true,
}

// FlowCatalog lists the condition fields, operators and actions a flow editor may offer.
func FlowCatalog() map[string]any {
	fields := map[string]any{}
	for name, spec := range flowFields {
		ops := make([]string, 0, len(spec.ops))
		for op := range spec.ops {
			ops = append(ops, op)
		}
		sort.Strings(ops)
		entry := map[string]any{"ops": ops, "numeric": spec.numeric}
		if spec.numeric {
			entry["min"], entry["max"] = spec.min, spec.max
		}
		if len(spec.values) > 0 {
			vals := make([]string, 0, len(spec.values))
			for v := range spec.values {
				vals = append(vals, v)
			}
			sort.Strings(vals)
			entry["values"] = vals
		}
		fields[name] = entry
	}
	actions := make([]string, 0, len(flowActions))
	for a := range flowActions {
		actions = append(actions, a)
	}
	sort.Strings(actions)
	return map[string]any{
		"fields":      fields,
		"actions":     actions,
		"combinators": []string{"AND", "OR"},
		"max_flows":   MaxConvertFlows,
		"max_nodes":   MaxFlowNodes,
	}
}

func cleanFlowText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > max {
		s = string(r[:max])
	}
	return s
}

func normalizeFlowCodec(c string) string {
	c = strings.ToLower(strings.TrimSpace(c))
	switch c {
	case "h265", "x265", "hvc1", "hev1":
		return "hevc"
	case "avc", "avc1", "x264":
		return "h264"
	case "av01":
		return "av1"
	}
	return c
}

// ValidateFlow normalizes a flow and checks it: allowlisted predicates and actions, known branch
// targets, every stage reachable from the start and no loops. With a nil lookup, transcode presets
// are only checked for shape (used when loading saved flows so a deleted profile never drops a flow).
func ValidateFlow(f ConvertFlow, lookup PresetLookup) (ConvertFlow, error) {
	f.ID = strings.ToLower(strings.TrimSpace(f.ID))
	f.Name = cleanFlowText(f.Name, maxFlowTextLen)
	f.Description = cleanFlowText(f.Description, maxFlowDescriptionLen)
	f.Start = strings.TrimSpace(f.Start)
	if !reFlowID.MatchString(f.ID) {
		return f, fmt.Errorf("%w: flow id must be 2-48 lowercase letters, numbers and hyphens", ErrFlowInvalid)
	}
	if len([]rune(f.Name)) < 2 {
		return f, fmt.Errorf("%w: flow %q needs a name of at least 2 characters", ErrFlowInvalid, f.ID)
	}
	if len(f.Nodes) == 0 {
		return f, fmt.Errorf("%w: flow %q has no stages", ErrFlowInvalid, f.ID)
	}
	if len(f.Nodes) > MaxFlowNodes {
		return f, fmt.Errorf("%w: flow %q has %d stages (at most %d)", ErrFlowLimit, f.ID, len(f.Nodes), MaxFlowNodes)
	}
	nodes := make([]FlowNode, len(f.Nodes))
	index := map[string]int{}
	for i, n := range f.Nodes {
		n.ID = strings.TrimSpace(n.ID)
		if !reFlowNodeID.MatchString(n.ID) {
			return f, fmt.Errorf("%w: stage id %q must be 1-32 lowercase letters, numbers, '-' or '_'", ErrFlowInvalid, n.ID)
		}
		if _, dup := index[n.ID]; dup {
			return f, fmt.Errorf("%w: stage id %q is used twice", ErrFlowInvalid, n.ID)
		}
		index[n.ID] = i
		n.Label = cleanFlowText(n.Label, maxFlowTextLen)
		n.Then, n.Else, n.Next = strings.TrimSpace(n.Then), strings.TrimSpace(n.Else), strings.TrimSpace(n.Next)
		n.Type = strings.ToLower(strings.TrimSpace(n.Type))
		var err error
		switch n.Type {
		case FlowNodeCondition:
			n, err = validateConditionNode(n)
		case FlowNodeAction:
			n, err = validateActionNode(n, lookup)
		default:
			err = fmt.Errorf("%w: stage %q has unknown type %q (use condition or action)", ErrFlowInvalid, n.ID, n.Type)
		}
		if err != nil {
			return f, err
		}
		nodes[i] = n
	}
	f.Nodes = nodes
	if f.Start == "" {
		f.Start = nodes[0].ID
	}
	if _, ok := index[f.Start]; !ok {
		return f, fmt.Errorf("%w: start stage %q does not exist", ErrFlowInvalid, f.Start)
	}
	for _, n := range nodes {
		for _, target := range flowEdges(n) {
			if _, ok := index[target]; !ok {
				return f, fmt.Errorf("%w: stage %q points to missing stage %q", ErrFlowInvalid, n.ID, target)
			}
		}
	}
	if err := checkFlowAcyclic(nodes, index); err != nil {
		return f, err
	}
	reached := map[string]bool{}
	var walk func(id string)
	walk = func(id string) {
		if reached[id] {
			return
		}
		reached[id] = true
		for _, t := range flowEdges(nodes[index[id]]) {
			walk(t)
		}
	}
	walk(f.Start)
	for _, n := range nodes {
		if !reached[n.ID] {
			return f, fmt.Errorf("%w: stage %q can never be reached from the start", ErrFlowInvalid, n.ID)
		}
	}
	return f, nil
}

func flowEdges(n FlowNode) []string {
	out := make([]string, 0, 2)
	for _, t := range []string{n.Then, n.Else, n.Next} {
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

func checkFlowAcyclic(nodes []FlowNode, index map[string]int) error {
	const (
		unvisited = iota
		visiting
		done
	)
	state := make([]int, len(nodes))
	var visit func(i int) error
	visit = func(i int) error {
		state[i] = visiting
		for _, t := range flowEdges(nodes[i]) {
			j := index[t]
			switch state[j] {
			case visiting:
				return fmt.Errorf("%w: stage %q leads back to stage %q", ErrFlowCycle, nodes[i].ID, t)
			case unvisited:
				if err := visit(j); err != nil {
					return err
				}
			}
		}
		state[i] = done
		return nil
	}
	for i := range nodes {
		if state[i] == unvisited {
			if err := visit(i); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateConditionNode(n FlowNode) (FlowNode, error) {
	if n.Action != "" || n.Next != "" || !isZeroParams(n.Params) {
		return n, fmt.Errorf("%w: condition stage %q cannot carry an action or next stage", ErrFlowInvalid, n.ID)
	}
	n.Combinator = strings.ToUpper(strings.TrimSpace(n.Combinator))
	if n.Combinator == "" {
		n.Combinator = "AND"
	}
	if n.Combinator != "AND" && n.Combinator != "OR" {
		return n, fmt.Errorf("%w: stage %q combinator must be AND or OR", ErrFlowPredicate, n.ID)
	}
	if len(n.Predicates) == 0 || len(n.Predicates) > maxFlowPredicates {
		return n, fmt.Errorf("%w: stage %q needs 1-%d conditions", ErrFlowPredicate, n.ID, maxFlowPredicates)
	}
	preds := make([]FlowPredicate, len(n.Predicates))
	for i, p := range n.Predicates {
		clean, err := validatePredicate(p)
		if err != nil {
			return n, fmt.Errorf("stage %q: %w", n.ID, err)
		}
		preds[i] = clean
	}
	n.Predicates = preds
	return n, nil
}

func validatePredicate(p FlowPredicate) (FlowPredicate, error) {
	p.Field = strings.ToLower(strings.TrimSpace(p.Field))
	p.Op = strings.ToLower(strings.TrimSpace(p.Op))
	spec, ok := flowFields[p.Field]
	if !ok {
		return p, fmt.Errorf("%w: unknown field %q", ErrFlowPredicate, p.Field)
	}
	if !spec.ops[p.Op] {
		return p, fmt.Errorf("%w: field %q does not support %q", ErrFlowPredicate, p.Field, p.Op)
	}
	if spec.numeric {
		if strings.TrimSpace(p.Value) != "" {
			return p, fmt.Errorf("%w: field %q takes a number", ErrFlowPredicate, p.Field)
		}
		if math.IsNaN(p.Number) || p.Number < spec.min || p.Number > spec.max {
			return p, fmt.Errorf("%w: %s must be between %g and %g", ErrFlowPredicate, p.Field, spec.min, spec.max)
		}
		if p.Field != "size_gb" && p.Number != math.Trunc(p.Number) {
			return p, fmt.Errorf("%w: %s must be a whole number", ErrFlowPredicate, p.Field)
		}
		return p, nil
	}
	if p.Number != 0 {
		return p, fmt.Errorf("%w: field %q takes a text value", ErrFlowPredicate, p.Field)
	}
	p.Value = strings.ToLower(strings.TrimSpace(p.Value))
	if p.Field == "video_codec" {
		p.Value = normalizeFlowCodec(p.Value)
		if !reFlowCodec.MatchString(p.Value) {
			return p, fmt.Errorf("%w: invalid video codec %q", ErrFlowPredicate, p.Value)
		}
		return p, nil
	}
	if !spec.values[p.Value] {
		return p, fmt.Errorf("%w: %q is not a valid %s", ErrFlowPredicate, p.Value, p.Field)
	}
	return p, nil
}

func isZeroParams(p FlowActionParams) bool {
	return p.Preset == "" && len(p.Languages) == 0 && p.Mode == "" && p.Reason == ""
}

func validateActionNode(n FlowNode, lookup PresetLookup) (FlowNode, error) {
	n.Action = strings.ToLower(strings.TrimSpace(n.Action))
	if !flowActions[n.Action] {
		return n, fmt.Errorf("%w: %q", ErrFlowAction, n.Action)
	}
	if n.Combinator != "" || len(n.Predicates) > 0 || n.Then != "" || n.Else != "" {
		return n, fmt.Errorf("%w: action stage %q cannot carry conditions or then/else branches", ErrFlowInvalid, n.ID)
	}
	p := n.Params
	clean := FlowActionParams{}
	extra := false
	switch n.Action {
	case FlowActionTranscodePreset:
		id := strings.ToLower(strings.TrimSpace(p.Preset))
		if lookup != nil {
			preset, ok := lookup(id)
			if !ok {
				return n, fmt.Errorf("%w: stage %q uses unknown conversion profile %q", ErrFlowAction, n.ID, p.Preset)
			}
			id = preset.ID
		} else if !rePresetSlug.MatchString(id) {
			return n, fmt.Errorf("%w: stage %q needs a conversion profile", ErrFlowAction, n.ID)
		}
		clean.Preset = id
		extra = len(p.Languages) > 0 || p.Mode != "" || p.Reason != ""
	case FlowActionTidyAudioSubs:
		langs := []string{}
		seen := map[string]bool{}
		for _, l := range p.Languages {
			l = strings.ToLower(strings.TrimSpace(l))
			if !reFlowLanguage.MatchString(l) {
				return n, fmt.Errorf("%w: stage %q has invalid language %q (use 2 or 3 letter codes)", ErrFlowAction, n.ID, l)
			}
			if !seen[l] {
				seen[l] = true
				langs = append(langs, l)
			}
		}
		if len(langs) > maxFlowLanguages {
			return n, fmt.Errorf("%w: stage %q keeps at most %d languages", ErrFlowAction, n.ID, maxFlowLanguages)
		}
		if len(langs) == 0 {
			langs = []string{"eng"}
		}
		clean.Languages = langs
		extra = p.Preset != "" || p.Mode != "" || p.Reason != ""
	case FlowActionReplaceOrSidecar:
		mode := strings.ToLower(strings.TrimSpace(p.Mode))
		if mode == "" {
			mode = "sidecar"
		}
		if mode != "sidecar" && mode != "replace" {
			return n, fmt.Errorf("%w: stage %q mode must be sidecar or replace", ErrFlowAction, n.ID)
		}
		clean.Mode = mode
		extra = p.Preset != "" || len(p.Languages) > 0 || p.Reason != ""
	case FlowActionSkipFile:
		if n.Next != "" {
			return n, fmt.Errorf("%w: skip stage %q must end the flow", ErrFlowInvalid, n.ID)
		}
		clean.Reason = cleanFlowText(p.Reason, maxFlowReasonLen)
		extra = p.Preset != "" || len(p.Languages) > 0 || p.Mode != ""
	default:
		extra = !isZeroParams(p)
	}
	if extra {
		return n, fmt.Errorf("%w: stage %q has settings that %s does not use", ErrFlowAction, n.ID, n.Action)
	}
	n.Params = clean
	return n, nil
}

func cond(id, label, comb string, then, els string, preds ...FlowPredicate) FlowNode {
	return FlowNode{ID: id, Type: FlowNodeCondition, Label: label, Combinator: comb, Predicates: preds, Then: then, Else: els}
}

func act(id, label, action string, params FlowActionParams, next string) FlowNode {
	return FlowNode{ID: id, Type: FlowNodeAction, Label: label, Action: action, Params: params, Next: next}
}

func ps(field, op, value string) FlowPredicate {
	return FlowPredicate{Field: field, Op: op, Value: value}
}
func pn(field, op string, n float64) FlowPredicate {
	return FlowPredicate{Field: field, Op: op, Number: n}
}

// BuiltinConvertFlows returns the ready-made flows. They cannot be edited, only copied.
func BuiltinConvertFlows() []ConvertFlow {
	sidecar := FlowActionParams{Mode: "sidecar"}
	return []ConvertFlow{
		{
			ID:          "direct-play-compat",
			Name:        "Universal Direct-Play",
			Description: "Makes files up to 1080p play directly on most devices: HEVC is remuxed losslessly, other codecs become 1080p H.264. HDR sources are left untouched.",
			Builtin:     true,
			Nodes: []FlowNode{
				cond("gate", "Not H.264 and 1080p or smaller", "AND", "hdr-guard", "skip-compatible",
					ps("video_codec", "neq", "h264"), pn("height", "lte", 1080)),
				cond("hdr-guard", "HDR source", "AND", "skip-hdr", "is-hevc", ps("hdr", "is", "any")),
				cond("is-hevc", "Already HEVC", "OR", "remux", "to-h264", ps("video_codec", "eq", "hevc")),
				act("remux", "Lossless MP4 remux", FlowActionRemuxMP4HVC1, FlowActionParams{}, "output"),
				act("to-h264", "1080p H.264 direct-play", FlowActionTranscodePreset, FlowActionParams{Preset: "1080p-h264-compat"}, "output"),
				act("output", "Keep original, add new copy", FlowActionReplaceOrSidecar, sidecar, ""),
				act("skip-compatible", "Already plays everywhere", FlowActionSkipFile, FlowActionParams{Reason: "Already H.264 or larger than 1080p"}, ""),
				act("skip-hdr", "Protect HDR", FlowActionSkipFile, FlowActionParams{Reason: "HDR source left as is so its HDR is not lost"}, ""),
			},
		},
		{
			ID:          "space-saver-hevc",
			Name:        "Smart Space Saver",
			Description: "Shrinks large files that are not yet HEVC or AV1 to 1080p HEVC and keeps only preferred audio and subtitle languages.",
			Builtin:     true,
			Nodes: []FlowNode{
				cond("gate", "Large and not HEVC or AV1", "AND", "to-hevc", "skip",
					pn("size_gb", "gte", 6), ps("video_codec", "neq", "hevc"), ps("video_codec", "neq", "av1")),
				act("to-hevc", "1080p HEVC direct-play", FlowActionTranscodePreset, FlowActionParams{Preset: "1080p-hevc-direct"}, "tidy"),
				act("tidy", "Keep preferred languages", FlowActionTidyAudioSubs, FlowActionParams{Languages: []string{"eng"}}, "output"),
				act("output", "Keep original, add new copy", FlowActionReplaceOrSidecar, sidecar, ""),
				act("skip", "Already compact", FlowActionSkipFile, FlowActionParams{Reason: "Under 6 GB or already HEVC/AV1"}, ""),
			},
		},
		{
			ID:          "lossless-tidy",
			Name:        "Zero-Reencode Container & Track Tidy",
			Description: "Moves files into MKV and drops unwanted audio and subtitle tracks without re-encoding anything.",
			Builtin:     true,
			Nodes: []FlowNode{
				cond("gate", "Not MKV or 3+ audio tracks", "OR", "tidy", "skip",
					ps("container", "neq", "mkv"), pn("audio_streams", "gte", 3)),
				act("tidy", "Lossless remux, keep preferred languages", FlowActionTidyAudioSubs, FlowActionParams{Languages: []string{"eng"}}, "output"),
				act("output", "Keep original, add new copy", FlowActionReplaceOrSidecar, sidecar, ""),
				act("skip", "Already tidy", FlowActionSkipFile, FlowActionParams{Reason: "Already MKV with few audio tracks"}, ""),
			},
		},
		{
			ID:          "tv-intro-compact",
			Name:        "TV Intro Detector & Compact",
			Description: "Finds skip-intro and skip-credits markers for episodes, then shrinks large non-HEVC episodes to HEVC.",
			Builtin:     true,
			Nodes: []FlowNode{
				cond("is-episode", "TV episode", "AND", "markers", "skip", ps("media_kind", "eq", "episode")),
				act("markers", "Find intro and credits", FlowActionDetectSkipMarkers, FlowActionParams{}, "size-gate"),
				cond("size-gate", "3 GB+ and not HEVC", "AND", "to-hevc", "",
					pn("size_gb", "gte", 3), ps("video_codec", "neq", "hevc")),
				act("to-hevc", "Compact HEVC", FlowActionTranscodePreset, FlowActionParams{Preset: "1080p-hevc-direct"}, "output"),
				act("output", "Keep original, add new copy", FlowActionReplaceOrSidecar, sidecar, ""),
				act("skip", "Not an episode", FlowActionSkipFile, FlowActionParams{Reason: "Only TV episodes are handled by this flow"}, ""),
			},
		},
	}
}

func isBuiltinFlowID(id string) bool {
	for _, f := range BuiltinConvertFlows() {
		if f.ID == id {
			return true
		}
	}
	return false
}

// DBPresetLookup resolves built-in and custom conversion profiles from the database.
func DBPresetLookup(ctx context.Context, dbm *db.Manager) PresetLookup {
	customs := LoadCustomPresets(ctx, dbm)
	return func(id string) (OptimizerPreset, bool) {
		if p, ok := FindPreset(id); ok {
			return p, true
		}
		want := strings.ToLower(strings.TrimSpace(id))
		for _, p := range customs {
			if p.ID == want {
				return p, true
			}
		}
		return OptimizerPreset{}, false
	}
}

// LoadFlowSettings returns the owner's saved flows. Entries that no longer pass the structural
// checks are left out of the answer but stay stored until the owner saves again.
func LoadFlowSettings(ctx context.Context, dbm *db.Manager) FlowSettings {
	out := FlowSettings{Flows: []ConvertFlow{}}
	if dbm == nil {
		return out
	}
	var raw string
	if err := dbm.Main.QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		convertFlowsNamespace, convertFlowsKey,
	).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return out
	}
	var stored FlowSettings
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return out
	}
	seen := map[string]bool{}
	for _, f := range stored.Flows {
		if len(out.Flows) >= MaxConvertFlows {
			break
		}
		clean, err := ValidateFlow(f, nil)
		if err != nil || seen[clean.ID] || isBuiltinFlowID(clean.ID) {
			continue
		}
		clean.Builtin = false
		seen[clean.ID] = true
		out.Flows = append(out.Flows, clean)
	}
	active := strings.ToLower(strings.TrimSpace(stored.ActiveFlowID))
	if active != "" && (seen[active] || isBuiltinFlowID(active)) {
		out.ActiveFlowID = active
	}
	return out
}

// SaveFlowSettings validates every flow strictly and replaces the saved set.
func SaveFlowSettings(ctx context.Context, dbm *db.Manager, in FlowSettings) (FlowSettings, error) {
	if dbm == nil {
		return FlowSettings{}, errors.New("database unavailable")
	}
	if len(in.Flows) > MaxConvertFlows {
		return FlowSettings{}, fmt.Errorf("%w: at most %d saved flows", ErrFlowLimit, MaxConvertFlows)
	}
	lookup := DBPresetLookup(ctx, dbm)
	out := FlowSettings{Flows: make([]ConvertFlow, 0, len(in.Flows))}
	seen := map[string]bool{}
	for _, f := range in.Flows {
		clean, err := ValidateFlow(f, lookup)
		if err != nil {
			return FlowSettings{}, err
		}
		if isBuiltinFlowID(clean.ID) {
			return FlowSettings{}, fmt.Errorf("%w: %q is a built-in flow name; pick another id", ErrFlowInvalid, clean.ID)
		}
		if seen[clean.ID] {
			return FlowSettings{}, fmt.Errorf("%w: flow id %q is used twice", ErrFlowInvalid, clean.ID)
		}
		seen[clean.ID] = true
		clean.Builtin = false
		out.Flows = append(out.Flows, clean)
	}
	active := strings.ToLower(strings.TrimSpace(in.ActiveFlowID))
	if active != "" && !seen[active] && !isBuiltinFlowID(active) {
		return FlowSettings{}, fmt.Errorf("%w: active flow %q", ErrFlowNotFound, active)
	}
	out.ActiveFlowID = active
	raw, err := json.Marshal(out)
	if err != nil {
		return FlowSettings{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			convertFlowsNamespace, convertFlowsKey, string(raw), now,
		)
		return e
	})
	if err != nil {
		return FlowSettings{}, err
	}
	return out, nil
}

// FindConvertFlow returns a built-in or saved flow by id.
func FindConvertFlow(ctx context.Context, dbm *db.Manager, id string) (ConvertFlow, bool) {
	want := strings.ToLower(strings.TrimSpace(id))
	for _, f := range BuiltinConvertFlows() {
		if f.ID == want {
			clean, _ := ValidateFlow(f, nil)
			clean.Builtin = true
			return clean, true
		}
	}
	for _, f := range LoadFlowSettings(ctx, dbm).Flows {
		if f.ID == want {
			return f, true
		}
	}
	return ConvertFlow{}, false
}

// FlowFileInfo carries what a flow knows about a file besides its streams.
type FlowFileInfo struct {
	RelPath   string `json:"rel_path,omitempty"`
	SizeBytes int64  `json:"size_bytes"`
	MediaKind string `json:"media_kind,omitempty"`
	Container string `json:"container,omitempty"`
}

// FlowPredicateTrace is one evaluated condition.
type FlowPredicateTrace struct {
	Field    string `json:"field"`
	Op       string `json:"op"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
	Known    bool   `json:"known"`
	Matched  bool   `json:"matched"`
}

// FlowStepTrace is one visited stage of a dry run.
type FlowStepTrace struct {
	Step       int                  `json:"step"`
	NodeID     string               `json:"node_id"`
	Type       string               `json:"type"`
	Label      string               `json:"label,omitempty"`
	Combinator string               `json:"combinator,omitempty"`
	Predicates []FlowPredicateTrace `json:"predicates,omitempty"`
	Matched    *bool                `json:"matched,omitempty"`
	Branch     string               `json:"branch,omitempty"`
	Action     string               `json:"action,omitempty"`
	Params     *FlowActionParams    `json:"params,omitempty"`
	WouldRun   bool                 `json:"would_run"`
	Detail     string               `json:"detail"`
	NextNodeID string               `json:"next_node_id,omitempty"`
}

// FlowPlannedAction is an action the flow would run for the file.
type FlowPlannedAction struct {
	NodeID string           `json:"node_id"`
	Action string           `json:"action"`
	Params FlowActionParams `json:"params"`
	Detail string           `json:"detail"`
}

// FlowEvaluation is the full dry-run answer for one file.
type FlowEvaluation struct {
	FlowID     string              `json:"flow_id"`
	FlowName   string              `json:"flow_name"`
	Steps      []FlowStepTrace     `json:"steps"`
	Actions    []FlowPlannedAction `json:"actions"`
	Skipped    bool                `json:"skipped"`
	SkipReason string              `json:"skip_reason,omitempty"`
	Output     string              `json:"output,omitempty"`
	Summary    string              `json:"summary"`
}

type flowFacts struct {
	codec        string
	codecKnown   bool
	height       int
	heightKnown  bool
	sizeGB       float64
	sizeKnown    bool
	hdr          string
	hdrKnown     bool
	dvProfile    int
	audioCount   int
	audioKnown   bool
	audioLangs   []string
	subLangs     []string
	container    string
	mediaKind    string
	hasInspected bool
}

func containerFromExt(rel string) string {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".mkv":
		return "mkv"
	case ".mp4", ".m4v":
		return "mp4"
	case ".mov":
		return "mov"
	case ".avi":
		return "avi"
	case ".webm":
		return "webm"
	case ".ts":
		return "ts"
	case ".m2ts", ".mts":
		return "m2ts"
	case ".wmv":
		return "wmv"
	case ".mpg", ".mpeg":
		return "mpg"
	}
	return ""
}

func containerFromFormat(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "matroska"):
		return "mkv"
	case strings.Contains(n, "mp4"), strings.Contains(n, "mov"):
		return "mp4"
	case strings.Contains(n, "avi"):
		return "avi"
	case strings.Contains(n, "mpegts"):
		return "ts"
	case strings.Contains(n, "asf"):
		return "wmv"
	}
	return ""
}

func buildFlowFacts(file FlowFileInfo, insp *InspectResult) flowFacts {
	f := flowFacts{mediaKind: strings.ToLower(strings.TrimSpace(file.MediaKind))}
	size := file.SizeBytes
	if size <= 0 && insp != nil {
		size = insp.SizeBytes
	}
	if size > 0 {
		f.sizeGB = float64(size) / (1 << 30)
		f.sizeKnown = true
	}
	f.container = strings.ToLower(strings.TrimSpace(file.Container))
	if f.container == "" {
		f.container = containerFromExt(file.RelPath)
	}
	if insp == nil {
		return f
	}
	if f.container == "" {
		f.container = containerFromExt(insp.RelPath)
	}
	if f.container == "" {
		f.container = containerFromFormat(insp.Container)
	}
	f.hasInspected = true
	f.audioKnown = true
	f.audioCount = len(insp.Audio)
	for _, a := range insp.Audio {
		f.audioLangs = append(f.audioLangs, strings.ToLower(a.Language))
	}
	for _, s := range insp.Subtitles {
		f.subLangs = append(f.subLangs, strings.ToLower(s.Language))
	}
	if len(insp.Video) > 0 {
		v := insp.Video[0]
		f.codec, f.codecKnown = normalizeFlowCodec(v.Codec), v.Codec != ""
		f.height, f.heightKnown = v.Height, v.Height > 0
		f.hdr, f.hdrKnown = strings.ToLower(v.HDR), true
		f.dvProfile = v.DVProfile
	}
	return f
}

func fmtGB(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }

func evalPredicate(p FlowPredicate, f flowFacts) FlowPredicateTrace {
	t := FlowPredicateTrace{Field: p.Field, Op: p.Op, Expected: p.Value, Actual: "unknown"}
	if flowFields[p.Field].numeric {
		t.Expected = strconv.FormatFloat(p.Number, 'f', -1, 64)
	}
	cmp := func(have float64) bool {
		if p.Op == "gte" {
			return have >= p.Number
		}
		return have <= p.Number
	}
	switch p.Field {
	case "video_codec":
		if f.codecKnown {
			t.Known, t.Actual = true, f.codec
			t.Matched = (f.codec == p.Value) == (p.Op == "eq")
		}
	case "height":
		if f.heightKnown {
			t.Known, t.Actual = true, strconv.Itoa(f.height)
			t.Matched = cmp(float64(f.height))
		}
	case "size_gb":
		if f.sizeKnown {
			t.Known, t.Actual = true, fmtGB(f.sizeGB)
			t.Matched = cmp(f.sizeGB)
		}
	case "audio_streams":
		if f.audioKnown {
			t.Known, t.Actual = true, strconv.Itoa(f.audioCount)
			t.Matched = cmp(float64(f.audioCount))
		}
	case "hdr":
		if f.hdrKnown {
			t.Known, t.Actual = true, f.hdr
			if f.hdr == "" {
				t.Actual = "sdr"
			}
			has := f.hdr != "" && (p.Value == "any" || f.hdr == p.Value)
			t.Matched = has == (p.Op == "is")
		}
	case "container":
		if f.container != "" {
			t.Known, t.Actual = true, f.container
			t.Matched = (f.container == p.Value) == (p.Op == "eq")
		}
	case "media_kind":
		if p.Value == "any" {
			t.Known, t.Actual = true, f.mediaKind
			if f.mediaKind == "" {
				t.Actual = "unknown"
			}
			t.Matched = p.Op == "eq"
		} else if f.mediaKind != "" {
			t.Known, t.Actual = true, f.mediaKind
			t.Matched = (f.mediaKind == p.Value) == (p.Op == "eq")
		}
	}
	return t
}

// EvaluateFlow dry-runs a flow against one file using built-in conversion profiles.
func EvaluateFlow(flow ConvertFlow, file FlowFileInfo, insp *InspectResult) FlowEvaluation {
	return EvaluateFlowWith(flow, file, insp, FindPreset)
}

// EvaluateFlowWith dry-runs a flow and returns the stage-by-stage trace. A condition whose facts are
// unknown does not match, so a file that could not be read is never converted by accident.
func EvaluateFlowWith(flow ConvertFlow, file FlowFileInfo, insp *InspectResult, lookup PresetLookup) FlowEvaluation {
	out := FlowEvaluation{FlowID: flow.ID, FlowName: flow.Name, Steps: []FlowStepTrace{}, Actions: []FlowPlannedAction{}}
	if lookup == nil {
		lookup = FindPreset
	}
	facts := buildFlowFacts(file, insp)
	index := map[string]int{}
	for i, n := range flow.Nodes {
		index[n.ID] = i
	}
	cur := flow.Start
	if cur == "" && len(flow.Nodes) > 0 {
		cur = flow.Nodes[0].ID
	}
	converts := false
	placement := ""
	for step := 1; cur != "" && step <= len(flow.Nodes); step++ {
		i, ok := index[cur]
		if !ok {
			break
		}
		n := flow.Nodes[i]
		tr := FlowStepTrace{Step: step, NodeID: n.ID, Type: n.Type, Label: n.Label}
		if n.Type == FlowNodeCondition {
			tr.Combinator = n.Combinator
			allMatch, anyMatch := true, false
			for _, p := range n.Predicates {
				pt := evalPredicate(p, facts)
				tr.Predicates = append(tr.Predicates, pt)
				allMatch = allMatch && pt.Matched
				anyMatch = anyMatch || pt.Matched
			}
			matched := allMatch
			if n.Combinator == "OR" {
				matched = anyMatch
			}
			tr.Matched = &matched
			if matched {
				tr.Branch, tr.NextNodeID = "then", n.Then
				tr.Detail = "Conditions matched"
			} else {
				tr.Branch, tr.NextNodeID = "else", n.Else
				tr.Detail = "Conditions did not match"
			}
			if tr.NextNodeID == "" {
				tr.Detail += "; flow ends here"
			}
			out.Steps = append(out.Steps, tr)
			cur = tr.NextNodeID
			continue
		}
		params := n.Params
		tr.Action, tr.Params, tr.Branch, tr.NextNodeID = n.Action, &params, "next", n.Next
		tr.WouldRun, tr.Detail = dryRunAction(n, facts, lookup, converts)
		if tr.WouldRun && n.Action != FlowActionSkipFile {
			switch n.Action {
			case FlowActionTranscodePreset, FlowActionRemuxMP4HVC1, FlowActionTidyAudioSubs:
				converts = true
			case FlowActionReplaceOrSidecar:
				placement = n.Params.Mode
			}
			out.Actions = append(out.Actions, FlowPlannedAction{NodeID: n.ID, Action: n.Action, Params: n.Params, Detail: tr.Detail})
		}
		out.Steps = append(out.Steps, tr)
		if n.Action == FlowActionSkipFile {
			out.Skipped = true
			out.SkipReason = n.Params.Reason
			if out.SkipReason == "" {
				out.SkipReason = "Skipped by flow"
			}
			break
		}
		cur = n.Next
	}
	if converts {
		out.Output = placement
		if out.Output == "" {
			out.Output = "sidecar"
		}
	}
	switch {
	case out.Skipped:
		out.Summary = "Skipped: " + out.SkipReason
	case len(out.Actions) == 0:
		out.Summary = "No action: the file stays as it is"
	default:
		names := make([]string, 0, len(out.Actions))
		for _, a := range out.Actions {
			names = append(names, a.Action)
		}
		out.Summary = "Would run " + strings.Join(names, " → ")
		if out.Output != "" {
			out.Summary += " (" + out.Output + ")"
		}
	}
	return out
}

var langAliases = map[string]string{
	"en": "eng", "es": "spa", "fr": "fra", "fre": "fra", "de": "deu", "ger": "deu", "pt": "por",
	"it": "ita", "nl": "nld", "dut": "nld", "ja": "jpn",
}

func canonLang(l string) string {
	l = strings.ToLower(strings.TrimSpace(l))
	if c, ok := langAliases[l]; ok {
		return c
	}
	return l
}

func dryRunAction(n FlowNode, f flowFacts, lookup PresetLookup, converts bool) (bool, string) {
	switch n.Action {
	case FlowActionTranscodePreset:
		preset, ok := lookup(n.Params.Preset)
		if !ok {
			return false, "Held back: conversion profile " + n.Params.Preset + " no longer exists"
		}
		if !f.hasInspected {
			return false, "Held back: the file's streams could not be read"
		}
		eightBit := preset.VideoCodec == "h264" || (preset.VideoCodec != "copy" && preset.BitDepth == 8)
		if eightBit && f.hdr != "" {
			return false, "Held back: " + strings.ToUpper(f.hdr) + " source protected from an 8-bit SDR profile"
		}
		if (preset.VideoCodec == "hevc" || preset.VideoCodec == "av1") && f.hdr == "dv" && f.dvProfile == 5 {
			return false, "Held back: Dolby Vision profile 5 has no HDR10 base layer"
		}
		return true, "Convert with " + preset.Name
	case FlowActionRemuxMP4HVC1:
		if !f.codecKnown {
			return false, "Held back: the file's video codec could not be read"
		}
		switch f.codec {
		case "hevc", "h264", "av1":
			return true, "Lossless copy into MP4 (hvc1 tag for HEVC, fast start), no re-encoding"
		}
		return false, "Held back: " + f.codec + " video cannot be copied into MP4"
	case FlowActionTidyAudioSubs:
		if !f.audioKnown {
			return false, "Held back: the file's tracks could not be read"
		}
		want := map[string]bool{"und": true}
		for _, l := range n.Params.Languages {
			want[canonLang(l)] = true
		}
		keptA := 0
		for _, l := range f.audioLangs {
			if l == "" || want[canonLang(l)] {
				keptA++
			}
		}
		keptS := 0
		for _, l := range f.subLangs {
			if l == "" || want[canonLang(l)] {
				keptS++
			}
		}
		if keptA == 0 && f.audioCount > 0 {
			keptA = f.audioCount
		}
		return true, fmt.Sprintf("Lossless remux keeping %d of %d audio and %d of %d subtitle tracks (%s)",
			keptA, f.audioCount, keptS, len(f.subLangs), strings.Join(n.Params.Languages, ", "))
	case FlowActionDetectSkipMarkers:
		return true, "Find skip-intro and skip-credits markers from chapters or black frames"
	case FlowActionReplaceOrSidecar:
		if !converts {
			return false, "Nothing new to place"
		}
		if n.Params.Mode == "replace" {
			return true, "Replace the original after the new file is verified"
		}
		return true, "Keep the original and save the new file beside it"
	case FlowActionSkipFile:
		reason := n.Params.Reason
		if reason == "" {
			reason = "Skipped by flow"
		}
		return true, reason
	}
	return false, "Unsupported action"
}
