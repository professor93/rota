package tui

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/professor93/rota/internal/claudecode"
	"github.com/professor93/rota/internal/fakecli"
	rota "github.com/professor93/rota/lib"
)

// TestMain doubles as the fake vendor CLIs a test installs with
// fakecli.Install, and keeps every test here away from the person running
// them: their keychain, their Claude Code daemon, their providers, their
// home and whatever a CLI would find on their PATH.
func TestMain(m *testing.M) {
	fakecli.Maybe()
	mainNarrow()
	// No keychain and no Claude Code daemon of anybody's is reached from
	// here, nor from a run the in-process API starts.
	claudecode.StandIn()
	// No provider call a test did not stand in for reaches the real one:
	// every endpoint of every provider, whatever account a test makes.
	const u = claudecode.Unreachable
	rota.ClaudeEndpoints.Authorize, rota.ClaudeEndpoints.Token, rota.ClaudeEndpoints.Profile, rota.ClaudeEndpoints.Usage = u, u, u, u
	rota.ClaudeModelsEndpoint = u
	rota.CodexEndpoints.Authorize, rota.CodexEndpoints.Token = u, u
	// Only a fake a test installs is ever found: PATH starts empty, and a
	// test that installs one puts its directory first.
	bin, err := os.MkdirTemp("", "rota-tui-path")
	if err != nil {
		panic(err)
	}
	os.Setenv("PATH", bin)
	// Nor does anything here reach the person's own home: ~/.claude is what
	// rota falls back to when CLAUDE_CONFIG_DIR names an account's home, and
	// a test that fell back would read a stranger's files.
	person, err := os.MkdirTemp("", "rota-person")
	if err != nil {
		panic(err)
	}
	// Whose Claude Code directory is the person's is read from variables a
	// rota that launched this one would have set; a test answers from its
	// own environment alone.
	os.Unsetenv("ROTA_CLAUDE_HOME")
	os.Unsetenv("ROTA_ACCOUNT_ID")
	os.Setenv("HOME", person)
	os.Setenv("USERPROFILE", person)
	// Nor the person's Anthropic profiles: a claude launch looks for the
	// active one by these two before it looks in the home.
	os.Unsetenv("ANTHROPIC_CONFIG_DIR")
	os.Unsetenv("XDG_CONFIG_HOME")
	dir, err := os.MkdirTemp("", "rota-claude")
	if err != nil {
		panic(err)
	}
	os.Setenv("CLAUDE_CONFIG_DIR", dir)
	code := m.Run()
	// Every test that runs a program closes its In (programCloses), and so
	// leaves no input reader behind: one left is a test that does not.
	if n := programReadersLeft(5 * time.Second); n > 0 && code == 0 {
		fmt.Fprintf(os.Stderr, "%d Bubble Tea input readers outlive the tests: a test gives Run an In it never closes; programCloses closes it\n", n)
		code = 1
	}
	os.RemoveAll(dir)
	os.RemoveAll(person)
	os.RemoveAll(bin)
	os.Exit(code)
}

// mainNarrow starts this test binary again, measuring ambiguous characters
// (…, ·, ●, ↑) as one column, when it was started measuring them as two: the
// goldens are drawn narrow, and x/ansi reads RUNEWIDTH_EASTASIAN once, as
// the binary starts, so only a new process measures otherwise. So a run is
// the same in a terminal that draws them wide, or a CJK locale, as anywhere
// else. The wide mode is the *BothEastAsianModes tests': their child runs
// name the mode they were asked for in textModeVar, and are left in it.
func mainNarrow() {
	if os.Getenv(textModeVar) != "" || !textEastAsian() {
		return
	}
	if os.Getenv("RUNEWIDTH_EASTASIAN") == "0" {
		panic("RUNEWIDTH_EASTASIAN=0 and … is still two columns")
	}
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "RUNEWIDTH_EASTASIAN=") {
			env = append(env, kv)
		}
	}
	// 0, not unset: go-runewidth's own measure would take the locale's word.
	env = append(env, "RUNEWIDTH_EASTASIAN=0")
	// In place where the system can, so what stops this run stops that one,
	// and its output and exit are this run's.
	_ = syscall.Exec(exe, os.Args, env)
	// Windows cannot: there it is a child with this run's input and output,
	// and its exit is this run's.
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			os.Exit(max(exit.ExitCode(), 1))
		}
		panic(err)
	}
	os.Exit(0)
}

// textChild runs the tests matching pattern again in a child of this
// binary in mode, "wide" (RUNEWIDTH_EASTASIAN=1), or "" for a run that
// mainNarrow pins as it would any other, with extra beside its
// environment, and returns what it wrote. The child is started
// by its own path, with PATH still the empty directory TestMain made, so it
// finds no CLI.
func textChild(t *testing.T, mode, pattern string, extra ...string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "RUNEWIDTH_EASTASIAN=") && !strings.HasPrefix(kv, textModeVar+"=") {
			env = append(env, kv)
		}
	}
	if mode != "" {
		env = append(env, textModeVar+"="+mode)
	}
	if mode == "wide" {
		env = append(env, "RUNEWIDTH_EASTASIAN=1")
	}
	cmd := exec.Command(exe, "-test.run", pattern, "-test.count=1", "-test.v", "-test.timeout=10m")
	cmd.Env = append(env, extra...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the %s run failed: %v\n%s", cmp.Or(mode, "pinned"), err, out)
	}
	return string(out)
}

// TestARunMeasuresNarrow: a run no *BothEastAsianModes test started measures
// ambiguous characters as one column, which the goldens are drawn in.
func TestARunMeasuresNarrow(t *testing.T) {
	if os.Getenv(textModeVar) == "" && textEastAsian() {
		t.Fatal("this run measures … as two columns, and the goldens are drawn with it one")
	}
}

// TestAWideTerminalRunsTheGoldensNarrow: a run started where ambiguous
// characters are wide, RUNEWIDTH_EASTASIAN=1 in a Japanese locale, measures
// them narrow all the same (mainNarrow), and its goldens hold.
func TestAWideTerminalRunsTheGoldensNarrow(t *testing.T) {
	if os.Getenv(textModeVar) != "" {
		t.Skip("a child run")
	}
	out := textChild(t, "", "^(TestARunMeasuresNarrow|TestAskAt80x24|TestTheChromeAt80x24)$",
		"RUNEWIDTH_EASTASIAN=1", "LANG=ja_JP.UTF-8", "LC_ALL=ja_JP.UTF-8")
	for _, name := range []string{"TestARunMeasuresNarrow", "TestAskAt80x24", "TestTheChromeAt80x24"} {
		if !strings.Contains(out, "--- PASS: "+name) {
			t.Errorf("the run did not pass %s:\n%s", name, out)
		}
	}
}

// TestTheScreensInBothEastAsianModes draws the whole screens and the views
// of the golden tests again where ambiguous characters are wide, and holds
// each line to the terminal's width there: … · ● ○ ↑ ↓ ⇧ ─ are two columns
// in such a terminal, and no line may wrap.
func TestTheScreensInBothEastAsianModes(t *testing.T) {
	if os.Getenv(textModeVar) != "" {
		t.Skip("a child run")
	}
	tests := []string{"TestTextModeIsTheOneAsked", "TestAskAt80x24", "TestTheChromeAt80x24",
		"TestTheConversationNoteIsWholeAtTheFloor", "TestTheMovePickerAt80x24", "TestTheListAtThreeSizes",
		"TestTheFlowAt80x24", "TestTheFormAt80x24", "TestStoreGoldenAccountsAtThreeSizes",
		"TestStoreGoldenTheFlowAt80x24", "TestStoreGoldenAskAt80x24", "TestStoreGoldenStyledAccounts",
		"TestStoreGoldenSessionsAtThreeSizes", "TestStoreGoldenServicesAt80x24"}
	out := textChild(t, "wide", "^("+strings.Join(tests, "|")+")$")
	for _, name := range tests {
		if !strings.Contains(out, "--- PASS: "+name) {
			t.Errorf("the wide run did not pass %s:\n%s", name, out)
		}
	}
}
