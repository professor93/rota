package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/internal/fakecli"
)

// servicesAt is the tests' clock moved by d.
func servicesAt(d time.Duration) time.Time { return p4FakesNow.Add(d) }

// servicesRunning is the design's daemon: running for 2h 3m, its unit
// installed, a web page and SSH, two sinks of which one is failing, and
// three audit lines.
func servicesRunning() Service {
	return Service{
		Running: true, PID: 4123, Version: "1.4.0-beta.11", Started: servicesAt(-(2*time.Hour + 3*time.Minute)),
		Store: "/home/me/.rota", Ctl: "/home/me/.rota/terminals/ctl.sock",
		Log: "/home/me/.rota/daemon.log", Config: "/home/me/.rota/server.toml",
		Unit: "/home/me/.config/systemd/user/rota.service", Installed: true,
		HTTP: "http://box:8787", SSH: "box:2222", SSHKey: "SHA256:Xq3o0Yd1Jz8PcVwL2mN5bR7tK9sF4hG6aE1uI0yT3wQ",
		Live: 2, Stopped: 1,
		Sinks: []Sink{
			{Name: "telegram", Type: "telegram", Target: "api.telegram.org", State: "ok", Sent: 12, LastSent: servicesAt(-16 * time.Minute)},
			{Name: "webhook", Type: "webhook", Target: "https://hooks.example.com", State: "failing", Sent: 3,
				LastSent: servicesAt(-time.Hour), LastError: "the hook answered 502 Bad Gateway", LastErrorAt: servicesAt(-12 * time.Minute)},
		},
		Audit: []AuditLine{
			{At: servicesAt(-40 * time.Minute), Text: "terminal started id=7f3a9c21 name=refactor by=local"},
			{At: servicesAt(-20 * time.Minute), Text: "keyboard taken id=7f3a9c21 by=ana"},
			{At: servicesAt(-5 * time.Minute), Text: "invite made by=local ttl=10m"},
		},
		Local: true, Host: "box",
	}
}

// servicesOverSSH is the same daemon as the TUI over SSH sees it: no audit
// tail, and not Local.
func servicesOverSSH() Service {
	s := servicesRunning()
	s.Local, s.Audit = false, nil
	return s
}

// servicesViewers is a poll of the sessions with one live session that two
// people are attached to, ana at the keyboard, and a stopped one whose
// viewer list is stale.
func servicesViewers() sessionsMsg {
	return sessionsMsg{List: []client.Session{
		{ID: "7f3a9c21-0000", Name: "refactor", State: "live", Holder: "ana", Viewers: []client.SessionViewer{
			{Name: "ana", Role: "control"}, {Name: "bo", Role: "watch"},
		}},
		{ID: "0b1c2d3e-0000", Name: "old", State: "stopped", Viewers: []client.SessionViewer{{Name: "ghost", Role: "control"}}},
	}}
}

// servicesModel is a model with the Services tab alone, over sv, as role
// ("control" or "watch"), started at 80×24, with the daemon's state read.
func servicesModel(t *testing.T, sv *fakeServices, role string, with ...func(*Options)) (*Model, *fakeTicks) {
	t.Helper()
	shellRegistry(t)
	register(tabsServices, newServices)
	b := &fakeBackend{}
	if role == "watch" {
		b.WhoFn = func(context.Context) (Principal, error) { return Principal{Name: "w", Role: "watch", Via: "ssh"}, nil }
	}
	ticks := &fakeTicks{clock: p4FakesNow}
	m := shellModel(t, b, ticks, append([]func(*Options){func(o *Options) { o.Services = sv }}, with...)...)
	shellStart(t, m)
	return m, ticks
}

// servicesServing is a fakeServices whose state is *s, read anew each time.
func servicesServing(s *Service) *fakeServices {
	return &fakeServices{ServiceFn: func(context.Context) (Service, error) { return *s, nil }}
}

func servicesOf(m *Model) *servicesTab { return m.tabs[0].(*servicesTab) }

// servicesKeysOf is the help keys the tab offers now.
func servicesKeysOf(m *Model) []string {
	var out []string
	for _, b := range servicesOf(m).Keys() {
		out = append(out, b.Help().Key)
	}
	return out
}

// servicesActs is the calls sv took but its state's reads.
func servicesActs(sv *fakeServices) []string {
	var out []string
	for _, c := range sv.calls() {
		if c != "Service()" {
			out = append(out, c)
		}
	}
	return out
}

// servicesSaid is the text of every toast among seen.
func servicesSaid(seen []tea.Msg) []string {
	var out []string
	for _, t := range launchToasts(seen) {
		out = append(out, t.Text)
	}
	return out
}

func servicesHas(t *testing.T, view string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(view, w) {
			t.Errorf("the view lacks %q:\n%s", w, view)
		}
	}
}

func servicesFits(t *testing.T, view string, w, h int) {
	t.Helper()
	lines := strings.Split(view, "\n")
	if len(lines) > h {
		t.Errorf("the view has %d lines in %d rows", len(lines), h)
	}
	for i, l := range lines {
		if n := textWidth(ansi.Strip(l)); n > w {
			t.Errorf("line %d is %d wide in %d: %q", i, n, w, ansi.Strip(l))
		}
	}
}

func TestTheServicesAtThreeSizes(t *testing.T) {
	for _, sz := range [][2]int{{60, 20}, {80, 24}, {120, 40}} {
		t.Run(fmt.Sprintf("%dx%d", sz[0], sz[1]), func(t *testing.T) {
			s := servicesRunning()
			m, _ := servicesModel(t, servicesServing(&s), "control")
			run(t, m, size(sz[0], sz[1]), servicesViewers())
			view := servicesOf(m).View(sz[0], sz[1])
			servicesFits(t, view, sz[0], sz[1])
			for h := 1; h <= sz[1]; h++ {
				servicesFits(t, servicesOf(m).View(sz[0], h), sz[0], h)
			}
			// The goldens are drawn where ambiguous characters are narrow;
			// the wide mode is held to the sizes alone.
			if !textEastAsian() {
				golden(t, fmt.Sprintf("services-%dx%d", sz[0], sz[1]), accountsPlain(view))
			}
		})
	}
}

func TestLocalShowsActionsAndSSHSaysWhereToRunThem(t *testing.T) {
	s := servicesRunning()
	sv := servicesServing(&s)
	m, _ := servicesModel(t, sv, "control")
	if got, want := servicesKeysOf(m), []string{"s", "i", "e", "v", "t", "↑/k", "↓/j"}; !slices.Equal(got, want) {
		t.Errorf("locally the keys are %v, want %v", got, want)
	}
	view := ansi.Strip(servicesOf(m).View(120, 40))
	if strings.Contains(view, "on box:") {
		t.Errorf("locally the view says where to run the commands:\n%s", view)
	}

	s = servicesOverSSH()
	m, _ = servicesModel(t, sv, "control")
	if got, want := servicesKeysOf(m), []string{"v", "t", "↑/k", "↓/j"}; !slices.Equal(got, want) {
		t.Errorf("over SSH the keys are %v, want %v", got, want)
	}
	view = ansi.Strip(servicesOf(m).View(120, 40))
	servicesHas(t, view,
		"on box: rota serve start|stop|install|uninstall; $EDITOR /home/me/.rota/server.toml",
		"the audit log is on box at /home/me/.rota/daemon.log")
	if strings.Contains(view, "invite made") {
		t.Errorf("over SSH the audit tail is shown:\n%s", view)
	}
	before := len(sv.calls())
	run(t, m, press("s", "i", "e")...)
	if acts := sv.calls()[before:]; slices.ContainsFunc(acts, func(c string) bool { return c != "Service()" }) {
		t.Errorf("over SSH s, i and e reached %v", acts)
	}
	if len(m.stack) != 0 {
		t.Errorf("over SSH s opened %d overlays", len(m.stack))
	}
}

func TestTheDaemonStopsOnlyAfterAConfirm(t *testing.T) {
	s := servicesRunning()
	sv := servicesServing(&s)
	sv.ActFn = func(_ context.Context, act string) (string, error) {
		s.Running = act == "start"
		return "starting rota\nrota serve " + act + ": done (pid 4123)\n", nil
	}
	m, _ := servicesModel(t, sv, "control")

	run(t, m, press("s")...)
	if acts := servicesActs(sv); len(acts) != 0 {
		t.Fatalf("s on a running daemon did %v before a confirm", acts)
	}
	servicesHas(t, plain(m), "Stop the rota daemon?", "Its sessions go on running; the next start takes them up.")
	run(t, m, press("n")...)
	if acts := servicesActs(sv); len(acts) != 0 || len(m.stack) != 0 {
		t.Fatalf("n did %v and left %d overlays", acts, len(m.stack))
	}

	run(t, m, press("s")...)
	_, seen := run(t, m, press("y")...)
	if acts := servicesActs(sv); !slices.Equal(acts, []string{"Act(stop)"}) {
		t.Fatalf("y did %v, want Act(stop)", acts)
	}
	if said := servicesSaid(seen); !slices.Equal(said, []string{"rota serve stop: done (pid 4123)"}) {
		t.Errorf("the answer was said as %q, want its last line", said)
	}
	if !strings.Contains(plain(m), "○ not running · s starts it") {
		t.Errorf("after the stop the state was not read again:\n%s", plain(m))
	}

	// A stopped daemon starts at once.
	run(t, m, press("s")...)
	if acts := servicesActs(sv); !slices.Equal(acts, []string{"Act(stop)", "Act(start)"}) || len(m.stack) != 0 {
		t.Errorf("s on a stopped daemon did %v with %d overlays open", acts, len(m.stack))
	}

	// A failure is said as an error.
	sv.ActFn = func(context.Context, string) (string, error) {
		return "", errors.New("the daemon did not stop within a minute")
	}
	run(t, m, press("s")...)
	_, seen = run(t, m, press("y")...)
	toasts := launchToasts(seen)
	if len(toasts) != 1 || toasts[0].Level != levelErr || !strings.Contains(toasts[0].Text, "the daemon did not stop within a minute") {
		t.Errorf("a failure was said as %+v", toasts)
	}
}

func TestInstallAndUninstall(t *testing.T) {
	s := servicesRunning()
	s.Installed = false
	sv := servicesServing(&s)
	sv.ActFn = func(_ context.Context, act string) (string, error) {
		s.Installed = act == "install"
		return "rota serve " + act + ": ok", nil
	}
	m, _ := servicesModel(t, sv, "control")
	servicesHas(t, ansi.Strip(servicesOf(m).View(80, 40)), "not installed · i installs it")

	// Busy says what runs, from the moment it is asked for.
	tb := servicesOf(m)
	if _, cmd := tb.Update(press("i")[0]); cmd == nil {
		t.Fatal("i made no command")
	}
	if got := tb.Busy(); got != "rota serve install is running" {
		t.Errorf("Busy() is %q while it runs", got)
	}
	tb.Update(actedMsg{Act: "install", Said: "rota serve install: ok"})
	if got := tb.Busy(); got != "" {
		t.Errorf("Busy() is %q once it is answered", got)
	}
	sv = servicesServing(&s)
	sv.ActFn = func(_ context.Context, act string) (string, error) {
		s.Installed = act == "install"
		return "rota serve " + act + ": ok", nil
	}
	m, _ = servicesModel(t, sv, "control")
	run(t, m, press("i")...)
	if acts := servicesActs(sv); !slices.Equal(acts, []string{"Act(install)"}) {
		t.Fatalf("i on no unit did %v", acts)
	}
	servicesHas(t, ansi.Strip(servicesOf(m).View(80, 40)), "/home/me/.config/systemd/user/rota.service (installed)")

	run(t, m, press("i")...)
	servicesHas(t, plain(m), "Remove the rota service unit?", "The daemon stops; its sessions go on.")
	if acts := servicesActs(sv); len(acts) != 1 {
		t.Fatalf("i on an installed unit did %v before a confirm", acts)
	}
	run(t, m, press("y")...)
	if acts := servicesActs(sv); !slices.Equal(acts, []string{"Act(install)", "Act(uninstall)"}) {
		t.Errorf("y did %v", acts)
	}
}

// servicesEditor is an Edit that runs a fake editor made by spec.
func servicesEditor(t *testing.T, spec fakecli.Spec) func() *exec.Cmd {
	t.Helper()
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	path := fakecli.Install(t, bin, "editor", spec)
	return func() *exec.Cmd { return exec.Command(path, "/home/me/.rota/server.toml") }
}

// servicesHandOff runs the one hand-off among seen as Bubble Tea would,
// and gives what its Done makes of how it ended.
func servicesHandOff(t *testing.T, seen []tea.Msg) tea.Msg {
	t.Helper()
	offs := loginWaitOf[handOffMsg](seen)
	if len(offs) != 1 || offs[0].Cmd == nil || offs[0].Done == nil {
		t.Fatalf("want one hand-off of a command, got %+v among %v", offs, seen)
	}
	var out bytes.Buffer
	c := offs[0].Cmd
	c.SetStdin(strings.NewReader(""))
	c.SetStdout(&out)
	c.SetStderr(io.Discard)
	return offs[0].Done(c.Run())
}

func TestEditHandsTheTerminalToTheEditor(t *testing.T) {
	s := servicesRunning()
	sv := servicesServing(&s)
	sv.EditFn = servicesEditor(t, fakecli.Spec{})
	m, _ := servicesModel(t, sv, "control")
	_, seen := run(t, m, press("e")...)
	if acts := servicesActs(sv); !slices.Equal(acts, []string{"Edit()"}) {
		t.Fatalf("e did %v", acts)
	}
	back := servicesHandOff(t, seen)
	_, seen = run(t, m, back)
	if said := servicesSaid(seen); !slices.Equal(said, []string{"server.toml is read when the daemon starts: s stops it, and s again starts it"}) {
		t.Errorf("after the editor the tab said %q", said)
	}

	// An editor that fails is said in its own last words.
	sv.EditFn = servicesEditor(t, fakecli.Spec{Stderr: []string{"vi: starting", "vi: server.toml is read-only"}, Exit: 3})
	_, seen = run(t, m, press("e")...)
	_, seen = run(t, m, servicesHandOff(t, seen))
	toasts := launchToasts(seen)
	if len(toasts) != 1 || toasts[0].Level != levelErr || toasts[0].Text != "the editor failed: vi: server.toml is read-only" {
		t.Errorf("a failed editor was said as %+v", toasts)
	}

	// Where there is no terminal to hand, nothing is handed and that is said.
	sv.EditFn = nil
	_, seen = run(t, m, press("e")...)
	if offs := loginWaitOf[handOffMsg](seen); len(offs) != 0 {
		t.Errorf("a nil editor was handed the terminal: %+v", offs)
	}
	if said := servicesSaid(seen); len(said) != 1 || !strings.Contains(said[0], "server.toml cannot be edited from here") {
		t.Errorf("a nil editor was said as %q", said)
	}
}

func TestAnInviteIsShownAndCopied(t *testing.T) {
	s := servicesRunning()
	sv := servicesServing(&s)
	link := "https://box:8787/invite/" + strings.Repeat("a1b2c3d4", 8)
	sv.InviteFn = func(context.Context, time.Duration) (Invite, error) {
		return Invite{URL: link, Expires: servicesAt(9 * time.Minute)}, nil
	}
	m, _ := servicesModel(t, sv, "control", func(o *Options) {})
	run(t, m, size(60, 20))
	run(t, m, press("v")...)
	if acts := servicesActs(sv); !slices.Equal(acts, []string{"Invite(10m0s)"}) {
		t.Fatalf("v did %v", acts)
	}
	view := plain(m)
	servicesHas(t, view, "expires in 9m", "c copies it")
	if !strings.Contains(strings.ReplaceAll(strings.ReplaceAll(view, "\n", ""), " ", ""), link) {
		t.Errorf("the link is not shown whole:\n%s", view)
	}
	servicesFits(t, view, 60, 20)

	_, seen := run(t, m, press("c")...)
	clips := loginWaitOf[clipboardMsg](seen)
	if len(clips) != 1 || clips[0].Text != link {
		t.Errorf("c copied %+v", clips)
	}
	run(t, m, press("esc")...)
	if len(m.stack) != 0 {
		t.Errorf("esc left %d overlays", len(m.stack))
	}
	// The tab copies it again while it lasts.
	_, seen = run(t, m, press("c")...)
	if clips := loginWaitOf[clipboardMsg](seen); len(clips) != 1 || clips[0].Text != link {
		t.Errorf("c in the tab copied %+v", clips)
	}

	// A refusal is said, and nothing opens.
	sv.InviteFn = func(context.Context, time.Duration) (Invite, error) { return Invite{}, errors.New("403 forbidden") }
	_, seen = run(t, m, press("v")...)
	toasts := launchToasts(seen)
	if len(toasts) != 1 || toasts[0].Level != levelErr || !strings.Contains(toasts[0].Text, "403 forbidden") || len(m.stack) != 0 {
		t.Errorf("a refused invite was said as %+v, with %d overlays", toasts, len(m.stack))
	}
}

func TestNoInviteWithoutAWebPage(t *testing.T) {
	s := servicesRunning()
	s.HTTP = ""
	sv := servicesServing(&s)
	m, _ := servicesModel(t, sv, "control")
	if keys := servicesKeysOf(m); slices.Contains(keys, "v") {
		t.Errorf("v is offered with no web page: %v", keys)
	}
	run(t, m, press("v")...)
	if acts := servicesActs(sv); len(acts) != 0 {
		t.Errorf("v did %v", acts)
	}
	servicesHas(t, ansi.Strip(servicesOf(m).View(80, 40)), "none ([server] listen in server.toml opens a port)")
}

func TestSinksAreSelectedAndTested(t *testing.T) {
	s := servicesRunning()
	sv := servicesServing(&s)
	sv.TestSinkFn = func(_ context.Context, sink string) ([]SinkOutcome, error) {
		return []SinkOutcome{{Sink: sink, Answered: true, Error: "the hook answered 502 Bad Gateway"}}, nil
	}
	m, _ := servicesModel(t, sv, "control")
	selected := func() []string {
		tb := servicesOf(m)
		mark := m.e.th.Selected.Render("x")
		mark = mark[:strings.Index(mark, "x")]
		var out []string
		for _, l := range strings.Split(tb.View(80, 40), "\n") {
			if strings.Contains(l, mark) {
				out = append(out, strings.Fields(ansi.Strip(l))[0])
			}
		}
		return out
	}
	if got := selected(); !slices.Equal(got, []string{"telegram"}) {
		t.Errorf("first the selected sink is %v", got)
	}
	run(t, m, press("j")...)
	if got := selected(); !slices.Equal(got, []string{"webhook"}) {
		t.Errorf("after j the selected sink is %v", got)
	}
	// The selection follows the sink's name when the order changes.
	s.Sinks[0], s.Sinks[1] = s.Sinks[1], s.Sinks[0]
	run(t, m, serviceMsg{Service: s})
	run(t, m, press("j")...)
	if got := selected(); !slices.Equal(got, []string{"telegram"}) {
		t.Errorf("after a reorder and j the selected sink is %v", got)
	}
	run(t, m, press("k")...)

	_, seen := run(t, m, press("t")...)
	if acts := servicesActs(sv); !slices.Equal(acts, []string{"TestSink(webhook)"}) {
		t.Fatalf("t did %v", acts)
	}
	toasts := launchToasts(seen)
	if len(toasts) != 1 || toasts[0].Level != levelErr || toasts[0].Text != "webhook: the test failed: the hook answered 502 Bad Gateway" {
		t.Errorf("the test was said as %+v", toasts)
	}

	sv.TestSinkFn = func(_ context.Context, sink string) ([]SinkOutcome, error) {
		return []SinkOutcome{{Sink: sink, Answered: true, OK: true}}, nil
	}
	_, seen = run(t, m, press("t")...)
	if said := servicesSaid(seen); !slices.Equal(said, []string{"webhook: the test was delivered"}) {
		t.Errorf("a delivered test was said as %q", said)
	}
}

func TestViewersComeFromTheSessions(t *testing.T) {
	s := servicesRunning()
	m, _ := servicesModel(t, servicesServing(&s), "control")
	servicesHas(t, ansi.Strip(servicesOf(m).View(80, 40)), "nobody is attached")
	run(t, m, servicesViewers())
	view := ansi.Strip(servicesOf(m).View(80, 40))
	servicesHas(t, view, "refactor: ana (control), has the keyboard", "refactor: bo (watch)")
	for _, no := range []string{"bo (watch), has", "ghost"} {
		if strings.Contains(view, no) {
			t.Errorf("the view has %q:\n%s", no, view)
		}
	}
	// The daemon gone: nobody is attached.
	run(t, m, sessionsMsg{Err: client.ErrNoDaemon})
	servicesHas(t, ansi.Strip(servicesOf(m).View(80, 40)), "nobody is attached")
}

func TestTheAuditTailIsCleaned(t *testing.T) {
	s := servicesRunning()
	key := "sk-ant-api03-" + strings.Repeat("Ab3_", 20) + "AA"
	s.Audit = append(s.Audit, AuditLine{At: servicesAt(-time.Minute), Text: "terminal typed \x1b[2J id=7f3a9c21 text=" + key})
	m, _ := servicesModel(t, servicesServing(&s), "control")
	view := servicesOf(m).View(120, 40)
	for _, no := range []string{"\x1b[2J", "[2J", "sk-ant-api03", "Ab3_Ab3_"} {
		if strings.Contains(view, no) {
			t.Errorf("the view holds %q:\n%s", no, view)
		}
	}
	servicesHas(t, ansi.Strip(view), "20:16 terminal typed")
}

func TestWatchSeesNoActions(t *testing.T) {
	s := servicesRunning()
	s.Running, s.Installed = false, false
	sv := servicesServing(&s)
	m, _ := servicesModel(t, sv, "watch")
	if got, want := servicesKeysOf(m), []string{"↑/k", "↓/j"}; !slices.Equal(got, want) {
		t.Errorf("a watch principal is offered %v, want %v", got, want)
	}
	run(t, m, press("s", "i", "e", "v", "t", "c")...)
	if acts := servicesActs(sv); len(acts) != 0 || len(m.stack) != 0 {
		t.Errorf("a watch principal's keys did %v and opened %d overlays", acts, len(m.stack))
	}
	if view := ansi.Strip(servicesOf(m).View(80, 40)); strings.Contains(view, "i installs it") || strings.Contains(view, "s starts it") {
		t.Errorf("a watch principal is told of actions:\n%s", view)
	}
}

func TestServicesUpdateDoesNoIO(t *testing.T) {
	s := servicesRunning()
	s.Installed = false
	sv := servicesServing(&s)
	sv.ActFn = func(context.Context, string) (string, error) { return "ok", nil }
	sv.InviteFn = func(context.Context, time.Duration) (Invite, error) { return Invite{URL: "https://box/invite/x"}, nil }
	sv.TestSinkFn = func(context.Context, string) ([]SinkOutcome, error) { return nil, nil }
	e := newP4Env(t, Options{Services: sv}, "control", Listing{})
	var tb tab = newServices(e)
	var cmds []tea.Cmd
	step := func(msg tea.Msg) {
		var cmd tea.Cmd
		tb, cmd = tb.Update(msg)
		cmds = append(cmds, cmd)
	}
	step(shownMsg{Place: tabsServices})
	step(serviceMsg{Service: s})
	step(servicesViewers())
	for _, k := range []string{"j", "s", "i", "e", "v", "t", "k"} {
		step(press(k)[0])
	}
	if calls := sv.calls(); len(calls) != 0 {
		t.Fatalf("Update made calls: %v", calls)
	}
	for _, c := range cmds {
		servicesDrain(c)
	}
	for _, want := range []string{"Service()", "Act(install)", "Edit()", "Invite(10m0s)", "TestSink(webhook)"} {
		if !slices.Contains(sv.calls(), want) {
			t.Errorf("the commands made %v, without %s", sv.calls(), want)
		}
	}
}

// servicesDrain runs cmd and every command a batch it gives holds.
func servicesDrain(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if b, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range b {
			servicesDrain(c)
		}
	}
}

func TestServicesReadEveryFiveSecondsWhileShown(t *testing.T) {
	s := servicesRunning()
	sv := servicesServing(&s)
	shellRegistry(t)
	register(tabsAccounts, func(e *env) tab { return &shellTab{title: "Accounts", e: e} })
	register(tabsServices, newServices)
	ticks := &fakeTicks{clock: p4FakesNow}
	m := shellModel(t, &fakeBackend{}, ticks, func(o *Options) { o.Services = sv })
	shellStart(t, m)
	reads := func() int { return len(sv.calls()) }
	if reads() != 0 {
		t.Fatalf("hidden, the state was read %d times at once", reads())
	}
	run(t, m, ticks.advance(5*time.Second)...)
	if reads() != 0 {
		t.Errorf("hidden, the state was read after 5 s")
	}
	run(t, m, ticks.advance(25*time.Second)...)
	if reads() != 1 {
		t.Errorf("hidden, the state was read %d times in 30 s, want 1", reads())
	}
	run(t, m, press("4")...)
	if reads() != 2 {
		t.Errorf("shown, the state was not read at once: %d reads", reads())
	}
	run(t, m, ticks.advance(5*time.Second)...)
	run(t, m, ticks.advance(5*time.Second)...)
	if reads() != 4 {
		t.Errorf("shown, %d reads after 10 s, want 4", reads())
	}
}

func TestServicesWithoutABackendSaysWhy(t *testing.T) {
	e := newP4Env(t, Options{}, "control", Listing{})
	tb := newServices(e)
	tb, cmd := tb.Update(shownMsg{Place: tabsServices})
	if cmd != nil {
		servicesDrain(cmd)
	}
	view := ansi.Strip(tb.View(80, 20))
	if !strings.Contains(view, "no rota daemon can be reached from here") && !strings.Contains(view, "held sessions and the rota daemon run on linux and macOS") {
		t.Errorf("with no backend the tab says:\n%s", view)
	}
	if keys := tb.Keys(); len(keys) != 0 {
		t.Errorf("with no backend the keys are %v", keys)
	}
}
