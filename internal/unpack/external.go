package unpack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/procutil"
)

// externalTool describes how to drive one command-line unpacker.
type externalTool struct {
	names   []string // executable names, the first one FindTool resolves is used
	formats []string // archive formats it is tried for
	args    func(archive, stage, password string) []string
	// stdinArgs returns the arguments that make the tool called name ask for the password and
	// read it from standard input, which keeps it off the command line, or nil when it cannot.
	stdinArgs func(name, archive, stage string) []string
	// classify maps a failed run to an error kind and an optional volume name.
	classify func(exitCode int, output string) (Kind, string)
}

const (
	defaultToolTimeout = 30 * time.Minute
	maxToolOutputBytes = 256 << 10 // 256 KiB cap on combined external tool stdout/stderr
	toolOutputHeadCap  = 64 << 10
	toolOutputTailCap  = maxToolOutputBytes - toolOutputHeadCap
)

var (
	stageWatchInterval = 150 * time.Millisecond
	par2ToolTimeout    = defaultToolTimeout
)

// cappedOutput retains the first toolOutputHeadCap bytes and the last toolOutputTailCap bytes
// of external command output so diagnostic/error classification still works without unbounded RAM growth.
type cappedOutput struct {
	mu   sync.Mutex
	head []byte
	tail []byte
}

func (c *cappedOutput) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	origLen := len(p)
	if len(c.head) < toolOutputHeadCap {
		room := toolOutputHeadCap - len(c.head)
		if len(p) <= room {
			c.head = append(c.head, p...)
			return origLen, nil
		}
		c.head = append(c.head, p[:room]...)
		p = p[room:]
	}
	if len(p) >= toolOutputTailCap {
		c.tail = append(c.tail[:0], p[len(p)-toolOutputTailCap:]...)
		return origLen, nil
	}
	if len(c.tail)+len(p) > toolOutputTailCap {
		drop := len(c.tail) + len(p) - toolOutputTailCap
		copy(c.tail, c.tail[drop:])
		c.tail = c.tail[:len(c.tail)-drop]
	}
	c.tail = append(c.tail, p...)
	return origLen, nil
}

func (c *cappedOutput) Bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.tail) == 0 {
		out := make([]byte, len(c.head))
		copy(out, c.head)
		return out
	}
	out := make([]byte, 0, len(c.head)+1+len(c.tail))
	out = append(out, c.head...)
	out = append(out, '\n')
	out = append(out, c.tail...)
	return out
}

func (c *cappedOutput) String() string { return string(c.Bytes()) }

var (
	reUnrarMissing = regexp.MustCompile(`(?m)^Cannot find volume (.+)$`)
	reSevenMissing = regexp.MustCompile(`(?m)^(?:ERROR: )?Missing volume : (.+)$`)
)

// externalTools lists the supported tools in order of preference.
var externalTools = []externalTool{
	{
		names:   []string{"unrar"},
		formats: []string{"rar"},
		args: func(archive, stage, password string) []string {
			// -p- makes an encrypted archive fail at once instead of prompting.
			pw := "-p-"
			if password != "" {
				pw = "-p" + password
			}
			return []string{"x", "-y", "-o+", "-c-", "-ol-", pw, "--", archive, stage + string(filepath.Separator)}
		},
		stdinArgs: func(_, archive, stage string) []string {
			return []string{"x", "-y", "-o+", "-c-", "-ol-", "-p", "--", archive, stage + string(filepath.Separator)}
		},
		classify: func(code int, out string) (Kind, string) {
			low := strings.ToLower(out)
			switch {
			case reUnrarMissing.MatchString(out):
				return KindMissingVolume, filepath.Base(strings.TrimSpace(reUnrarMissing.FindStringSubmatch(out)[1]))
			case code == 11, strings.Contains(low, "wrong password"), strings.Contains(low, "incorrect password"):
				return KindWrongPassword, ""
			case code == 3:
				return KindCorrupt, ""
			case code == 5:
				return KindDiskFull, ""
			case code == 10, strings.Contains(low, "is not rar archive"):
				return KindUnsupported, ""
			}
			return KindIO, ""
		},
	},
	{
		names:   []string{"7zz", "7z", "7za"},
		formats: []string{"7z", "zip", "rar"},
		args: func(archive, stage, password string) []string {
			// A bare -p supplies an empty password, so nothing ever prompts.
			return []string{"x", "-y", "-bd", "-aoa", "-snl-", "-p" + password, "-o" + stage, "--", archive}
		},
		stdinArgs: func(name, archive, stage string) []string {
			// Only 7zz is known to read the prompt's answer from standard input; older
			// builds under the other names ask on the terminal instead.
			if name != "7zz" {
				return nil
			}
			return []string{"x", "-y", "-bd", "-aoa", "-snl-", "-o" + stage, "--", archive}
		},
		classify: func(code int, out string) (Kind, string) {
			low := strings.ToLower(out)
			switch {
			case strings.Contains(low, "wrong password"):
				return KindWrongPassword, ""
			case reSevenMissing.MatchString(out):
				return KindMissingVolume, filepath.Base(strings.TrimSpace(reSevenMissing.FindStringSubmatch(out)[1]))
			case strings.Contains(low, "unexpected end of archive"):
				return KindMissingVolume, ""
			case strings.Contains(low, "crc failed"), strings.Contains(low, "data error"), strings.Contains(low, "headers error"):
				return KindCorrupt, ""
			case strings.Contains(low, "no space left"), strings.Contains(low, "not enough space"):
				return KindDiskFull, ""
			case strings.Contains(low, "can't open as archive"), strings.Contains(low, "cannot open the file as"),
				strings.Contains(low, "unsupported method"):
				return KindUnsupported, ""
			}
			return KindIO, ""
		},
	},
	{
		names:   []string{"unar"},
		formats: []string{"rar", "7z", "zip"},
		args: func(archive, stage, password string) []string {
			args := []string{"-quiet", "-force-overwrite", "-no-directory", "-no-recursion", "-output-directory", stage}
			if password != "" {
				args = append(args, "-password", password)
			}
			// archive is absolute, so it can never be read as an option.
			return append(args, archive)
		},
		classify: func(code int, out string) (Kind, string) {
			low := strings.ToLower(out)
			switch {
			case strings.Contains(low, "requires a password"), strings.Contains(low, "incorrect password"),
				strings.Contains(low, "wrong password"):
				return KindWrongPassword, ""
			case strings.Contains(low, "not fully supported"), strings.Contains(low, "couldn't open archive"),
				strings.Contains(low, "couldn't recognize"):
				return KindUnsupported, ""
			case strings.Contains(low, "wrong checksum"), strings.Contains(low, "more data than was available"),
				strings.Contains(low, "corrupted"):
				return KindCorrupt, ""
			case strings.Contains(low, "no space left"):
				return KindDiskFull, ""
			}
			return KindIO, ""
		},
	},
}

// lookTool returns the first of names that FindTool can resolve.
func lookTool(names []string) (name, path string) {
	for _, n := range names {
		if p, ok := FindTool(n); ok {
			return n, p
		}
	}
	return "", ""
}

func formatOf(archivePath string) string {
	if f := sniffFormat(archivePath); f != "" {
		return f
	}
	low := strings.ToLower(archivePath)
	switch {
	case strings.Contains(low, ".7z"):
		return "7z"
	case strings.HasSuffix(low, ".zip"):
		return "zip"
	}
	return "rar"
}

// ExtractWithFallback unpacks with the built-in readers and, only when they
// report a recognised archive they cannot read, with an installed
// command-line tool. When no such tool is installed the error is KindNoTool
// and carries the built-in reader's explanation.
func ExtractWithFallback(ctx context.Context, archivePath string, opts Options) (*Result, error) {
	res, err := Extract(ctx, archivePath, opts)
	var native *Error
	if err == nil || !errors.As(err, &native) || native.Kind != KindUnsupported || !native.ToolMayHelp {
		return res, err
	}
	res, err = ExternalExtract(ctx, archivePath, opts)
	if IsKind(err, KindNoTool) {
		return nil, &Error{Kind: KindNoTool, Archive: native.Archive, Detail: native.Detail}
	}
	return res, err
}

// ExternalExtract unpacks an archive with a command-line tool located by
// FindTool (unrar, 7zz/7z/7za or unar). It exists for the rare archive the
// built-in readers report as unsupported. The tool writes into a private
// staging folder; the result goes through the same checks as a built-in
// extraction before anything is moved into opts.Dest, and failures are
// reported with the same error kinds. A tool that runs longer than
// opts.ToolTimeout is stopped together with its child processes.
func ExternalExtract(ctx context.Context, archivePath string, opts Options) (*Result, error) {
	base := filepath.Base(archivePath)
	abs, err := filepath.Abs(archivePath)
	if err != nil {
		return nil, classify(base, err)
	}
	if opts.Dest != "" {
		if absDest, derr := filepath.Abs(opts.Dest); derr == nil {
			opts.Dest = absDest
		}
	}
	a, err := locate(abs)
	switch {
	case err == nil && a.incomplete != nil:
		if err := a.incomplete(); err != nil {
			return nil, err
		}
	case err != nil:
		// Not a format the built-in readers recognise: go by the file name.
		a = &archive{format: formatOf(abs), name: base, volumes: VolumeFiles(abs)}
		for _, v := range a.volumes {
			if st, err := os.Stat(v); err == nil {
				a.packed += st.Size()
			}
		}
	}
	format, packed := a.format, a.packed
	limit, err := a.checkSpace(opts, packed)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.Dest, 0o755); err != nil {
		return nil, classify(base, err)
	}
	removeStaleStages(opts.Dest)

	last := &Error{Kind: KindNoTool, Archive: base}
	for _, tool := range externalTools {
		if !contains(tool.formats, format) {
			continue
		}
		name, bin := lookTool(tool.names)
		if bin == "" || insideAny(filepath.Dir(bin), []string{filepath.Clean(opts.Dest), filepath.Dir(abs)}) {
			continue
		}
		res, err := a.runTool(ctx, opts, tool, name, bin, abs, limit)
		if err == nil {
			return res, nil
		}
		last = classify(base, err)
		if last.Kind != KindUnsupported {
			return nil, last
		}
	}
	return nil, last
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// runTool tries each candidate password with one tool.
func (a *archive) runTool(ctx context.Context, opts Options, tool externalTool, name, bin, abs string, limit int64) (*Result, error) {
	candidates := []string{""}
	for _, pw := range opts.Passwords {
		if pw != "" && !strings.ContainsAny(pw, "\r\n\x00") && !contains(candidates, pw) {
			candidates = append(candidates, pw)
		}
	}
	locked := false
	for _, pw := range candidates {
		res, err := a.runToolOnce(ctx, opts, tool, name, bin, abs, pw, limit)
		if err == nil {
			return res, nil
		}
		switch KindOf(err) {
		case KindPasswordRequired, KindWrongPassword:
			locked = true
		case KindCorrupt, KindIO:
			// Once the tool has asked for a password, a failed attempt with
			// a candidate means that candidate was wrong: the tools report
			// it as a checksum or decoding error.
			if !locked || ctx.Err() != nil {
				return nil, err
			}
		default:
			return nil, err
		}
	}
	if len(candidates) == 1 {
		return nil, &Error{Kind: KindPasswordRequired, Archive: a.name}
	}
	return nil, &Error{Kind: KindWrongPassword, Archive: a.name}
}

func (a *archive) runToolOnce(ctx context.Context, opts Options, tool externalTool, name, bin, abs, password string, limit int64) (*Result, error) {
	stage, err := os.MkdirTemp(opts.Dest, stagePrefix)
	if err != nil {
		return nil, classify(a.name, err)
	}
	untrackStage := trackActiveStage(stage)
	defer func() {
		_ = os.RemoveAll(stage)
		untrackStage()
	}()

	idle := opts.ToolTimeout
	if idle <= 0 {
		idle = defaultToolTimeout
	}
	runtimeLimit := opts.ToolMaxRuntime
	if runtimeLimit <= 0 {
		runtimeLimit = defaultToolMaxRuntime
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	input, cleanup := a.isolate(opts.Dest, abs)
	defer cleanup()
	if !filepath.IsAbs(input) || strings.HasPrefix(input, "-") || strings.HasPrefix(input, "@") {
		return nil, &Error{Kind: KindUnsafe, Archive: a.name, Detail: "archive path is not a safe absolute path"}
	}
	argv := tool.args(input, stage, password)
	var answer io.Reader
	if password != "" && tool.stdinArgs != nil {
		if prompting := tool.stdinArgs(name, input, stage); prompting != nil {
			argv, answer = prompting, strings.NewReader(password+"\n")
		}
	}
	cmd := exec.CommandContext(runCtx, bin, argv...)
	cmd.Stdin = answer
	cmd.Dir = stage
	procutil.Configure(cmd)
	defer procutil.TieToParentLifetime(cmd)()
	cmd.Env = withUTF8Names(cmd.Env)
	outBuf := &cappedOutput{}
	printed := &byteCounter{}
	out := io.MultiWriter(outBuf, printed)
	cmd.Stdout = out
	cmd.Stderr = out

	// Monitor staging growth while the external tool runs so a decompression bomb is killed
	// before it fills the disk instead of waiting until extraction completes.
	var (
		budgetMu  sync.Mutex
		budgetErr *Error
	)
	watchDone := make(chan struct{})
	stopWatch := make(chan struct{})
	go func() {
		defer close(watchDone)
		a.watchStageBudget(stopWatch, stage, opts, limit, func(e *Error) {
			budgetMu.Lock()
			if budgetErr == nil {
				budgetErr = e
			}
			budgetMu.Unlock()
			cancel()
		})
	}()

	stopProgress := startToolWatch(name, idle, runtimeLimit, func() int64 {
		return printed.n.Load() + writeActivity(stage, false)
	}, cancel)
	runErr := cmd.Run()
	stalled := stopProgress()
	close(stopWatch)
	<-watchDone
	output := outBuf.Bytes()

	budgetMu.Lock()
	bErr := budgetErr
	budgetMu.Unlock()
	if bErr != nil {
		return nil, bErr
	}
	if ctx.Err() != nil {
		return nil, classify(a.name, ctx.Err())
	}
	if stalled != nil {
		return nil, &Error{Kind: KindIO, Archive: a.name, Err: stalled}
	}
	if runErr != nil {
		code := -1
		var exit *exec.ExitError
		if errors.As(runErr, &exit) {
			code = exit.ExitCode()
		}
		kind, volume := tool.classify(code, withoutPaths(string(output), input, abs))
		if kind == KindWrongPassword && password == "" {
			kind = KindPasswordRequired
		}
		e := &Error{Kind: kind, Archive: a.name, Volume: volume, Err: runErr}
		switch kind {
		case KindCorrupt:
			e.Detail = "a volume does not match its checksum"
		case KindDiskFull:
			e.Detail = "the disk filled up while writing"
		case KindUnsupported:
			e.Detail = name + " cannot read it"
		case KindIO:
			e.Err = fmt.Errorf("%s: %s", name, lastLine(output))
		}
		return nil, e
	}
	plan, total, err := a.planStaged(opts, stage, limit)
	if err != nil {
		return nil, err
	}
	files, err := commitStage(stage, opts.Dest, plan)
	if err != nil {
		return nil, classify(a.name, err)
	}
	return &Result{Format: a.format, Files: files, Volumes: a.volumes, Bytes: total}, nil
}

// withoutPaths removes the archive's paths and file names from tool output,
// so a name that happens to hold a phrase such as "wrong password" is not
// read as the tool's own message.
func withoutPaths(out string, paths ...string) string {
	for _, p := range paths {
		if p != "" {
			out = strings.ReplaceAll(out, p, "")
		}
	}
	for _, p := range paths {
		if p != "" {
			out = strings.ReplaceAll(out, filepath.Base(p), "")
		}
	}
	return out
}

// isolate links the volumes of the set into a private folder under dest and
// returns the path of its first volume there, so a tool starts at the
// beginning of the set and sees nothing else: tools that guess volume names
// would otherwise pick up unrelated archives lying next to it. When links
// cannot be made the original path of the first volume is returned.
func (a *archive) isolate(dest, abs string) (input string, cleanup func()) {
	if len(a.volumes) == 0 {
		return abs, func() {}
	}
	first := a.volumes[0]
	dir, err := os.MkdirTemp(dest, stagePrefix)
	if err != nil {
		return first, func() {}
	}
	untrackIso := trackActiveStage(dir)
	for _, volume := range a.volumes {
		target := filepath.Join(dir, filepath.Base(volume))
		if os.Symlink(volume, target) != nil && os.Link(volume, target) != nil {
			_ = os.RemoveAll(dir)
			untrackIso()
			return first, func() {}
		}
	}
	return filepath.Join(dir, filepath.Base(first)), func() {
		_ = os.RemoveAll(dir)
		untrackIso()
	}
}

// withUTF8Names makes sure a tool runs with a UTF-8 character type, without
// which some refuse to create files whose names are not plain ASCII. When env is
// nil (default exec.Cmd inheritance), it starts from os.Environ() so PATH, HOME,
// TMPDIR and system variables are preserved.
func withUTF8Names(env []string) []string {
	if len(env) == 0 {
		env = os.Environ()
	}
	for _, kv := range env {
		key, value, _ := strings.Cut(kv, "=")
		if (key == "LC_CTYPE" || key == "LANG") && strings.Contains(strings.ToUpper(strings.ReplaceAll(value, "-", "")), "UTF8") {
			return env
		}
	}
	out := make([]string, len(env), len(env)+1)
	copy(out, env)
	return append(out, "LC_CTYPE=C.UTF-8")
}

// lastLine returns the last non-empty line of tool output, shortened.
func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(bytes.ToValidUTF8(out, []byte("?")))), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if len(line) > 180 {
		line = line[:180]
	}
	if line == "" {
		return "the tool failed without a message"
	}
	return line
}

// checkExternalOutputSize enforces opts.MaxBytes, available free-space limit, and the archive-bomb
// expansion ratio on bytes unpacked by an external tool.
func (a *archive) checkExternalOutputSize(opts Options, spaceLimit, total int64) *Error {
	if opts.MaxBytes > 0 && total > opts.MaxBytes {
		return &Error{Kind: KindTooLarge, Archive: a.name,
			Detail: fmt.Sprintf("it unpacks to more than the %s allowed", formatBytes(opts.MaxBytes))}
	}
	if spaceLimit > 0 && total > spaceLimit {
		return &Error{Kind: KindDiskFull, Archive: a.name,
			Detail: fmt.Sprintf("it unpacks to %s, exceeding available space (%s)", formatBytes(total), formatBytes(spaceLimit))}
	}
	ratio, floor := opts.MaxRatio, opts.RatioFloor
	if ratio <= 0 {
		ratio = defaultMaxRatio
	}
	if floor <= 0 {
		floor = defaultRatioFloor
	}
	if a.packed > 0 && total > floor && total/a.packed > ratio {
		return &Error{Kind: KindTooLarge, Archive: a.name,
			Detail: fmt.Sprintf("%s of archive unpacks to %s, which is how archive bombs are built", formatBytes(a.packed), formatBytes(total))}
	}
	return nil
}

// planStaged applies the entry safety rules to files an external tool wrote
// into stage and returns them as a plan for commitStage.
func (a *archive) planStaged(opts Options, stage string, limit int64) ([]planned, int64, error) {
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultMaxEntries
	}
	blocked := opts.Blocked
	if blocked == nil {
		blocked = defaultBlocked
	}
	names := newNamespace()
	var plan []planned
	var total int64
	err := filepath.WalkDir(stage, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == stage {
			return nil
		}
		relOS, err := filepath.Rel(stage, p)
		if err != nil {
			return err
		}
		from := filepath.ToSlash(relOS)
		if len(plan) >= maxEntries {
			return &Error{Kind: KindTooLarge, Archive: a.name, Detail: fmt.Sprintf("it holds more than %d entries", maxEntries)}
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return &Error{Kind: KindUnsafe, Archive: a.name, Entry: from,
				Detail: fmt.Sprintf("it holds a link or special file (%q)", displayName(from))}
		}
		rel, reason := safeRelPath(from)
		if reason != "" {
			return &Error{Kind: KindUnsafe, Archive: a.name, Entry: from,
				Detail: fmt.Sprintf("it holds an entry with a %s (%q)", reason, displayName(from))}
		}
		if d.IsDir() {
			plan = append(plan, planned{entry: entry{name: from, dir: true}, rel: names.dir(rel), from: from})
			return nil
		}
		if blocked(filepath.Base(p)) || blocked(path.Base(rel)) {
			return &Error{Kind: KindFake, Archive: a.name, Entry: from,
				Detail: fmt.Sprintf("it holds %q, a program or script that is never part of a media release", path.Base(rel))}
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		if bErr := a.checkExternalOutputSize(opts, limit, total); bErr != nil {
			return bErr
		}
		plan = append(plan, planned{entry: entry{name: from, size: info.Size()}, rel: names.file(rel), from: from})
		return nil
	})
	if err != nil {
		return nil, 0, classify(a.name, err)
	}
	hasFile := false
	for _, p := range plan {
		hasFile = hasFile || !p.dir
	}
	if !hasFile {
		return nil, 0, &Error{Kind: KindCorrupt, Archive: a.name, Detail: "it holds no files"}
	}
	return plan, total, nil
}

// watchStageBudget polls stage while an external tool runs and invokes onExceeded as soon as
// extracted bytes, expansion ratio, or entry count crosses the configured safety limits.
func (a *archive) watchStageBudget(stop <-chan struct{}, stage string, opts Options, limit int64, onExceeded func(*Error)) {
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultMaxEntries
	}
	interval := stageWatchInterval
	if interval <= 0 {
		interval = 150 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			var count int
			var total int64
			var exceeded *Error
			_ = filepath.WalkDir(stage, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil || p == stage {
					return nil
				}
				count++
				if count > maxEntries {
					exceeded = &Error{Kind: KindTooLarge, Archive: a.name, Detail: fmt.Sprintf("it holds more than %d entries", maxEntries)}
					return fs.SkipAll
				}
				if !d.Type().IsRegular() && !d.IsDir() {
					exceeded = &Error{Kind: KindUnsafe, Archive: a.name, Detail: "it contains a link or special file"}
					return fs.SkipAll
				}
				if d.Type().IsRegular() {
					if info, err := d.Info(); err == nil {
						total += info.Size()
						if bErr := a.checkExternalOutputSize(opts, limit, total); bErr != nil {
							exceeded = bErr
							return fs.SkipAll
						}
					}
				}
				return nil
			})
			if exceeded != nil {
				onExceeded(exceeded)
				return
			}
		}
	}
}

var rePar2Need = regexp.MustCompile(`You need (\d+) more recovery blocks`)

// ExternalPar2Repair runs the par2 command-line tool on the recovery set whose
// index file is par2File. It is the fallback for sets CheckPar2 cannot use.
// The returned error is KindNoTool when par2 is not installed.
func ExternalPar2Repair(ctx context.Context, par2File string) error {
	// -p leaves no .1 backup copies behind for the archive detection to pick up as volumes.
	return runPar2(ctx, par2File, "repair", "-p")
}

// ExternalPar2Verify checks the recovery set whose index file is par2File with the par2
// command-line tool, without changing any file.
func ExternalPar2Verify(ctx context.Context, par2File string) error {
	return runPar2(ctx, par2File, "verify")
}

func runPar2(ctx context.Context, par2File string, args ...string) error {
	absPar2, err := filepath.Abs(par2File)
	if err != nil {
		return classify("the download", err)
	}
	bin, found := FindTool("par2")
	if !found || insideAny(filepath.Dir(bin), []string{filepath.Dir(absPar2)}) {
		return &Error{Kind: KindNoTool, Archive: "the download", Detail: "the par2 tool is not installed"}
	}
	idle := par2ToolTimeout
	if idle <= 0 {
		idle = defaultToolTimeout
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The tool's own progress lines count as activity, so it runs without -q.
	cmd := exec.CommandContext(runCtx, bin, append(append(args, "--"), filepath.Base(absPar2))...)
	cmd.Dir = filepath.Dir(absPar2)
	procutil.Configure(cmd)
	defer procutil.TieToParentLifetime(cmd)()
	outBuf := &cappedOutput{}
	printed := &byteCounter{}
	sink := io.MultiWriter(outBuf, printed)
	cmd.Stdout = sink
	cmd.Stderr = sink
	stopProgress := startToolWatch("par2", idle, par2ToolMaxRuntime, func() int64 {
		return printed.n.Load() + writeActivity(cmd.Dir, true)
	}, cancel)
	runErr := cmd.Run()
	stalled := stopProgress()
	out := outBuf.Bytes()
	if ctx.Err() != nil {
		return classify("the download", ctx.Err())
	}
	if stalled != nil {
		return &Error{Kind: KindIO, Archive: "the download", Err: stalled}
	}
	if runErr == nil {
		return nil
	}
	if m := rePar2Need.FindStringSubmatch(string(out)); m != nil {
		return &Error{Kind: KindCorrupt, Archive: "the download",
			Detail: fmt.Sprintf("repair is not possible: %s more recovery block(s) are needed than were downloaded", m[1])}
	}
	return &Error{Kind: KindCorrupt, Archive: "the download", Detail: "repair failed: " + lastLine(out), Err: runErr}
}
