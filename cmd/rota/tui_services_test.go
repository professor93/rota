package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/professor93/rota/api"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/notify"
	"github.com/professor93/rota/internal/fakecli"
	"github.com/professor93/rota/internal/holdwire"
)

// tuiServicesStore is a store of the test's own, with nothing in it yet:
// its directory and its terminals directory.
func tuiServicesStore(t *testing.T) (home, terminals string) {
	t.Helper()
	home = t.TempDir()
	terminals = filepath.Join(home, "terminals")
	if err := os.MkdirAll(terminals, 0o700); err != nil {
		t.Fatal(err)
	}
	return home, terminals
}

// tuiServicesConfig writes body as the store's server.toml, its owner's
// alone as the loader insists.
func tuiServicesConfig(t *testing.T, home, body string) string {
	t.Helper()
	path := filepath.Join(home, api.ConfigName)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// With no daemon, the state is still where everything is: the store, its
// control socket, the log and the config, and the sessions the records say.
func TestNoDaemonStillSaysWhereEverythingIs(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	s := serviceState(tuiServicesOptions{Home: home, Terminals: terminals, Host: "box", Local: true})
	if s.Running || s.PID != 0 || s.HTTP != "" || s.SSH != "" || s.Err != "" {
		t.Fatalf("no daemon read as %+v", s)
	}
	if s.Store != home || s.Ctl != holdwire.CtlSock(terminals) {
		t.Fatalf("store %q, control socket %q", s.Store, s.Ctl)
	}
	if s.Log != filepath.Join(home, "daemon.log") || s.Config != filepath.Join(home, "server.toml") {
		t.Fatalf("log %q, config %q", s.Log, s.Config)
	}
	if s.Unit != unitPath(home) || s.Installed {
		t.Fatalf("unit %q installed %v; want %q not installed", s.Unit, s.Installed, unitPath(home))
	}
	if !s.Local || s.Host != "box" || s.Live != 0 || s.Stopped != 0 || len(s.Sinks) != 0 {
		t.Fatalf("no daemon read as %+v", s)
	}
}

// A server.toml that does not parse is said, cleaned to one line, and
// everything else is still filled in: the log falls back to the store's.
func TestABrokenServerTomlIsSaidAndTheRestShown(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesConfig(t, home, "[server\nlisten = \"\x1b[2J\"\n")
	s := serviceState(tuiServicesOptions{Home: home, Terminals: terminals, Local: true})
	if s.Err == "" {
		t.Fatal("a broken server.toml said nothing")
	}
	if strings.ContainsAny(s.Err, "\n\x1b") {
		t.Fatalf("the error was not cleaned: %q", s.Err)
	}
	if s.Store != home || s.Ctl == "" || s.Log != filepath.Join(home, "daemon.log") || s.Config != filepath.Join(home, "server.toml") {
		t.Fatalf("the rest was not shown: %+v", s)
	}
	if s.Unit != unitPath(home) {
		t.Fatalf("unit %q", s.Unit)
	}
}

// tuiServicesLogLine is one line of the daemon's log, as its text handler
// writes it, at the time given.
func tuiServicesLogLine(at time.Time, msg string, kv ...string) string {
	line := fmt.Sprintf("time=%s level=INFO msg=%q pid=4123", at.Format("2006-01-02T15:04:05.000Z07:00"), msg)
	for i := 0; i+1 < len(kv); i += 2 {
		line += " " + kv[i] + "=" + kv[i+1]
	}
	return line + "\n"
}

// The audit tail reads only the end of a long log: a line at its start is
// not among what it gives, which is the newest twenty audit lines, oldest
// first, each its message and its own keys, and lines about other things are
// skipped.
func TestTheAuditTailReadsOnlyTheEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.log")
	at := time.Date(2026, 11, 10, 20, 17, 0, 0, time.UTC)
	var b strings.Builder
	b.WriteString(tuiServicesLogLine(at, "invite made", "by", "first"))
	filler := tuiServicesLogLine(at, "refreshed", "account", "1")
	for b.Len() < 5<<20 {
		b.WriteString(filler)
	}
	for i := range 30 {
		b.WriteString(tuiServicesLogLine(at.Add(time.Duration(i)*time.Minute), "terminal killed", "terminal", fmt.Sprintf("t%02d", i), "by", "owner", "pid", "99"))
		b.WriteString(filler)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got := auditTail(path, 20)
	if len(got) != 20 {
		t.Fatalf("%d lines: %+v", len(got), got)
	}
	for i, l := range got {
		want := fmt.Sprintf("terminal killed terminal=t%02d by=owner pid=99", i+10)
		if l.Text != want {
			t.Fatalf("line %d is %q, want %q", i, l.Text, want)
		}
		if !l.At.Equal(at.Add(time.Duration(i+10) * time.Minute)) {
			t.Fatalf("line %d at %v", i, l.At)
		}
	}
	// Asked for more than the end holds, it still never reaches the start.
	all := auditTail(path, 100)
	if len(all) != 30 {
		t.Fatalf("asked for 100, %d lines", len(all))
	}
	for _, l := range all {
		if strings.Contains(l.Text, "first") {
			t.Fatalf("the log's first line was read: %q", l.Text)
		}
	}
	if auditTail(filepath.Join(t.TempDir(), "none.log"), 20) != nil {
		t.Fatal("a log that is not there gave lines")
	}
}

// The line the read begins inside is dropped, even when what is left of it
// would read as an audit line of its own: here the read begins at "me=" of
// an audit line's "time=", and every line given has its time.
func TestTheAuditTailDropsTheLineItBeginsInside(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.log")
	at := time.Date(2026, 11, 10, 20, 17, 0, 0, time.UTC)
	line := tuiServicesLogLine(at, "terminal killed", "terminal", "t01", "by", "owner")
	var body string
	for pad := 0; pad < 2*len(line); pad++ {
		var b strings.Builder
		b.WriteString(tuiServicesLogLine(at, "refreshed", "account", "1"))
		for b.Len() < tuiServicesAuditBytes+4*len(line) {
			b.WriteString(line)
		}
		b.WriteString(tuiServicesLogLine(at, "terminal killed", "terminal", "last", "pad", strings.Repeat("x", pad+1)))
		s := b.String()
		cut := len(s) - tuiServicesAuditBytes
		if s[cut-3] == '\n' && strings.HasPrefix(s[cut-2:], "time=") {
			body = s
			break
		}
	}
	if body == "" {
		t.Fatal("no padding put the read at a line's \"me=\"")
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := auditTail(path, 10000)
	if len(got) == 0 {
		t.Fatal("no lines")
	}
	for _, l := range got {
		if l.At.IsZero() {
			t.Fatalf("a line read from its middle was given: %q", l.Text)
		}
	}
}

// Each audit line is cleaned: a quoted value keeps its quotes, a control
// character in a message is a space, and only the five kinds are kept.
func TestTheAuditTailKeepsTheFiveKindsCleaned(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.log")
	at := time.Date(2026, 11, 10, 20, 17, 0, 0, time.UTC)
	body := tuiServicesLogLine(at, "signed in", "name", `"a b"`, "role", "control") +
		tuiServicesLogLine(at, "keyboard taken\x1b[2J", "terminal", "t1") +
		tuiServicesLogLine(at, "remote control turned on", "account", "2") +
		tuiServicesLogLine(at, "invite used", "name", "invite-abcdef") +
		tuiServicesLogLine(at, "terminals swept") +
		tuiServicesLogLine(at, "refreshed", "account", "1") +
		"not a log line at all\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, l := range auditTail(path, 20) {
		texts = append(texts, l.Text)
	}
	want := []string{
		`signed in name="a b" role=control`,
		"keyboard taken terminal=t1",
		"remote control turned on account=2",
		"invite used name=invite-abcdef",
	}
	if !slices.Equal(texts, want) {
		t.Fatalf("got %q\nwant %q", texts, want)
	}
}

// The sinks come from the config while no daemon runs: each one off.
func TestSinksComeFromTheConfigWithNoDaemon(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesConfig(t, home, "[[events.sink]]\ntype = \"webhook\"\nurl = \"http://127.0.0.1:1/hook/XYZSECRET\"\n")
	s := serviceState(tuiServicesOptions{Home: home, Terminals: terminals, Local: true})
	if len(s.Sinks) != 1 {
		t.Fatalf("sinks %+v", s.Sinks)
	}
	k := s.Sinks[0]
	if k.Name != "webhook" || k.Type != "webhook" || k.State != "off" || k.Target != "http://127.0.0.1:1" {
		t.Fatalf("sink %+v", k)
	}
	if strings.Contains(fmt.Sprint(s), "XYZSECRET") {
		t.Fatal("the webhook's secret path was shown")
	}
}

// Act runs `rota serve <act>` with nothing on its standard input, and says
// the last line it printed; a failing run is an error in that line.
func TestActRunsServeWithNoStdin(t *testing.T) {
	dir := t.TempDir()
	stdin := filepath.Join(dir, "stdin")
	fake := fakecli.Install(t, dir, "rota-fake", fakecli.Spec{
		Stdout:  []string{"ARGS={{args}}", "rota daemon stopped (pid 4123)\x1b[2J", ""},
		StdinTo: stdin,
	})
	var argv []string
	home, terminals := tuiServicesStore(t)
	// Run hands it an answer on its input, which Act must take away.
	svc := newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: true,
		Run: func(args ...string) *exec.Cmd {
			argv = args
			cmd := exec.Command(fake, args...)
			cmd.Stdin = strings.NewReader("y\n")
			return cmd
		}})
	said, err := svc.Act(context.Background(), "stop")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(argv, []string{"serve", "stop"}) {
		t.Fatalf("argv %q", argv)
	}
	if said != "rota daemon stopped (pid 4123)" {
		t.Fatalf("said %q", said)
	}
	raw, err := os.ReadFile(stdin)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 0 {
		t.Fatalf("stdin was %q", raw)
	}

	failing := fakecli.Install(t, dir, "rota-fails", fakecli.Spec{Stderr: []string{"error: no rota daemon is running"}, Exit: 1})
	svc = newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: true,
		Run: func(args ...string) *exec.Cmd { return exec.Command(failing, args...) }})
	if _, err := svc.Act(context.Background(), "stop"); err == nil || err.Error() != "error: no rota daemon is running" {
		t.Fatalf("a failing stop: %v", err)
	}
	slow := fakecli.Install(t, dir, "rota-slow", fakecli.Spec{Sleep: "30s", Stdout: []string{"late"}})
	svc = newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: true,
		Run: func(args ...string) *exec.Cmd { return exec.Command(slow, args...) }})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	if _, err := svc.Act(ctx, "start"); err == nil || time.Since(began) > 10*time.Second {
		t.Fatalf("a run past its context: %v after %v", err, time.Since(began))
	}
	for _, act := range []string{"", "stop --all", "status", "hold"} {
		if _, err := svc.Act(context.Background(), act); err == nil {
			t.Fatalf("Act(%q) ran", act)
		}
	}
}

// Over SSH nothing is run, edited or read from the audit log: each says
// where to run it instead.
func TestOverSSHThereIsNoActEditOrAudit(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	log := filepath.Join(home, "daemon.log")
	at := time.Date(2026, 11, 10, 20, 17, 0, 0, time.UTC)
	if err := os.WriteFile(log, []byte(tuiServicesLogLine(at, "invite made", "by", "owner")), 0o600); err != nil {
		t.Fatal(err)
	}
	ran := false
	o := tuiServicesOptions{Home: home, Terminals: terminals, Host: "box", Local: false,
		Run: func(args ...string) *exec.Cmd { ran = true; return exec.Command(os.DevNull) }}
	svc := newTUIServices(o)
	for _, act := range []string{"start", "stop", "install", "uninstall"} {
		_, err := svc.Act(context.Background(), act)
		if err == nil || err.Error() != "on box: rota serve "+act {
			t.Fatalf("Act(%s) over SSH: %v", act, err)
		}
	}
	if ran {
		t.Fatal("a command was run over SSH")
	}
	nameless := newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: false})
	if _, err := nameless.Act(context.Background(), "stop"); err == nil || err.Error() != "on the daemon's machine: rota serve stop" {
		t.Fatalf("with no host name: %v", err)
	}
	if svc.Edit() != nil {
		t.Fatal("an editor was offered over SSH")
	}
	s, err := svc.Service(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Audit != nil || s.Local || s.Host != "box" {
		t.Fatalf("over SSH: %+v", s)
	}
	o.Local = true
	if s := serviceState(o); len(s.Audit) != 1 || s.Audit[0].Text != "invite made by=owner" {
		t.Fatalf("locally the audit is %+v", s.Audit)
	}
}

// The editor is $VISUAL, else $EDITOR, else vi, split on spaces, with the
// file as one more argument.
func TestTheEditorComesFromVisualThenEditor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.toml")
	cases := []struct {
		env  []string
		want []string
	}{
		{[]string{"VISUAL=code -w", "EDITOR=nano"}, []string{"code", "-w", path}},
		{[]string{"VISUAL=", "EDITOR=nano  -l"}, []string{"nano", "-l", path}},
		{[]string{"PATH=/nowhere"}, []string{"vi", path}},
		{nil, []string{"vi", path}},
	}
	for _, c := range cases {
		cmd := editorCmd(path, c.env)
		if !slices.Equal(cmd.Args, c.want) {
			t.Fatalf("%q gives %q, want %q", c.env, cmd.Args, c.want)
		}
	}
	home, terminals := tuiServicesStore(t)
	svc := newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: true, Env: []string{"EDITOR=ed"}})
	cmd := svc.Edit()
	if cmd == nil || !slices.Equal(cmd.Args, []string{"ed", filepath.Join(home, "server.toml")}) {
		t.Fatalf("Edit is %v", cmd)
	}
}

// An invite's link is the address a phone reaches: [events] link when set,
// else the daemon's HTTP address with this machine's name for an address on
// every interface, and https with [tls]. No HTTP is no invite.
func TestInviteLinksTheAddressAPhoneReaches(t *testing.T) {
	plain := api.DefaultConfig()
	linked := api.DefaultConfig()
	linked.Events.Link = "https://box.tail1234.ts.net:8787/"
	tlsOn := api.DefaultConfig()
	tlsOn.TLS.Cert, tlsOn.TLS.Key = "/c.pem", "/k.pem"
	cases := []struct {
		name string
		cfg  *api.Config
		d    *holdwire.Daemon
		want string
		ok   bool
	}{
		{"link wins", linked, &holdwire.Daemon{HTTP: "0.0.0.0:8787"}, "https://box.tail1234.ts.net:8787", true},
		{"any v4", plain, &holdwire.Daemon{HTTP: "0.0.0.0:8787"}, "http://box:8787", true},
		{"any v6", plain, &holdwire.Daemon{HTTP: "[::]:8787"}, "http://box:8787", true},
		{"own address", plain, &holdwire.Daemon{HTTP: "192.168.1.5:8787"}, "http://192.168.1.5:8787", true},
		{"tls", tlsOn, &holdwire.Daemon{HTTP: "0.0.0.0:8443"}, "https://box:8443", true},
		{"no config", nil, &holdwire.Daemon{HTTP: "127.0.0.1:8787"}, "http://127.0.0.1:8787", true},
		{"no http", plain, &holdwire.Daemon{}, "", false},
		{"no http, linked", linked, &holdwire.Daemon{}, "", false},
		{"no daemon", linked, nil, "", false},
	}
	for _, c := range cases {
		got, ok := inviteBase(c.cfg, c.d, "box")
		if got != c.want || ok != c.ok {
			t.Fatalf("%s: %q %v, want %q %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

// With no daemon, an invite and a sink test are refused in words, and
// nothing is dialled.
func TestNoDaemonNoInviteOrTest(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	dialled := false
	svc := newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: true,
		Dial: func() (*rotaclient.Client, error) { dialled = true; return nil, rotaclient.ErrNoDaemon }})
	_, err := svc.Invite(context.Background(), 10*time.Minute)
	if err == nil || err.Error() != "the rota daemon serves no web page; [server] listen in server.toml gives it one" {
		t.Fatalf("invite with no daemon: %v", err)
	}
	if dialled {
		t.Fatal("an invite with no web page dialled the daemon")
	}
	if _, err := svc.TestSink(context.Background(), ""); !errors.Is(err, rotaclient.ErrNoDaemon) {
		t.Fatalf("a sink test with no daemon: %v", err)
	}
	if dialled {
		t.Fatal("a sink test with no daemon dialled the daemon")
	}
}

// What the backend says is cleaned whole: a control sequence goes with its
// parameters, so nothing of it stands before a word that follows.
func TestCleaningTakesASequenceOutWhole(t *testing.T) {
	cases := map[string]string{
		"a\x1b[1mb":            "a b",
		"a\x1b[38;5;196mb":     "a b",
		"a\x1b]0;title\x07b":   "a b",
		"a\x1b]8;;u\x1b\\b":    "a b",
		"a\x1bcb":              "a b",
		"a\u009b2Jb":           "a b",
		"a\nb\tc\rd":           "a b c d",
		"a\xffb":               "a b",
		"a\u200bb":             "a b",
		"plain words, é and ü": "plain words, é and ü",
		"ends\x1b":             "ends ",
		"a\x1b(Bb":             "a b",
		"a\x1b%Gb":             "a b",
		"a\x9b1mb":             "a b",
		"a\x1b\x1b[1mb":        "a  b",
		"a\u200db\u200cc":      "a\u200db\u200cc",
	}
	for in, want := range cases {
		if got := tuiServicesClean(in); got != want {
			t.Errorf("%q cleaned to %q, want %q", in, got, want)
		}
	}
}

// A key slog wrote right after a control character in a value is a word of
// its own once read, and is taken out: in none of the shapes a value can
// carry one does any of the key survive.
func TestTheAuditTailLeavesNoKey(t *testing.T) {
	const key = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	path := filepath.Join(t.TempDir(), "daemon.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(f, nil)).With("pid", os.Getpid())
	log.Info("signed in", "name", key, "role", "control")
	log.Info("terminal shared", "label", "my "+key+" label")
	log.Info("terminal shared", "label", "line1\n"+key)
	log.Info("terminal shared", "label", "x\t"+key)
	log.Info("terminal attached", "name", "\x1b[1m"+key, "role", "watch")
	log.Info("terminal attached", "name", "\x1b[2J "+key, "role", "watch")
	log.Info("terminal attached", "name", "a\r"+key+" b", "role", "watch")
	log.Info("terminal shared", "label", "\x1b(B"+key)
	log.Info("terminal shared", "label", "\x9b1m"+key)
	log.Info("terminal shared", "label", "\x1b%G"+key)
	log.Info("terminal shared", "label", "\u200d"+key)
	log.Info("terminal shared", "label", "x\u200c"+key)
	log.Info("terminal shared", "label", "\x1b("+key)
	log.Info("terminal shared", "label", "\x1b\x1b[1m"+key)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got := auditTail(path, 20)
	if len(got) != 14 {
		t.Fatalf("%d lines: %+v", len(got), got)
	}
	for _, l := range got {
		if tuiServicesKeyLeft(l.Text) || !strings.Contains(l.Text, "ant-[not repeated]") {
			t.Errorf("the key survived: %q", l.Text)
		}
		if strings.ContainsAny(l.Text, "\x1b\n\t\r") || strings.Contains(l.Text, `\`) {
			t.Errorf("a control character or an escape is left: %q", l.Text)
		}
	}
}

// tuiServicesKeyLeft says whether any of a key is left in s: 16 of its
// characters, or a run of 20 key characters after ant-.
func tuiServicesKeyLeft(s string) bool {
	return strings.Contains(s, "AAAAAAAAAAAAAAAA") || regexp.MustCompile(`ant-[A-Za-z0-9_-]{20,}`).MatchString(s)
}

// Whatever stands right before a key, an escape of any shape, a joiner, a
// quote or a backslash, the key is taken out of the audit line.
func TestEveryShapeBeforeAKeyIsTakenOut(t *testing.T) {
	const key = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	before := map[string]string{
		"CSI":            "\x1b[1m",
		"CSI clear":      "\x1b[2J",
		"OSC":            "\x1b]0;title\x07",
		"two-character":  "\x1bc",
		"nF charset":     "\x1b(B",
		"nF percent":     "\x1b%G",
		"nF space":       "\x1b F",
		"nF hash":        "\x1b#8",
		"lone C1 CSI":    "\x9b1m",
		"ESC ESC":        "\x1b\x1b[1m",
		"ESC unfinished": "\x1b(",
		"ESC é":          "\x1bé",
		"ZWJ":            "\u200d",
		"ZWNJ":           "x\u200c",
		"quote":          `"`,
		"backslash":      `\`,
		"letter":         "x",
	}
	for name, b := range before {
		path := filepath.Join(t.TempDir(), "daemon.log")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		slog.New(slog.NewTextHandler(f, nil)).With("pid", 1).Info("terminal shared", "label", b+key, "by", "owner")
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		got := auditTail(path, 20)
		if len(got) != 1 {
			t.Fatalf("%s: %d lines", name, len(got))
		}
		if tuiServicesKeyLeft(got[0].Text) || !strings.HasSuffix(got[0].Text, " by=owner") {
			t.Errorf("%s: %q", name, got[0].Text)
		}
	}
	if s := tuiServicesUnsecret("k-ant-api03-AAAAAAAAAAAAAAAAAAAA and ant-BBBBBBBBBBBBBBBBBBBB"); tuiServicesKeyLeft(s) || strings.Contains(s, "BBBB") {
		t.Fatalf("a key that lost its first letters survived: %q", s)
	}
	if s := tuiServicesUnsecret("task-ant-colony sk-ant-short"); s != "task-ant-colony sk-ant-short" {
		t.Fatalf("what is no key was taken out: %q", s)
	}
	// A key too short for the ant- pass, right after a letter: only the
	// first pass, which asks nothing of what stands before, takes it out.
	if s := tuiServicesUnsecret("xsk-ant-AAAAAAAAAAAAAAAA"); s != "xsk-ant-[not repeated]" {
		t.Fatalf("a short key after a letter: %q", s)
	}
	// Words are words: a run after ant- of lower-case letters and dashes
	// alone is kept, one with a digit, _ or a capital is not.
	for _, words := range []string{"assistant-for-the-frontend-team", "distant-early-warning-system-now"} {
		if s := tuiServicesUnsecret(words); s != words {
			t.Fatalf("%q was taken for a key: %q", words, s)
		}
	}
	for _, run := range []string{"ant-abcdefghijklmnopqrs1", "ant-abcdefghijklmnopqrs_", "ant-abcdefghijklmnopqrsT"} {
		if s := tuiServicesUnsecret(run); s != "ant-[not repeated]" {
			t.Fatalf("%q was kept: %q", run, s)
		}
	}
}

// The other providers' keys are taken out of the audit too, as the API's
// events take them out: an OpenAI key, a project one, and an xAI key, each
// as a word of its own, and nothing that only contains the letters.
func TestTheAuditTailTakesOutTheOtherProvidersKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(f, nil)).With("pid", 1)
	log.Info("terminal shared", "label", "sk-ABCDEFGHIJKLMNOPQRST1234")
	log.Info("terminal shared", "label", "my sk-proj-ABCDEFGHIJKLMNOP_1234 key")
	log.Info("terminal shared", "label", "\x1b[1mxai-ABCDEFGHIJKLMNOPQRST")
	log.Info("terminal shared", "label", "risk-free-and-tasks-are-fine")
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, l := range auditTail(path, 20) {
		texts = append(texts, l.Text)
	}
	want := []string{
		"terminal shared label=sk-[not repeated]",
		`terminal shared label="my sk-[not repeated] key"`,
		`terminal shared label=" xai-[not repeated]"`,
		"terminal shared label=risk-free-and-tasks-are-fine",
	}
	if !slices.Equal(texts, want) {
		t.Fatalf("got %q\nwant %q", texts, want)
	}
}

// The outcome of a sink test is the tab's own type, one for one.
func TestSinkOutcomesAreMapped(t *testing.T) {
	got := tuiServicesOutcomes([]notify.Outcome{{Sink: "a", Answered: true, OK: true}, {Sink: "b\x1b", Answered: true, Error: "502\nbad"}, {Sink: "c"}})
	if len(got) != 3 || !got[0].OK || !got[0].Answered || got[1].OK || got[1].Error != "502 bad" || got[1].Sink != "b " || got[2].Answered {
		t.Fatalf("%+v", got)
	}
}
