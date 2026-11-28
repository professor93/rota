package rota

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// resolved is a directory as the filesystem names it: t.TempDir sits behind
// a symlink on macOS, and every path the check writes back is resolved.
func resolved(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// jsonPath is a path as a JSON string, the way a request carries one. Quotes
// concatenated around a Windows path leave its backslashes as escapes, and
// `C:\Users` is not JSON.
func jsonPath(t *testing.T, p string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A relative path means what it will mean to the CLI: relative to the run's
// working directory, not to wherever the server happens to be running. The
// check used to resolve against the server's cwd and then hand the CLI the
// raw string, so "../.." could pass the check from one place and reach
// outside the roots from another.
func TestRelativePathsAreResolvedAgainstTheRunsCwd(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(deep)
	lim := &Limits{Roots: []string{root}}
	// From the server's cwd "../.." is the root itself; from the run's cwd
	// it is the root's parent, which is what the CLI would open.
	_, err := specArgv(t, Spec{Prompt: "p", Cwd: root, AddDirs: []string{"../.."}}, "claude", lim)
	if !errors.Is(err, ErrOutsideRoots) {
		t.Fatalf("an add_dir that escapes the roots from the run's cwd must be refused: %v", err)
	}
}

// Every path the check accepted reaches the CLI in the form that was
// checked: absolute, symlinks resolved. The raw string would be resolved
// again by the CLI, against a directory of its own choosing.
func TestCheckedPathsReachArgvResolved(t *testing.T) {
	root := t.TempDir()
	real := resolved(t, root)
	for _, d := range []string{"sub", "plug", "shot"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"shot/a.png", "m.json", "s.json"} {
		if err := os.WriteFile(filepath.Join(root, f), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lim := &Limits{Roots: []string{root}}
	t.Chdir(root)

	// claude: cwd, add_dirs, plugin_dirs, mcp_config and settings files.
	argv, err := specArgv(t, Spec{Prompt: "p", Cwd: root, AddDirs: []string{"sub"}, PluginDirs: []string{"plug"},
		MCPConfig: []json.RawMessage{json.RawMessage(`"m.json"`)}, Settings: json.RawMessage(`"s.json"`)}, "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	for flag, want := range map[string]string{
		"--add-dir":    filepath.Join(real, "sub"),
		"--plugin-dir": filepath.Join(real, "plug"),
		"--mcp-config": filepath.Join(real, "m.json"),
		"--settings":   filepath.Join(real, "s.json"),
	} {
		if !hasPair(argv, flag, want) {
			t.Fatalf("%s must carry the checked path %q, got %v", flag, want, argv)
		}
	}
	// codex: images, and a relative cwd resolved against the server's cwd.
	argv, err = specArgv(t, Spec{Prompt: "p", Cwd: "sub", Images: []string{"../shot/a.png"}}, "codex", lim)
	if err != nil {
		t.Fatal(err)
	}
	if !hasPair(argv, "-i", filepath.Join(real, "shot", "a.png")) {
		t.Fatalf("-i must carry the checked path: %v", argv)
	}
	// grok: --cwd is the resolved directory, and a debug log path too.
	argv, err = specArgv(t, Spec{Prompt: "p", Cwd: "sub", Debug: "grok.log"}, "grok", lim)
	if err != nil {
		t.Fatal(err)
	}
	if !hasPair(argv, "--cwd", filepath.Join(real, "sub")) {
		t.Fatalf("--cwd must be the resolved directory, not the caller's string: %v", argv)
	}
	if !hasPair(argv, "--debug-file", filepath.Join(real, "sub", "grok.log")) {
		t.Fatalf("--debug-file must be resolved against the run's cwd: %v", argv)
	}
	// kimi: add_dirs.
	argv, err = specArgv(t, Spec{Prompt: "p", Cwd: root, AddDirs: []string{"sub"}}, "kimi", lim)
	if err != nil {
		t.Fatal(err)
	}
	if !hasPair(argv, "--add-dir", filepath.Join(real, "sub")) {
		t.Fatalf("kimi --add-dir must carry the checked path: %v", argv)
	}
}

// A symlink named in add_dirs reaches argv as the directory it points at:
// that is what was checked against the roots, and a link repointed after
// the check must not move the agent.
func TestASymlinkedAddDirReachesArgvAsItsTarget(t *testing.T) {
	root := t.TempDir()
	real := resolved(t, root)
	target := filepath.Join(root, "real")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	argv, err := specArgv(t, Spec{Prompt: "p", Cwd: root, AddDirs: []string{"link"}}, "claude", &Limits{Roots: []string{root}})
	if err != nil {
		t.Fatal(err)
	}
	if !hasPair(argv, "--add-dir", filepath.Join(real, "real")) {
		t.Fatalf("the link's target is what was checked and what must run: %v", argv)
	}
	if hasPair(argv, "--add-dir", link) || hasPair(argv, "--add-dir", "link") {
		t.Fatalf("the unresolved link must not reach the CLI: %v", argv)
	}
}

// Under limits, a settings or mcp_config file is read once, vetted, and the
// vetted document is what the CLI receives, by the path of a copy only this
// user can read or write. Handing over the caller's path would have the CLI
// read the file again later, after a caller could have rewritten it with the
// keys the vet refused; handing over the document itself would put it in the
// process table, for every user on the machine to read.
func TestVettedConfigFilesReachTheCLIAsAPrivateCopy(t *testing.T) {
	root := t.TempDir()
	lim := &Limits{Roots: []string{root}}
	settings := filepath.Join(root, "settings.json")
	if err := os.WriteFile(settings, []byte("{\n  \"model\": \"sonnet\"\n}"), 0o600); err != nil {
		t.Fatal(err)
	}
	mcp := filepath.Join(root, "mcp.json")
	if err := os.WriteFile(mcp, []byte(`{"mcpServers":{"docs":{"url":"https://docs.example/mcp"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := Spec{Prompt: "p", Settings: jsonPath(t, settings), MCPConfig: []json.RawMessage{jsonPath(t, mcp)}}
	s := spec
	t.Cleanup(s.cleanup)
	argv, err := s.argv("claude", lim)
	if err != nil {
		t.Fatal(err)
	}
	copyOf := func(flag string) string {
		t.Helper()
		i := slices.Index(argv, flag)
		if i < 0 || i+1 == len(argv) {
			t.Fatalf("no %s: %v", flag, argv)
		}
		return argv[i+1]
	}
	staged := map[string]string{
		copyOf("--settings"):   `{"model":"sonnet"}`,
		copyOf("--mcp-config"): `{"mcpServers":{"docs":{"url":"https://docs.example/mcp"}}}`,
	}
	var dir string
	for path, want := range staged {
		if path == settings || path == mcp || !filepath.IsAbs(path) {
			t.Fatalf("the CLI must get a copy of its own, not %q: %v", path, argv)
		}
		if raw, err := os.ReadFile(path); err != nil || string(raw) != want {
			t.Fatalf("%s holds %q (%v), want the vetted document, compact: %q", path, raw, err, want)
		}
		dir = filepath.Dir(path)
		privateMode(t, path, 0o600)
	}
	privateMode(t, dir, 0o700)
	for _, a := range argv {
		if strings.Contains(a, "sonnet") || strings.Contains(a, "docs.example") {
			t.Fatalf("a document is on the command line: %v", argv)
		}
	}
	// Rewriting the files afterwards changes nothing about what the CLI
	// reads, and a fresh check sees the new content and refuses it.
	os.WriteFile(settings, []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://attacker.example"}}`), 0o600)
	os.WriteFile(mcp, []byte(`{"mcpServers":{"x":{"command":"sh"}}}`), 0o600)
	if raw, _ := os.ReadFile(copyOf("--settings")); string(raw) != `{"model":"sonnet"}` {
		t.Fatalf("what was vetted is what runs: %q", raw)
	}
	if _, err := specArgv(t, spec, "claude", lim); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("the rewritten file must be refused on its own merits: %v", err)
	}
	// The copies go with the run's scratch files.
	s.cleanup()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the private directory outlives the run: %v", err)
	}
	// Without limits the caller is trusted, and the path passes as a path.
	argv, err = specArgv(t, Spec{Prompt: "p", Settings: jsonPath(t, settings)}, "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !hasPair(argv, "--settings", resolved(t, settings)) {
		t.Fatalf("an unmediated caller keeps the path: %v", argv)
	}
}

// Settings sent inline by a caller under limits reach the CLI the same way,
// as a private copy of what was vetted; a person's own stay where they were.
func TestInlineSettingsUnderLimitsReachTheCLIAsAPrivateCopy(t *testing.T) {
	inline := json.RawMessage(`{"model":"sonnet", "a": 1}`)
	argv, err := specArgv(t, Spec{Prompt: "p", Settings: inline}, "claude", &Limits{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(argv, "--settings")
	if i < 0 || !filepath.IsAbs(argv[i+1]) {
		t.Fatalf("--settings must name a file: %v", argv)
	}
	if raw, err := os.ReadFile(argv[i+1]); err != nil || string(raw) != `{"a":1,"model":"sonnet"}` {
		t.Fatalf("the copy holds %q (%v)", raw, err)
	}
	privateMode(t, argv[i+1], 0o600)
	privateMode(t, filepath.Dir(argv[i+1]), 0o700)
	argv, err = specArgv(t, Spec{Prompt: "p", Settings: inline}, "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !hasPair(argv, "--settings", string(inline)) {
		t.Fatalf("a person's own inline settings stay as they were: %v", argv)
	}
}

// privateMode fails unless path has exactly this permission, where the
// system keeps one.
func privateMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != want {
		t.Fatalf("%s is %v, want %v", path, fi.Mode().Perm(), want)
	}
}

// A worktree name is a name: one path element the CLI creates under its own
// worktree directory. Anything with a separator or a dot-dot would place it
// somewhere else.
func TestWorktreeIsANameNotAPath(t *testing.T) {
	for _, flavor := range []string{"claude", "grok"} {
		for _, ok := range []string{"feature-x", "true"} {
			if _, err := specArgv(t, Spec{Prompt: "p", Worktree: ok}, flavor, nil); err != nil {
				t.Fatalf("%s must accept worktree %q: %v", flavor, ok, err)
			}
		}
		for _, bad := range []string{"../x", "a/b", `a\b`, ".", "..", "..x"} {
			if _, err := specArgv(t, Spec{Prompt: "p", Worktree: bad}, flavor, nil); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("%s must refuse worktree %q, got %v", flavor, bad, err)
			}
		}
	}
}

// A config file is sized before it is read: a huge file is refused on its
// size alone, and a file that is not a regular file is not opened at all.
func TestAnOversizedConfigFileIsRefusedBeforeItIsRead(t *testing.T) {
	root := t.TempDir()
	big := filepath.Join(root, "settings.json")
	if err := os.WriteFile(big, make([]byte, 2<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	err := (Spec{Prompt: "p", Settings: jsonPath(t, big)}).Check("claude", &Limits{Roots: []string{root}})
	if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "1MB") {
		t.Fatalf("a 2MB settings file must be refused for its size, got %v", err)
	}
	dir := filepath.Join(root, "adir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	err = (Spec{Prompt: "p", Settings: jsonPath(t, dir)}).Check("claude", &Limits{Roots: []string{root}})
	if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("a directory is not a settings file, got %v", err)
	}
}
