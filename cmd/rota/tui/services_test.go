package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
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
	m := shellModel(t, b, ticks, append([]func(*Options){func(o *Options) { o.Services, o.Sessions = sv, &fakeSessions{} }}, with...)...)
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
			// The tab is drawn in the rows the shell's chrome leaves it.
			_, body := m.body()
			view := servicesOf(m).View(sz[0], body)
			servicesFits(t, view, sz[0], body)
			servicesFits(t, m.View().Content, sz[0], sz[1])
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

// servicesRow is the line of plain(m) that draws sink name, or "".
func servicesRow(m *Model, name string) string {
	for _, l := range strings.Split(plain(m), "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0] == name && strings.Contains(l, "sent ") {
			return l
		}
	}
	return ""
}

// However short the screen, the selected sink is on it, the keys that act
// on it are not left acting on nothing, and no heading stands alone.
func TestTheSelectedSinkIsAlwaysOnScreen(t *testing.T) {
	for _, sz := range [][2]int{{60, 14}, {60, 20}, {80, 14}, {80, 24}} {
		t.Run(fmt.Sprintf("%dx%d", sz[0], sz[1]), func(t *testing.T) {
			s := servicesRunning()
			m, _ := servicesModel(t, servicesServing(&s), "control")
			viewers := servicesViewers()
			viewers.List[0].Viewers = append(viewers.List[0].Viewers, client.SessionViewer{Name: "cy", Role: "watch"})
			run(t, m, size(sz[0], sz[1]), viewers)
			servicesFits(t, m.View().Content, sz[0], sz[1])
			if servicesRow(m, "telegram") == "" {
				t.Errorf("the selected sink is not on the screen:\n%s", plain(m))
			}
			run(t, m, press("j")...)
			if servicesRow(m, "webhook") == "" {
				t.Errorf("after j the selected sink is not on the screen:\n%s", plain(m))
			}
			_, body := m.body()
			lines := strings.Split(ansi.Strip(servicesOf(m).View(sz[0], body)), "\n")
			if last := lines[len(lines)-1]; !strings.HasPrefix(last, " ") {
				t.Errorf("the tab ends on a heading %q:\n%s", last, strings.Join(lines, "\n"))
			}
			if sz[1] >= 20 && !strings.Contains(plain(m), "Audit") {
				t.Errorf("at %dx%d the audit tail is gone:\n%s", sz[0], sz[1], plain(m))
			}
		})
	}
}

// The whole screen at the floor, 60×14: what the ladder keeps there is
// pinned, so it never sheds more than the rows ask.
func TestTheServicesScreenAtTheFloor(t *testing.T) {
	s := servicesRunning()
	m, _ := servicesModel(t, servicesServing(&s), "control")
	run(t, m, size(60, 14), servicesViewers())
	servicesFits(t, m.View().Content, 60, 14)
	if !textEastAsian() {
		golden(t, "services-60x14", accountsPlain(m.View().Content))
	}
}

// Toasts take rows from the body below the floor's twelve. However few
// are left, the selected sink stays on the screen, even over SSH with the
// daemon's error and a failed read to say.
func TestToastsNeverPushTheSelectedSinkOff(t *testing.T) {
	s := servicesOverSSH()
	s.Err = "server.toml: line 3: [ssh] enabled takes true or false"
	m, _ := servicesModel(t, servicesServing(&s), "control")
	run(t, m, size(60, 14), servicesViewers(), serviceMsg{Err: errors.New("the store could not be read")})
	run(t, m, press("j")...)
	run(t, m, toastMsg{Text: "one"}, toastMsg{Text: "two"}, toastMsg{Text: "three"})
	servicesFits(t, m.View().Content, 60, 14)
	if servicesRow(m, "webhook") == "" {
		t.Errorf("with three toasts the selected sink is off the screen:\n%s", plain(m))
	}
	if !strings.Contains(plain(m), "three") {
		t.Errorf("the toasts are not on the screen:\n%s", plain(m))
	}
	// Down to six rows, the Daemon section gives way to the selected sink.
	for h := 6; h <= 12; h++ {
		view := ansi.Strip(servicesOf(m).View(60, h))
		if !strings.Contains(view, "webhook   webhook") {
			t.Errorf("in %d rows the selected sink is not drawn:\n%s", h, view)
		}
	}
}

// The view fits at the widths where the layout changes (the floor, a
// column past it, either side of 80 and 120, and wide) and every height to
// 40, with long and wide values, locally, over SSH and stopped.
func TestServicesFitEverywhere(t *testing.T) {
	long := func() Service {
		s := servicesRunning()
		s.Store = "/home/" + strings.Repeat("长目录", 20) + "/.rota"
		s.Host = strings.Repeat("h", 90)
		s.Unit = "/home/me/.config/systemd/user/" + strings.Repeat("u", 80) + ".service"
		s.HTTP = "https://" + strings.Repeat("a", 100) + ":8787"
		s.SSH = strings.Repeat("s", 70) + ":2222"
		s.Err = strings.Repeat("broken ", 30)
		s.Sinks = append(s.Sinks, Sink{Name: strings.Repeat("名", 30), Type: strings.Repeat("t", 30), State: strings.Repeat("x", 30),
			Sent: 123456789, LastSent: servicesAt(-10 * 24 * time.Hour), LastError: strings.Repeat("e ", 100), LastErrorAt: servicesAt(-3 * 24 * time.Hour)})
		for i := range 30 {
			s.Audit = append(s.Audit, AuditLine{At: servicesAt(-time.Duration(i) * time.Minute), Text: strings.Repeat("😀", 50)})
		}
		return s
	}
	cases := map[string]func() Service{
		"long": long,
		"ssh": func() Service {
			s := long()
			s.Local, s.Audit = false, nil
			return s
		},
		"stopped": func() Service {
			s := long()
			s.Running, s.HTTP, s.SSH, s.SSHKey = false, "", "", ""
			return s
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			s := mk()
			m, _ := servicesModel(t, servicesServing(&s), "control")
			sess := servicesViewers()
			for range 10 {
				sess.List[0].Viewers = append(sess.List[0].Viewers, client.SessionViewer{Name: strings.Repeat("v", 70), Role: "watch"})
			}
			run(t, m, sess)
			for _, w := range []int{60, 61, 79, 80, 119, 120, 140} {
				for h := 1; h <= 40; h++ {
					servicesFits(t, servicesOf(m).View(w, h), w, h)
				}
			}
			run(t, m, size(60, 14))
			servicesFits(t, m.View().Content, 60, 14)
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
		// A last line of escape sequences alone is not the answer.
		return "starting rota\nrota serve " + act + ": done (pid 4123)\n\x1b[0m\n", nil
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
	m, ticks := servicesModel(t, sv, "control")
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
	// The link is a secret: once its overlay is closed, the tab neither
	// shows it nor copies it.
	for _, h := range []int{18, 40} {
		if v := servicesOf(m).View(120, h); strings.Contains(v, "a1b2c3d4") || strings.Contains(v, "/invite/") {
			t.Errorf("the closed invite is still on the tab:\n%s", ansi.Strip(v))
		}
	}
	_, seen = run(t, m, press("c")...)
	if clips := loginWaitOf[clipboardMsg](seen); len(clips) != 0 {
		t.Errorf("c in the tab copied %+v", clips)
	}

	// Once it has expired, the overlay says so and copies nothing.
	run(t, m, press("v")...)
	run(t, m, ticks.advance(10*time.Minute)...)
	servicesHas(t, plain(m), "expired; v asks for a new one")
	_, seen = run(t, m, press("c")...)
	if clips := loginWaitOf[clipboardMsg](seen); len(clips) != 0 {
		t.Errorf("c on an expired invite copied %+v", clips)
	}
	run(t, m, press("esc")...)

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

	// A test its deadline cut is said as late, not as unsent; a crash is
	// said as what it was.
	saved := servicesTestWait
	servicesTestWait = 50 * time.Millisecond
	t.Cleanup(func() { servicesTestWait = saved })
	sv.TestSinkFn = func(ctx context.Context, _ string) ([]SinkOutcome, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	_, seen = run(t, m, press("t")...)
	if said := servicesSaid(seen); len(said) != 1 || said[0] != "the test of webhook did not finish in 50ms; the sink's state says how it went" {
		t.Errorf("a test past its deadline was said as %q", said)
	}
	sv.TestSinkFn = func(context.Context, string) ([]SinkOutcome, error) { panic("the sink table is nil") }
	_, seen = run(t, m, press("t")...)
	if said := servicesSaid(seen); len(said) != 1 || !strings.Contains(said[0], "the sink table is nil") || strings.Contains(said[0], "did not finish") {
		t.Errorf("a crashed test was said as %q", said)
	}

	// A click selects a sink, and the wheel moves the selection.
	tb := servicesOf(m)
	for y, l := range strings.Split(ansi.Strip(tb.View(80, 40)), "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0] == "telegram" {
			tb.Update(tea.MouseClickMsg{X: 4, Y: y, Button: tea.MouseLeft})
		}
	}
	if got := selected(); !slices.Equal(got, []string{"telegram"}) {
		t.Errorf("after a click the selected sink is %v", got)
	}
	tb.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if got := selected(); !slices.Equal(got, []string{"webhook"}) {
		t.Errorf("after the wheel the selected sink is %v", got)
	}

	// A stopped daemon sends no test, so t is not offered.
	s.Running = false
	run(t, m, serviceMsg{Service: s})
	if keys := servicesKeysOf(m); slices.Contains(keys, "t") {
		t.Errorf("t is offered while the daemon is stopped: %v", keys)
	}
	before := len(sv.calls())
	run(t, m, press("t")...)
	if calls := sv.calls()[before:]; len(calls) != 0 {
		t.Errorf("t on a stopped daemon did %v", calls)
	}
}

func TestViewersComeFromTheSessions(t *testing.T) {
	s := servicesRunning()
	m, _ := servicesModel(t, servicesServing(&s), "control")
	servicesHas(t, ansi.Strip(servicesOf(m).View(80, 40)), "not known until the sessions are read")
	run(t, m, sessionsMsg{Err: errors.New("the daemon hung up")})
	servicesHas(t, ansi.Strip(servicesOf(m).View(80, 40)), "the sessions could not be read")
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

// servicesKeyBody is a key's body, which must never reach the screen.
const servicesKeyBody = "Zq9Zq9Zq9Zq9Zq9Zq9Zq9Zq9Zq9Zq9"

// servicesScreen is everything the model draws, raw, and the tab's own
// view at a few sizes.
func servicesScreen(m *Model) string {
	var b strings.Builder
	b.WriteString(m.View().Content)
	for _, sz := range [][2]int{{60, 12}, {60, 18}, {80, 22}, {120, 38}, {200, 60}} {
		b.WriteString(servicesOf(m).View(sz[0], sz[1]))
	}
	return b.String()
}

func servicesNoKey(t *testing.T, where, screen string) {
	t.Helper()
	for _, no := range []string{servicesKeyBody, "Zq9Zq9Zq9", "api03-Zq", "\x1b[2J", "\x1b]52"} {
		if strings.Contains(screen, no) || strings.Contains(ansi.Strip(screen), no) {
			t.Errorf("%s: the screen holds %q:\n%s", where, no, ansi.Strip(screen))
		}
	}
}

// A key, however it is dressed, reaches no part of the screen: not the
// audit tail, a sink's name or error, the daemon's error, version, host,
// paths or addresses, a viewer or a session, nor any toast.
func TestServicesNeverDrawAKey(t *testing.T) {
	k := "sk-ant-api03-" + servicesKeyBody
	forms := []string{
		"text=" + k,
		"text=\"" + k + "\"",
		"\x1b[31m" + k + "\x1b[0m",
		"sk-ant-api03-Zq9Zq9Zq9Zq9Zq9\x1b[0mZq9Zq9Zq9Zq9Zq9Zq9Zq9Zq9Zq9",
		"x \x1b]0;" + k + "\x07 y",
		"key:" + k + ",",
		"\u200b" + k,
		k + "\x1b[2J",
	}
	for i, form := range forms {
		for _, local := range []bool{true, false} {
			t.Run(fmt.Sprintf("%d-local=%v", i, local), func(t *testing.T) {
				servicesNeverDrawsKey(t, form, local)
			})
		}
	}
}

// servicesNeverDrawsKey is TestServicesNeverDrawAKey's run for one form of
// a key, locally or over SSH, where the Daemon section names the host and
// its config, and the Audit the log.
func servicesNeverDrawsKey(t *testing.T, form string, local bool) {
	s := servicesRunning()
	s.Audit = append(s.Audit, AuditLine{At: servicesAt(-time.Minute), Text: "terminal typed " + form})
	s.Sinks[1].LastError = "the hook said " + form
	s.Sinks[0].Name = "tg " + form
	s.Sinks[0].Type, s.Sinks[1].State = "t "+form, "s "+form
	s.Err = "server.toml: " + form
	s.Version, s.Host, s.SSHKey = form, form, form
	s.Store, s.Unit, s.Log, s.Config = "/x/"+form, "/u/"+form, "/l/"+form, "/c/"+form
	s.HTTP, s.SSH = "http://box:8787/"+form, "box:2222/"+form
	if !local {
		s.Local, s.Audit = false, nil
	}
	sv := servicesServing(&s)
	sv.ActFn = func(context.Context, string) (string, error) { return "", errors.New("act " + form) }
	sv.TestSinkFn = func(_ context.Context, sink string) ([]SinkOutcome, error) {
		return []SinkOutcome{{Sink: sink, Answered: true, Error: "502 " + form}}, nil
	}
	sv.InviteFn = func(context.Context, time.Duration) (Invite, error) { return Invite{}, errors.New("inv " + form) }
	m, _ := servicesModel(t, sv, "control")
	sess := servicesViewers()
	sess.List[0].Viewers[0].Name = "ana " + form
	sess.List[0].Viewers[1].Role = "r " + form
	sess.List[0].Holder = "ana " + form
	sess.List[0].Name = form
	run(t, m, size(80, 40), sess)
	servicesNoKey(t, "state", servicesScreen(m))
	run(t, m, press("t")...)
	servicesNoKey(t, "test toast", servicesScreen(m))
	run(t, m, press("s", "y")...)
	servicesNoKey(t, "act toast", servicesScreen(m))
	run(t, m, press("v")...)
	servicesNoKey(t, "invite toast", servicesScreen(m))
	sv.ServiceFn = func(context.Context) (Service, error) { return Service{}, errors.New("read " + form) }
	run(t, m, serviceMsg{Err: errors.New("read " + form)})
	servicesNoKey(t, "read failure", servicesScreen(m))
	run(t, m, actedMsg{Act: "start", Said: "ok\nstarted " + form + "\n"})
	servicesNoKey(t, "act said", servicesScreen(m))
}

// servicesSetAll sets every string field of the struct v points at to its
// name, a space and form, into slices of structs too.
func servicesSetAll(v reflect.Value, form, prefix string) {
	v = reflect.Indirect(v)
	if v.Kind() != reflect.Struct {
		return
	}
	for i := range v.NumField() {
		f := v.Field(i)
		if !f.CanSet() {
			continue
		}
		name := prefix + v.Type().Field(i).Name
		switch f.Kind() {
		case reflect.String:
			f.SetString(name + " " + form)
		case reflect.Slice:
			for j := range f.Len() {
				servicesSetAll(f.Index(j).Addr(), form, fmt.Sprintf("%s%d", name, j))
			}
		}
	}
}

// servicesAllClean fails for every string reachable from v that still
// holds the key's body or an escape.
func servicesAllClean(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		if strings.Contains(v.String(), servicesKeyBody) || strings.Contains(v.String(), "\x1b") {
			t.Errorf("%s is not cleaned: %q", path, v.String())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			servicesAllClean(t, v.Field(i), path+"."+v.Type().Field(i).Name)
		}
	case reflect.Slice:
		for i := range v.Len() {
			servicesAllClean(t, v.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
	}
}

// What View draws is cleaned field by field when it is read: every string
// field of Service, Sink and AuditLine (Unit, SSH, Log, Config, Host, a
// sink's Type and State among them), and of every viewer, Role included.
// A field added later and not cleaned fails here.
func TestServicesCleansEveryStringField(t *testing.T) {
	hostile := "\x1b]52;c;ZXZpbA==\x07 sk-ant-api03-" + servicesKeyBody
	s := servicesRunning()
	servicesSetAll(reflect.ValueOf(&s), hostile, "")
	servicesAllClean(t, reflect.ValueOf(servicesCleaned(s)), "Service")

	sess := servicesViewers()
	for i := range sess.List {
		servicesSetAll(reflect.ValueOf(&sess.List[i]), hostile, "")
		sess.List[i].State = "live"
	}
	viewers := servicesViewersOf(sess)
	if len(viewers) == 0 {
		t.Fatal("no viewers were read")
	}
	servicesAllClean(t, reflect.ValueOf(viewers), "viewers")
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

// However often the tab is shown and hidden, the timers of the rates it
// left are let go: the reads never multiply.
func TestServicesReadsNeverMultiply(t *testing.T) {
	s := servicesRunning()
	sv := servicesServing(&s)
	shellRegistry(t)
	register(tabsAccounts, func(e *env) tab { return &shellTab{title: "Accounts", e: e} })
	register(tabsServices, newServices)
	ticks := &fakeTicks{clock: p4FakesNow}
	m := shellModel(t, &fakeBackend{}, ticks, func(o *Options) { o.Services = sv })
	shellStart(t, m)
	reads := func() int { return len(sv.calls()) }
	for range 20 {
		run(t, m, press("4")...)
		run(t, m, press("1")...)
	}
	flapped := reads()
	for range 300 {
		run(t, m, ticks.advance(time.Second)...)
	}
	if hidden := reads() - flapped; hidden > 11 {
		t.Errorf("hidden 300 s after 20 switches gave %d reads, want at most 11", hidden)
	}
	run(t, m, press("4")...)
	before := reads()
	for range 60 {
		run(t, m, ticks.advance(time.Second)...)
	}
	if shown := reads() - before; shown > 13 {
		t.Errorf("shown 60 s gave %d reads, want at most 13", shown)
	}
	run(t, m, press("1")...)
	before = reads()
	for range 60 {
		run(t, m, ticks.advance(time.Second)...)
	}
	if n := reads() - before; n > 2 {
		t.Errorf("hidden again 60 s gave %d reads", n)
	}
}

// TestServicesInBothEastAsianModes runs the tests that hold the tab to its
// size again in the mode this run is not in, as the Accounts tab's do: so
// the sections, the ladder and the invite fit where ambiguous characters
// (●, ○, ·, …) are drawn wide as well as narrow.
func TestServicesInBothEastAsianModes(t *testing.T) {
	if os.Getenv(textModeVar) != "" {
		t.Skip("a child run")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tests := "^(TestTextModeIsTheOneAsked|TestTheServicesAtThreeSizes|TestTheSelectedSinkIsAlwaysOnScreen|" +
		"TestAnInviteIsShownAndCopied|TestTheInviteShowsItsCodeWhereItFits|TestALongHostIsDrawnAtLevelL)$"
	mode := "wide"
	if textEastAsian() {
		mode = "narrow"
	}
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "RUNEWIDTH_EASTASIAN=") && !strings.HasPrefix(kv, textModeVar+"=") && !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	env = append(env, textModeVar+"="+mode, "PATH="+os.Getenv("PATH"))
	if mode == "wide" {
		env = append(env, "RUNEWIDTH_EASTASIAN=1")
	}
	cmd := exec.Command(exe, "-test.run", tests, "-test.count=1", "-test.v", "-test.timeout=10m")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the %s run failed: %v\n%s", mode, err, out)
	}
	for _, name := range []string{"TestTextModeIsTheOneAsked", "TestTheServicesAtThreeSizes", "TestTheSelectedSinkIsAlwaysOnScreen", "TestAnInviteIsShownAndCopied", "TestTheInviteShowsItsCodeWhereItFits", "TestALongHostIsDrawnAtLevelL"} {
		if !strings.Contains(string(out), "--- PASS: "+name) {
			t.Errorf("the %s run did not pass %s:\n%s", mode, name, out)
		}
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

// A test that is out when the tab is left, or the program ends, is waited
// for no longer: its call's context ends then, not at its deadline, and
// what comes back is said as nothing.
func TestATestEndsWhenItsTabIsLeft(t *testing.T) {
	for _, leave := range []string{"the tab moves on", "the program ends"} {
		t.Run(leave, func(t *testing.T) {
			s := servicesRunning()
			sv := servicesServing(&s)
			began := make(chan struct{})
			sv.TestSinkFn = func(ctx context.Context, _ string) ([]SinkOutcome, error) {
				close(began)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			e := newP4Env(t, Options{Services: sv}, "control", Listing{})
			// The program's context, which Run cancels as the program ends.
			program, end := context.WithCancel(context.Background())
			defer end()
			e.ctx = program
			var tb tab = newServices(e)
			tb, _ = tb.Update(shownMsg{Place: tabsServices})
			tb, _ = tb.Update(serviceMsg{Service: s})
			tb, cmd := tb.Update(press("t")[0])
			if cmd == nil {
				t.Fatal("t gave no command")
			}
			got := make(chan tea.Msg, 1)
			go func() { got <- cmd() }()
			select {
			case <-began:
			case <-time.After(5 * time.Second):
				t.Fatal("the test was never sent")
			}
			if leave == "the tab moves on" {
				tb, _ = tb.Update(shownMsg{Place: tabsAccounts})
			} else {
				// As Run does: the context first, then each tab is left.
				end()
				tb.Leave(context.Background())
			}
			// Well inside servicesTestWait, 20s, the test's own deadline.
			var msg tea.Msg
			select {
			case msg = <-got:
			case <-time.After(2 * time.Second):
				t.Fatalf("the test was still waited for 2s after %s", leave)
			}
			tested, ok := msg.(testedMsg)
			if !ok || !tested.Left {
				t.Fatalf("the test came back as %#v", msg)
			}
			if _, cmd := tb.Update(tested); cmd != nil {
				t.Fatalf("a test whose tab was left said %v", cmd())
			}
			if tb.(*servicesTab).testing {
				t.Fatal("the tab still says a test is out")
			}
		})
	}
}
