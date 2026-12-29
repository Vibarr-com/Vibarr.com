package media

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func flowByID(t *testing.T, id string) ConvertFlow {
	t.Helper()
	for _, f := range BuiltinConvertFlows() {
		if f.ID == id {
			clean, err := ValidateFlow(f, FindPreset)
			if err != nil {
				t.Fatalf("built-in flow %s: %v", id, err)
			}
			return clean
		}
	}
	t.Fatalf("built-in flow %s missing", id)
	return ConvertFlow{}
}

func sampleFile(codec string, height int, hdr string, audioLangs ...string) *InspectResult {
	insp := &InspectResult{Video: []VideoStream{{Codec: codec, Height: height, HDR: hdr}}}
	for i, l := range audioLangs {
		insp.Audio = append(insp.Audio, AudioStream{Index: i + 1, Language: l})
	}
	return insp
}

const gib = int64(1 << 30)

func actionNames(ev FlowEvaluation) string {
	names := []string{}
	for _, a := range ev.Actions {
		names = append(names, a.Action)
	}
	return strings.Join(names, ",")
}

func stepPath(ev FlowEvaluation) string {
	ids := []string{}
	for _, s := range ev.Steps {
		ids = append(ids, s.NodeID)
	}
	return strings.Join(ids, ">")
}

func TestFlowBuiltinsAreValidAndComplete(t *testing.T) {
	want := []string{"direct-play-compat", "space-saver-hevc", "lossless-tidy", "tv-intro-compact"}
	got := BuiltinConvertFlows()
	if len(got) != len(want) {
		t.Fatalf("built-in flows = %d, want %d", len(got), len(want))
	}
	for i, f := range got {
		if f.ID != want[i] || !f.Builtin {
			t.Errorf("flow %d = %q builtin=%v, want %q", i, f.ID, f.Builtin, want[i])
		}
		if _, err := ValidateFlow(f, FindPreset); err != nil {
			t.Errorf("built-in flow %s fails validation: %v", f.ID, err)
		}
		if len(f.Nodes) > MaxFlowNodes {
			t.Errorf("built-in flow %s has %d stages", f.ID, len(f.Nodes))
		}
	}
}

func TestFlowANDGateSpaceSaver(t *testing.T) {
	flow := flowByID(t, "space-saver-hevc")
	big := EvaluateFlow(flow, FlowFileInfo{RelPath: "Movies/A/A.mkv", SizeBytes: 8 * gib}, sampleFile("h264", 2160, "", "eng", "fre"))
	if actionNames(big) != "transcode_preset,tidy_audio_subs,replace_or_sidecar" || big.Skipped || big.Output != "sidecar" {
		t.Fatalf("large H.264 file: actions=%q skipped=%v output=%q", actionNames(big), big.Skipped, big.Output)
	}
	gate := big.Steps[0]
	if gate.Combinator != "AND" || gate.Matched == nil || !*gate.Matched || gate.Branch != "then" || len(gate.Predicates) != 3 {
		t.Fatalf("gate trace = %+v", gate)
	}
	for _, p := range gate.Predicates {
		if !p.Known || !p.Matched {
			t.Errorf("predicate %s %s should be known and matched: %+v", p.Field, p.Op, p)
		}
	}
	if !strings.Contains(big.Actions[1].Detail, "1 of 2 audio") {
		t.Errorf("tidy dry run should keep 1 of 2 audio tracks, got %q", big.Actions[1].Detail)
	}

	hevc := EvaluateFlow(flow, FlowFileInfo{SizeBytes: 8 * gib}, sampleFile("hevc", 1080, ""))
	if !hevc.Skipped || hevc.Steps[0].Branch != "else" || len(hevc.Actions) != 0 {
		t.Fatalf("HEVC file must take the else branch and skip: %+v", hevc)
	}
	if p := hevc.Steps[0].Predicates[1]; p.Matched || p.Actual != "hevc" {
		t.Errorf("codec != hevc predicate on an HEVC file: %+v", p)
	}
	small := EvaluateFlow(flow, FlowFileInfo{SizeBytes: 2 * gib}, sampleFile("h264", 1080, ""))
	if !small.Skipped {
		t.Fatalf("2 GB file must be skipped by the size gate")
	}
}

func TestFlowORGateLosslessTidy(t *testing.T) {
	flow := flowByID(t, "lossless-tidy")
	cases := []struct {
		name   string
		rel    string
		langs  []string
		branch string
	}{
		{"mp4 with one track", "Movies/A/A.mp4", []string{"eng"}, "then"},
		{"mkv with three tracks", "Movies/B/B.mkv", []string{"eng", "spa", "jpn"}, "then"},
		{"mkv with two tracks", "Movies/C/C.mkv", []string{"eng", "spa"}, "else"},
	}
	for _, c := range cases {
		ev := EvaluateFlow(flow, FlowFileInfo{RelPath: c.rel, SizeBytes: gib}, sampleFile("h264", 1080, "", c.langs...))
		if ev.Steps[0].Combinator != "OR" || ev.Steps[0].Branch != c.branch {
			t.Errorf("%s: branch = %q, want %q", c.name, ev.Steps[0].Branch, c.branch)
		}
		if c.branch == "then" && actionNames(ev) != "tidy_audio_subs,replace_or_sidecar" {
			t.Errorf("%s: actions = %q", c.name, actionNames(ev))
		}
	}
}

func TestFlowDirectPlayBranchesAndHDRSafety(t *testing.T) {
	flow := flowByID(t, "direct-play-compat")
	cases := []struct {
		name, codec, hdr string
		height           int
		path, actions    string
		skipped          bool
	}{
		{"SDR HEVC remuxes", "hevc", "", 1080, "gate>hdr-guard>is-hevc>remux>output", "remux_mp4_hvc1,replace_or_sidecar", false},
		{"VC-1 becomes H.264", "vc1", "", 720, "gate>hdr-guard>is-hevc>to-h264>output", "transcode_preset,replace_or_sidecar", false},
		{"HDR HEVC is protected", "hevc", "HDR10", 1080, "gate>hdr-guard>skip-hdr", "", true},
		{"H.264 already plays", "h264", "", 1080, "gate>skip-compatible", "", true},
		{"4K is left alone", "hevc", "", 2160, "gate>skip-compatible", "", true},
	}
	for _, c := range cases {
		ev := EvaluateFlow(flow, FlowFileInfo{RelPath: "Movies/X/X.mkv", SizeBytes: 3 * gib}, sampleFile(c.codec, c.height, c.hdr, "eng"))
		if stepPath(ev) != c.path || actionNames(ev) != c.actions || ev.Skipped != c.skipped {
			t.Errorf("%s: path=%q actions=%q skipped=%v", c.name, stepPath(ev), actionNames(ev), ev.Skipped)
		}
	}
}

func TestFlowTVIntroCompact(t *testing.T) {
	flow := flowByID(t, "tv-intro-compact")
	ep := EvaluateFlow(flow, FlowFileInfo{SizeBytes: 4 * gib, MediaKind: "episode"}, sampleFile("h264", 1080, ""))
	if actionNames(ep) != "detect_skip_markers,transcode_preset,replace_or_sidecar" {
		t.Fatalf("large episode actions = %q", actionNames(ep))
	}
	smallEp := EvaluateFlow(flow, FlowFileInfo{SizeBytes: 2 * gib, MediaKind: "episode"}, sampleFile("h264", 1080, ""))
	if actionNames(smallEp) != "detect_skip_markers" || smallEp.Skipped || smallEp.Output != "" {
		t.Fatalf("small episode should only get markers: actions=%q output=%q", actionNames(smallEp), smallEp.Output)
	}
	movie := EvaluateFlow(flow, FlowFileInfo{SizeBytes: 4 * gib, MediaKind: "movie"}, sampleFile("h264", 1080, ""))
	if !movie.Skipped || len(movie.Actions) != 0 {
		t.Fatalf("movie must be skipped: %+v", movie)
	}
	unknown := EvaluateFlow(flow, FlowFileInfo{SizeBytes: 4 * gib}, sampleFile("h264", 1080, ""))
	if !unknown.Skipped || unknown.Steps[0].Predicates[0].Known {
		t.Fatalf("unknown media kind must not match episode: %+v", unknown.Steps[0])
	}
}

func TestFlowUnreadableFileNeverConverts(t *testing.T) {
	flow := flowByID(t, "space-saver-hevc")
	ev := EvaluateFlow(flow, FlowFileInfo{RelPath: "Movies/A/A.mkv", SizeBytes: 9 * gib}, nil)
	if !ev.Skipped || len(ev.Actions) != 0 {
		t.Fatalf("a file whose streams are unknown must not be converted: %+v", ev)
	}
	if p := ev.Steps[0].Predicates[1]; p.Known || p.Matched || p.Actual != "unknown" {
		t.Errorf("unknown codec predicate = %+v", p)
	}
}

func TestFlowTranscodeHeldBackForHDRWithEightBitProfile(t *testing.T) {
	f, err := ValidateFlow(ConvertFlow{ID: "to-h264", Name: "To H.264", Nodes: []FlowNode{
		{ID: "a", Type: "action", Action: FlowActionTranscodePreset, Params: FlowActionParams{Preset: "1080p-h264-compat"}},
	}}, FindPreset)
	if err != nil {
		t.Fatal(err)
	}
	ev := EvaluateFlow(f, FlowFileInfo{SizeBytes: gib}, sampleFile("hevc", 2160, "HDR10"))
	if len(ev.Actions) != 0 || ev.Steps[0].WouldRun || !strings.Contains(ev.Steps[0].Detail, "HDR10") {
		t.Fatalf("8-bit profile on HDR must be held back: %+v", ev.Steps[0])
	}
}

func TestFlowRejectsCycles(t *testing.T) {
	loop := ConvertFlow{ID: "loop", Name: "Loop", Nodes: []FlowNode{
		{ID: "a", Type: "condition", Predicates: []FlowPredicate{{Field: "height", Op: "gte", Number: 720}}, Then: "b", Else: "c"},
		{ID: "b", Type: "action", Action: FlowActionDetectSkipMarkers, Next: "a"},
		{ID: "c", Type: "action", Action: FlowActionSkipFile},
	}}
	if _, err := ValidateFlow(loop, FindPreset); !errors.Is(err, ErrFlowCycle) {
		t.Fatalf("loop back to start: err = %v, want ErrFlowCycle", err)
	}
	self := ConvertFlow{ID: "self", Name: "Self", Nodes: []FlowNode{
		{ID: "a", Type: "action", Action: FlowActionDetectSkipMarkers, Next: "a"},
	}}
	if _, err := ValidateFlow(self, FindPreset); !errors.Is(err, ErrFlowCycle) {
		t.Fatalf("self loop: err = %v, want ErrFlowCycle", err)
	}
}

func TestFlowRejectsInvalidGraphs(t *testing.T) {
	gate := func(then, els string) FlowNode {
		return FlowNode{ID: "g", Type: "condition", Predicates: []FlowPredicate{{Field: "size_gb", Op: "gte", Number: 1}}, Then: then, Else: els}
	}
	skip := FlowNode{ID: "s", Type: "action", Action: FlowActionSkipFile}
	tooMany := []FlowNode{}
	for i := 0; i < MaxFlowNodes+1; i++ {
		tooMany = append(tooMany, FlowNode{ID: string(rune('a' + i)), Type: "action", Action: FlowActionDetectSkipMarkers})
	}
	cases := []struct {
		name  string
		nodes []FlowNode
		want  error
	}{
		{"shell action", []FlowNode{{ID: "x", Type: "action", Action: "run_command"}}, ErrFlowAction},
		{"unknown profile", []FlowNode{{ID: "x", Type: "action", Action: FlowActionTranscodePreset, Params: FlowActionParams{Preset: "nope-profile"}}}, ErrFlowAction},
		{"unknown field", []FlowNode{{ID: "g", Type: "condition", Predicates: []FlowPredicate{{Field: "filename", Op: "eq", Value: "x"}}}}, ErrFlowPredicate},
		{"wrong op", []FlowNode{{ID: "g", Type: "condition", Predicates: []FlowPredicate{{Field: "height", Op: "eq", Number: 1080}}}}, ErrFlowPredicate},
		{"bad combinator", []FlowNode{{ID: "g", Type: "condition", Combinator: "XOR", Predicates: []FlowPredicate{{Field: "height", Op: "gte", Number: 1}}}}, ErrFlowPredicate},
		{"bad hdr value", []FlowNode{{ID: "g", Type: "condition", Predicates: []FlowPredicate{{Field: "hdr", Op: "is", Value: "sometimes"}}}}, ErrFlowPredicate},
		{"dangling branch", []FlowNode{gate("missing", "")}, ErrFlowInvalid},
		{"unreachable stage", []FlowNode{gate("", ""), skip}, ErrFlowInvalid},
		{"skip with next", []FlowNode{{ID: "s", Type: "action", Action: FlowActionSkipFile, Next: "t"}, {ID: "t", Type: "action", Action: FlowActionDetectSkipMarkers}}, ErrFlowInvalid},
		{"action with branches", []FlowNode{{ID: "a", Type: "action", Action: FlowActionDetectSkipMarkers, Then: "a"}}, ErrFlowInvalid},
		{"unused params", []FlowNode{{ID: "a", Type: "action", Action: FlowActionRemuxMP4HVC1, Params: FlowActionParams{Preset: "1080p-hevc-direct"}}}, ErrFlowAction},
		{"too many stages", tooMany, ErrFlowLimit},
	}
	for _, c := range cases {
		_, err := ValidateFlow(ConvertFlow{ID: "bad-flow", Name: "Bad", Nodes: c.nodes}, FindPreset)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestFlowSettingsPersistAndValidate(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	ctx := context.Background()

	if got := LoadFlowSettings(ctx, dbm); len(got.Flows) != 0 || got.ActiveFlowID != "" {
		t.Fatalf("fresh settings = %+v", got)
	}
	custom, err := SaveCustomPreset(ctx, dbm, OptimizerPreset{Name: "Archive MKV", Container: "mkv", VideoCodec: "hevc"})
	if err != nil {
		t.Fatal(err)
	}
	mine := ConvertFlow{ID: "my-archive", Name: "My archive", Nodes: []FlowNode{
		{ID: "big", Type: "condition", Combinator: "or", Predicates: []FlowPredicate{{Field: "size_gb", Op: "gte", Number: 10}, {Field: "video_codec", Op: "eq", Value: "x264"}}, Then: "enc"},
		{ID: "enc", Type: "action", Action: FlowActionTranscodePreset, Params: FlowActionParams{Preset: custom.ID}},
	}}
	saved, err := SaveFlowSettings(ctx, dbm, FlowSettings{Flows: []ConvertFlow{mine}, ActiveFlowID: "my-archive"})
	if err != nil {
		t.Fatalf("SaveFlowSettings: %v", err)
	}
	if saved.Flows[0].Nodes[0].Combinator != "OR" || saved.Flows[0].Nodes[0].Predicates[1].Value != "h264" || saved.Flows[0].Start != "big" {
		t.Errorf("flow not normalized: %+v", saved.Flows[0])
	}
	loaded := LoadFlowSettings(ctx, dbm)
	if len(loaded.Flows) != 1 || loaded.ActiveFlowID != "my-archive" || loaded.Flows[0].Builtin {
		t.Fatalf("loaded = %+v", loaded)
	}
	if f, ok := FindConvertFlow(ctx, dbm, "space-saver-hevc"); !ok || !f.Builtin {
		t.Errorf("built-in flow lookup failed")
	}

	if _, err := SaveFlowSettings(ctx, dbm, FlowSettings{Flows: []ConvertFlow{{ID: "space-saver-hevc", Name: "Mine", Nodes: mine.Nodes}}}); err == nil {
		t.Error("a saved flow must not reuse a built-in id")
	}
	if _, err := SaveFlowSettings(ctx, dbm, FlowSettings{ActiveFlowID: "ghost"}); !errors.Is(err, ErrFlowNotFound) {
		t.Errorf("unknown active flow: err = %v", err)
	}
	many := make([]ConvertFlow, MaxConvertFlows+1)
	if _, err := SaveFlowSettings(ctx, dbm, FlowSettings{Flows: many}); !errors.Is(err, ErrFlowLimit) {
		t.Errorf("too many flows: err = %v", err)
	}
	if got := LoadFlowSettings(ctx, dbm); len(got.Flows) != 1 {
		t.Fatalf("rejected saves must leave the stored flows alone, got %d", len(got.Flows))
	}

	if err := DeleteCustomPreset(ctx, dbm, custom.ID); err != nil {
		t.Fatal(err)
	}
	after := LoadFlowSettings(ctx, dbm)
	if len(after.Flows) != 1 {
		t.Fatalf("deleting a profile must not drop the flow that uses it")
	}
	ev := EvaluateFlowWith(after.Flows[0], FlowFileInfo{SizeBytes: 12 * gib}, sampleFile("h264", 1080, ""), DBPresetLookup(ctx, dbm))
	if len(ev.Actions) != 0 || !strings.Contains(ev.Steps[1].Detail, "no longer exists") {
		t.Errorf("missing profile should hold the step back: %+v", ev.Steps)
	}
}
