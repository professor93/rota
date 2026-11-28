package rota

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/professor93/rota/internal/fakecli"
)

// stagedRun is a claude run under limits whose scratch files land in a
// directory of the test's own, so what a run leaves behind can be seen: the
// roots, that scratch directory inside them, a settings file there, and an
// account to run as.
type stagedRun struct {
	root, scratch, settings string
	lim                     *Limits
	a                       *Account
}

func newStagedRun(t *testing.T) *stagedRun {
	t.Helper()
	root := resolved(t, t.TempDir())
	r := &stagedRun{root: root, scratch: filepath.Join(root, "scratch"), settings: filepath.Join(root, "settings.json"),
		lim: &Limits{Roots: []string{root}}, a: &Account{ID: 1, Provider: "claude"}}
	if err := os.Mkdir(r.scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.settings, []byte(`{"model": "sonnet"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.a.Token.Access = "tok"
	return r
}

// spec is a run of the settings file, from the test's scratch directory.
func (r *stagedRun) spec(t *testing.T) Spec {
	return Spec{Prompt: "p", Settings: jsonPath(t, r.settings), ScratchDir: r.scratch, flavorOverride: "claude"}
}

// command is a fake claude CLI that answers with its arguments and with
// what the files its --settings and --mcp-config name held while it ran.
func (r *stagedRun) command(t *testing.T, keepStdin bool) *Command {
	t.Helper()
	dir := t.TempDir()
	bin := fakecli.Install(t, dir, "claude", fakecli.Spec{KeepStdin: keepStdin, Stdout: []string{
		`{"type":"result","subtype":"success","is_error":false,"session_id":"s","result":"ARGS={{args}} SETTINGS={{read:--settings}} MCP={{read:--mcp-config}}","num_turns":1}`,
	}})
	return &Command{Bin: bin, BaseEnv: []string{"PATH=" + dir}}
}

// leftBehind fails if the run left anything in its scratch directory.
func (r *stagedRun) leftBehind(t *testing.T, what string) {
	t.Helper()
	entries, err := os.ReadDir(r.scratch)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Fatalf("%s left %v behind", what, names)
	}
}

// A run under limits hands the CLI its settings by the path of a private
// copy: the command line names the file and never holds the document, the
// CLI reads the vetted document from it, and the copy is gone once the run
// has ended.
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
	want := filepath.Join(r.scratch, "rota-config-")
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

	// Staged, then refused: an inline MCP server after the settings, and a
	// model nobody knows, which is resolved after every path.
	inlineMCP := r.spec(t)
	inlineMCP.MCPConfig = []json.RawMessage{json.RawMessage(`{"mcpServers":{}}`)}
	badModel := r.spec(t)
	badModel.Model = "no-such-model"
	for name, spec := range map[string]Spec{"an inline mcp server": inlineMCP, "an unknown model": badModel} {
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
