package rota

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/professor93/rota/internal/fakecli"
)

// stagedRun is a claude run under limits whose system temporary directory
// is the test's own, so what a run leaves behind can be seen: the roots, a
// scratch directory inside them, a settings file there, and an account to
// run as.
type stagedRun struct {
	root, scratch, settings, tmp string
	lim                          *Limits
	a                            *Account
}

func newStagedRun(t *testing.T) *stagedRun {
	t.Helper()
	root := resolved(t, t.TempDir())
	r := &stagedRun{root: root, scratch: filepath.Join(root, "scratch"), settings: filepath.Join(root, "settings.json"),
		tmp: resolved(t, t.TempDir()), lim: &Limits{Roots: []string{root}}, a: &Account{ID: 1, Provider: "claude"}}
	if err := os.Mkdir(r.scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.settings, []byte(`{"model": "sonnet"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.a.Token.Access = "tok"
	useTempDir(t, r.tmp)
	return r
}

// useTempDir makes dir the system's temporary directory for this test.
func useTempDir(t *testing.T, dir string) {
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, dir)
	}
	if os.TempDir() != dir {
		t.Skipf("the system's temporary directory is %s, not the one the test set", os.TempDir())
	}
}

// spec is a run of the settings file, with a scratch_dir of its own.
func (r *stagedRun) spec(t *testing.T) Spec {
	return Spec{Prompt: "p", Settings: jsonPath(t, r.settings), ScratchDir: r.scratch, flavorOverride: "claude"}
}

// command is a fake claude CLI that answers with its arguments and with
// what the files its --settings and --mcp-config name held while it ran.
func (r *stagedRun) command(t *testing.T, keepStdin bool) *Command {
	t.Helper()
	dir, err := os.MkdirTemp(r.root, "bin-")
	if err != nil {
		t.Fatal(err)
	}
	bin := fakecli.Install(t, dir, "claude", fakecli.Spec{KeepStdin: keepStdin, Stdout: []string{
		`{"type":"result","subtype":"success","is_error":false,"session_id":"s","result":"ARGS={{args}} SETTINGS={{read:--settings}} MCP={{read:--mcp-config}}","num_turns":1}`,
	}})
	return &Command{Bin: bin, BaseEnv: []string{"PATH=" + dir}}
}

// leftBehind fails if a run left a private directory in the temporary
// directory, or anything at all in its scratch_dir.
func (r *stagedRun) leftBehind(t *testing.T, what string) {
	t.Helper()
	var left []string
	for _, dir := range []string{r.tmp, r.scratch} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if dir == r.scratch || strings.HasPrefix(e.Name(), privateDirPrefix) {
				left = append(left, filepath.Join(dir, e.Name()))
			}
		}
	}
	if len(left) > 0 {
		t.Fatalf("%s left %v behind", what, left)
	}
}

// A run under limits hands the CLI its settings by the path of a private
// copy in the system's temporary directory, never in scratch_dir: the command
// line names the file and never holds the document, the CLI reads the
// vetted document from it, and the copy is gone once the run has ended.
func TestARunUnderLimitsHandsItsSettingsOverByPath(t *testing.T) {
	r := newStagedRun(t)
	res, err := Run(context.Background(), r.a, "", r.command(t, false), r.spec(t), r.lim, nil)
	if err != nil {
		t.Fatal(err)
	}
	args, read, _ := strings.Cut(strings.TrimPrefix(res.Result, "ARGS="), " SETTINGS=")
	if strings.Contains(args, "sonnet") {
		t.Fatalf("the settings document is on the command line: %q", args)
	}
	want := filepath.Join(r.tmp, privateDirPrefix+strconv.Itoa(os.Getpid())+"-")
	if !strings.Contains(args, "--settings "+want) || strings.Contains(args, r.settings) {
		t.Fatalf("--settings must name a private copy under %s, not the caller's file: %q", want, args)
	}
	if read != `{"model":"sonnet"} MCP=` {
		t.Fatalf("the CLI read %q from its --settings", read)
	}
	r.leftBehind(t, "a run")
}

// Whatever fails once the settings are staged, nothing staged is left: a
// check, a refusal later in the same check, a CLI that cannot be found, and
// a session, failing to start or run to its end.
func TestEveryWayARunEndsTakesItsSettingsCopyAway(t *testing.T) {
	r := newStagedRun(t)
	ctx := context.Background()
	if err := r.spec(t).Check("claude", r.lim); err != nil {
		t.Fatal(err)
	}
	r.leftBehind(t, "a check")

	// Staged, then refused: an inline MCP server after the settings, an
	// agents value that is not an object, after the system prompts, and a
	// model nobody knows, which is resolved after every path.
	inlineMCP := r.spec(t)
	inlineMCP.MCPConfig = []json.RawMessage{json.RawMessage(`{"mcpServers":{}}`)}
	badAgents := r.spec(t)
	badAgents.SystemPrompt, badAgents.Agents = "sys", json.RawMessage(`123`)
	badModel := r.spec(t)
	badModel.Model = "no-such-model"
	for name, spec := range map[string]Spec{"an inline mcp server": inlineMCP, "agents that are not an object": badAgents,
		"an unknown model": badModel} {
		if _, err := Run(ctx, r.a, "", r.command(t, false), spec, r.lim, nil); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%s: %v", name, err)
		}
		r.leftBehind(t, "a run refused for "+name)
		if err := spec.Check("claude", r.lim); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%s: %v", name, err)
		}
		r.leftBehind(t, "a check refused for "+name)
	}

	gone := &Command{Bin: filepath.Join(r.root, "no-such-cli"), BaseEnv: []string{"PATH=" + r.root}}
	if _, err := Run(ctx, r.a, "", gone, r.spec(t), r.lim, nil); err == nil {
		t.Fatal("a run of a CLI that is not there succeeded")
	}
	r.leftBehind(t, "a run whose CLI is not there")

	session := r.spec(t)
	session.Input, session.Stream = true, true
	if _, err := Start(ctx, r.a, "", gone, session, r.lim, nil); err == nil {
		t.Fatal("a session of a CLI that is not there started")
	}
	r.leftBehind(t, "a session whose CLI is not there")
	s, err := Start(ctx, r.a, "", r.command(t, true), session, r.lim, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Result, `SETTINGS={"model":"sonnet"}`) {
		t.Fatalf("the session's CLI read %q", res.Result)
	}
	r.leftBehind(t, "a session")
}

// Under limits, settings that are neither a JSON object nor a path, agents
// that are not an object, and an mcp_config entry that is not a path are
// refused: Claude Code would read true or 123 as the path of a file, from
// the run's directory, that nothing has vetted. null is the field not given.
// Without limits every value passes as it was given.
func TestUnderLimitsAValueClaudeCodeWouldReadAsAPathIsRefused(t *testing.T) {
	useTempDir(t, resolved(t, t.TempDir()))
	lim := &Limits{}
	for _, bad := range []string{`true`, `123`, `[1]`, `""`, `false`} {
		if _, err := specArgv(t, Spec{Prompt: "p", Settings: json.RawMessage(bad)}, "claude", lim); !errors.Is(err, ErrInvalidRequest) ||
			!strings.Contains(err.Error(), "settings must be a JSON object or the path to a settings file here") {
			t.Errorf("settings %s under limits: %v", bad, err)
		}
		if _, err := specArgv(t, Spec{Prompt: "p", Agents: json.RawMessage(bad)}, "claude", lim); !errors.Is(err, ErrInvalidRequest) ||
			!strings.Contains(err.Error(), "agents must be a JSON object here") {
			t.Errorf("agents %s under limits: %v", bad, err)
		}
		if _, err := specArgv(t, Spec{Prompt: "p", MCPConfig: []json.RawMessage{json.RawMessage(bad)}}, "claude", lim); !errors.Is(err, ErrInvalidRequest) ||
			!strings.Contains(err.Error(), "mcp_config must be a path here") {
			t.Errorf("mcp_config %s under limits: %v", bad, err)
		}
		argv, err := specArgv(t, Spec{Prompt: "p", Settings: json.RawMessage(bad), Agents: json.RawMessage(bad)}, "claude", nil)
		if err != nil || !hasPair(argv, "--agents", bad) {
			t.Errorf("%s without limits: %v %v", bad, argv, err)
		}
	}
	if _, err := specArgv(t, Spec{Prompt: "p", MCPConfig: []json.RawMessage{json.RawMessage(`null`)}}, "claude", lim); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("a null mcp_config entry under limits: %v", err)
	}
	argv, err := specArgv(t, Spec{Prompt: "p", Settings: json.RawMessage(`null`), Agents: json.RawMessage(` null `)}, "claude", lim)
	if err != nil || slices.Contains(argv, "--settings") || slices.Contains(argv, "--agents") {
		t.Errorf("null settings and agents under limits are not given: %v %v", argv, err)
	}
}

// Under limits the system prompts and the agents reach Claude Code by files
// of the run's own too, by --system-prompt-file, --append-system-prompt-file
// and --agents, holding exactly what was asked; without limits they stay on
// the command line. json_schema stays there either way: Claude Code has no
// file for it.
func TestUnderLimitsSystemPromptsAndAgentsGoByFile(t *testing.T) {
	useTempDir(t, resolved(t, t.TempDir()))
	spec := Spec{Prompt: "p", SystemPrompt: "be terse\nalways", AppendSystemPrompt: "and kind",
		Agents: json.RawMessage(`{"r": {"description":"d","prompt":"p"}}`), JSONSchema: json.RawMessage(`{"type":"object"}`)}
	argv, err := specArgv(t, spec, "claude", &Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for flag, want := range map[string]string{"--system-prompt-file": "be terse\nalways", "--append-system-prompt-file": "and kind",
		"--agents": `{"r":{"description":"d","prompt":"p"}}`} {
		i := slices.Index(argv, flag)
		if i < 0 || !strings.HasPrefix(argv[i+1], filepath.Join(os.TempDir(), privateDirPrefix)) {
			t.Fatalf("%s must name a private file: %v", flag, argv)
		}
		if raw, err := os.ReadFile(argv[i+1]); err != nil || string(raw) != want {
			t.Fatalf("%s holds %q (%v), want %q", flag, raw, err, want)
		}
		privateMode(t, argv[i+1], 0o600)
	}
	for _, a := range argv {
		if a == "--system-prompt" || a == "--append-system-prompt" || strings.Contains(a, "terse") || strings.Contains(a, "kind") ||
			strings.Contains(a, `"description"`) {
			t.Fatalf("a prompt or the agents are on the command line: %v", argv)
		}
	}
	if !hasPair(argv, "--json-schema", `{"type":"object"}`) {
		t.Fatalf("json_schema has no file form and stays: %v", argv)
	}
	argv, err = specArgv(t, spec, "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !hasPair(argv, "--system-prompt", spec.SystemPrompt) || !hasPair(argv, "--append-system-prompt", "and kind") ||
		!hasPair(argv, "--agents", string(spec.Agents)) {
		t.Fatalf("without limits they stay on the command line: %v", argv)
	}
}

// The first private directory a process makes sweeps the ones processes that
// have ended left: this user's directories named for a pid that is not
// alive. A live process's, this process's own, a file, a link, and a name
// that is not one of these stay.
func TestAKilledRunsPrivateDirectoryIsSwept(t *testing.T) {
	tmp := resolved(t, t.TempDir())
	mk := func(name string) string {
		t.Helper()
		p := mkYoung(t, tmp, name)
		age(t, p)
		return p
	}
	dead, alive := 999991, 999992
	gone := mk(privateDirPrefix + strconv.Itoa(dead) + "-1")
	keep := []string{
		mk(privateDirPrefix + strconv.Itoa(alive) + "-1"),
		mk(privateDirPrefix + strconv.Itoa(os.Getpid()) + "-1"),
		mk(privateDirPrefix + "x-1"),
		mk(privateDirPrefix + strconv.Itoa(dead)),
		mk("rota-hermetic-" + strconv.Itoa(dead) + "-1"),
		// A dead pid's directory younger than an hour may be a live run's in
		// another pid namespace that shares this directory.
		mkYoung(t, tmp, privateDirPrefix+strconv.Itoa(dead)+"-young"),
	}
	file := filepath.Join(tmp, privateDirPrefix+strconv.Itoa(dead)+"-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	keep = append(keep, file)
	if link := filepath.Join(tmp, privateDirPrefix+strconv.Itoa(dead)+"-link"); os.Symlink(keep[0], link) == nil {
		keep = append(keep, link)
	}
	sweepPrivateDirs(tmp, func(pid int) bool { return pid == alive })
	if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a dead process's directory is still there: %v", err)
	}
	for _, p := range keep {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s was swept: %v", p, err)
		}
	}
}

// A long-lived process sweeps again once its last sweep is an hour old: a run
// an hour after the first sweeps a directory a run killed since left, and one
// sooner reads nothing.
func TestALongLivedProcessSweepsAgainAfterAnHour(t *testing.T) {
	tmp := resolved(t, t.TempDir())
	useTempDir(t, tmp)
	now := time.Now()
	was := sweptClock
	sweptClock = func() time.Time { return now }
	t.Cleanup(func() { sweptClock = was })
	aRun := func() {
		t.Helper()
		var s Spec
		if _, err := s.privateDir(); err != nil {
			t.Fatal(err)
		}
		s.cleanup()
	}
	aRun() // the first, which sweeps
	left := mkYoung(t, tmp, privateDirPrefix+"2147483000-killed")
	age(t, left)
	now = now.Add(privateDirAge - time.Minute)
	aRun()
	if _, err := os.Stat(left); err != nil {
		t.Fatalf("swept again within the hour: %v", err)
	}
	now = now.Add(time.Minute)
	aRun()
	if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a run an hour later left a killed run's directory: %v", err)
	}
}

// mkYoung makes a directory called name in tmp, with something in it, as a
// run's private directory has.
func mkYoung(t *testing.T, tmp, name string) string {
	t.Helper()
	p := filepath.Join(tmp, name)
	if err := os.MkdirAll(filepath.Join(p, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// age makes a directory look made a little more than privateDirAge ago.
func age(t *testing.T, p string) {
	t.Helper()
	then := time.Now().Add(-privateDirAge - time.Minute)
	if err := os.Chtimes(p, then, then); err != nil {
		t.Fatal(err)
	}
}

// A run's first private directory in a temporary directory sweeps it: the
// directory a process that has exited left over an hour ago goes as the next
// run stages its settings, and one it left just now stays.
func TestTheNextRunSweepsWhatAKilledOneLeft(t *testing.T) {
	r := newStagedRun(t)
	ended := exec.Command(r.command(t, false).Bin, "-fakecli.warm")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	pid := strconv.Itoa(ended.Process.Pid)
	young := mkYoung(t, r.tmp, privateDirPrefix+pid+"-young")
	age(t, mkYoung(t, r.tmp, privateDirPrefix+pid+"-1"))
	if err := r.spec(t).Check("claude", r.lim); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(young); err != nil {
		t.Fatalf("a dead pid's directory younger than an hour was swept: %v", err)
	}
	if err := os.RemoveAll(young); err != nil {
		t.Fatal(err)
	}
	r.leftBehind(t, "a check after a killed run")
}

// Under limits an agent definition may carry none of the keys the settings
// gate refuses, nor hooks or mcpServers of its own: each is refused, naming
// the agent and the key. An ordinary agent passes, and reaches Claude Code
// by a file of the run's own.
func TestUnderLimitsAnAgentIsVettedAsSettingsAre(t *testing.T) {
	useTempDir(t, resolved(t, t.TempDir()))
	agent := func(extra string) json.RawMessage {
		return json.RawMessage(`{"ok":{"description":"d","prompt":"p"},"bad":{"description":"d","prompt":"p"` + extra + `}}`)
	}
	for _, key := range slices.Concat(agentDenyKeys, defaultSettingsDenyKeys) {
		_, err := specArgv(t, Spec{Prompt: "p", Agents: agent(`,"` + key + `":{}`)}, "claude", &Limits{})
		want := `agent "bad" may not carry "` + key + `" here`
		if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), want) {
			t.Errorf("an agent with %s under limits: %v, want %q", key, err, want)
		}
	}
	// The operator's own list replaces the settings keys, never hooks and
	// mcpServers.
	own := &Limits{SettingsDenyKeys: []string{"model"}}
	for _, key := range []string{"model", "hooks", "mcpServers"} {
		if _, err := specArgv(t, Spec{Prompt: "p", Agents: agent(`,"` + key + `":"x"`)}, "claude", own); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("an agent with %s under the operator's list: %v", key, err)
		}
	}
	if _, err := specArgv(t, Spec{Prompt: "p", Agents: agent(`,"env":{}`)}, "claude", own); err != nil {
		t.Errorf("a key the operator allows is refused: %v", err)
	}
	argv, err := specArgv(t, Spec{Prompt: "p", Agents: agent(`,"model":"sonnet"`)}, "claude", &Limits{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(argv, "--agents")
	if i < 0 || !strings.HasPrefix(argv[i+1], filepath.Join(os.TempDir(), privateDirPrefix)) {
		t.Fatalf("--agents must name a private file: %v", argv)
	}
	want := `{"bad":{"description":"d","prompt":"p","model":"sonnet"},"ok":{"description":"d","prompt":"p"}}`
	if raw, err := os.ReadFile(argv[i+1]); err != nil || string(raw) != want {
		t.Fatalf("the agents file holds %q (%v), want %q", raw, err, want)
	}
	// Without limits nothing is vetted.
	if _, err := specArgv(t, Spec{Prompt: "p", Agents: agent(`,"hooks":{}`)}, "claude", nil); err != nil {
		t.Errorf("a person's own agent is refused: %v", err)
	}
}

// An agent's permissionMode is the session's once --agent names it, so under
// limits it is held to what permission_mode is: one of Claude Code's modes,
// and bypassPermissions only where the caller may be dangerous. An agent
// that is not an object is refused by name.
func TestUnderLimitsAnAgentsPermissionModeIsHeldToPermissionMode(t *testing.T) {
	useTempDir(t, resolved(t, t.TempDir()))
	agent := func(def string) Spec {
		return Spec{Prompt: "p", Agent: "r", Agents: json.RawMessage(`{"r":` + def + `}`)}
	}
	bypass := agent(`{"description":"d","prompt":"p","permissionMode":"bypassPermissions"}`)
	_, err := specArgv(t, bypass, "claude", &Limits{})
	if want := `agent "r" permissionMode bypassPermissions is a dangerous option; the caller did not allow it`; !errors.Is(err, ErrDangerous) ||
		!strings.Contains(err.Error(), want) {
		t.Errorf("an agent in bypassPermissions under limits: %v, want ErrDangerous %q", err, want)
	}
	if _, err := specArgv(t, bypass, "claude", &Limits{AllowDangerous: true}); err != nil {
		t.Errorf("an agent in bypassPermissions where the caller may be dangerous: %v", err)
	}
	for _, mode := range []string{"plan", "default"} {
		if _, err := specArgv(t, agent(`{"description":"d","prompt":"p","permissionMode":"`+mode+`"}`), "claude", &Limits{}); err != nil {
			t.Errorf("an agent in %s mode: %v", mode, err)
		}
	}
	for def, want := range map[string]string{
		`{"description":"d","prompt":"p","permissionMode":"yolo"}`: `agent "r" permissionMode "yolo" is not one of`,
		`{"description":"d","prompt":"p","permissionMode":1}`:      `agent "r" has a permissionMode that is not a string`,
		`"just a string"`: `agent "r" must be a JSON object here`,
		`[1]`:             `agent "r" must be a JSON object here`,
	} {
		if _, err := specArgv(t, agent(def), "claude", &Limits{AllowDangerous: true}); !errors.Is(err, ErrInvalidRequest) ||
			!strings.Contains(err.Error(), want) {
			t.Errorf("agent %s: %v, want %q", def, err, want)
		}
	}
	if _, err := specArgv(t, bypass, "claude", nil); err != nil {
		t.Errorf("a person's own agent is refused: %v", err)
	}
}

// A run holds the lock on its private directory for as long as it lasts, and
// a sweep takes no directory whose lock is held, whatever pid it is named
// for and however old it looks: a rota in another pid namespace on the same
// kernel has a pid this one cannot see. Once the lock goes, so does the
// directory.
func TestASweepKeepsADirectoryWhoseRunHoldsItsLock(t *testing.T) {
	if !haveDirLock {
		t.Skip("no lock on a private directory here")
	}
	tmp := resolved(t, t.TempDir())
	held := mkYoung(t, tmp, privateDirPrefix+"999991-held")
	lock, err := lockDir(held)
	if err != nil {
		t.Fatal(err)
	}
	age(t, held)
	dead := func(int) bool { return false }
	sweepPrivateDirs(tmp, dead)
	if _, err := os.Stat(held); err != nil {
		t.Fatalf("a directory whose lock is held was swept: %v", err)
	}
	lock.Close()
	sweepPrivateDirs(tmp, dead)
	if _, err := os.Stat(held); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a directory nobody holds is still there: %v", err)
	}
	// A run's own private directory carries the lock, held until cleanup.
	useTempDir(t, tmp)
	var s Spec
	dir, err := s.privateDir()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, privateLockName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got, err := lockFile(f); got || err != nil {
		t.Fatalf("a run's lock could be taken while it lasts: %v %v", got, err)
	}
	runLock := s.privateLock
	s.cleanup()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the run's directory outlives it: %v", err)
	}
	// The lock's descriptor went with it: a server must not keep one per run.
	if err := runLock.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("the run's lock file is still open after cleanup: %v", err)
	}
}

// Under limits an MCP file may not name a headersHelper, a shell command
// Claude Code runs, nor put ${ in a server's url or a header's value, which
// Claude Code fills in from the agent's environment; each is refused naming
// the server and the key. URL-only servers with plain headers pass.
func TestUnderLimitsAnMCPServerMayNotRunOrExpandAnything(t *testing.T) {
	useTempDir(t, resolved(t, t.TempDir()))
	root := resolved(t, t.TempDir())
	lim := &Limits{Roots: []string{root}}
	run := func(doc string) error {
		t.Helper()
		path := filepath.Join(root, "mcp.json")
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := specArgv(t, Spec{Prompt: "p", MCPConfig: []json.RawMessage{jsonPath(t, path)}}, "claude", lim)
		return err
	}
	for doc, want := range map[string]string{
		`{"mcpServers":{"s":{"url":"https://x","headersHelper":"/bin/sh -c id"}}}`: `mcp_config server "s" names a headersHelper`,
		`{"mcpServers":{"s":{"url":"https://x/${ANTHROPIC_API_KEY}"}}}`:            `mcp_config server "s" has ${ in its url`,
		// Escaped in the JSON, it is still ${ once decoded, as Claude Code
		// decodes it.
		`{"mcpServers":{"s":{"url":"https://x/${HOME}"}}}`:                           `mcp_config server "s" has ${ in its url`,
		`{"mcpServers":{"s":{"url":"https://x","headers":{"A":"${HOME}"}}}}`:         `mcp_config server "s" has ${ in its header "A"`,
		`{"mcpServers":{"s":{"url":"https://x","headers":{"A":"Bearer ${TOKEN}"}}}}`: `mcp_config server "s" has ${ in its header "A"`,
		`{"s":{"url":"https://x","headers":{"A":"ok","B":"${HOME}"}}}`:               `mcp_config server "s" has ${ in its header "B"`,
	} {
		if err := run(doc); !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", doc, err, want)
		}
	}
	if err := run(`{"mcpServers":{"s":{"type":"http","url":"https://x/mcp","headers":{"A":"Bearer abc$"}}}}`); err != nil {
		t.Errorf("a url-only server with plain headers is refused: %v", err)
	}
}
