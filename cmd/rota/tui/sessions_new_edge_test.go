package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/professor93/rota/cmd/rota/client"
	rota "github.com/professor93/rota/lib"
)

// The edges of n's form: an account a listing drops or that dies while
// chosen, a hostile folder, pastes, keys while a create is out, and the
// 60×14 floor.

func sessionsNewStarts(context.Context, NewSession) (client.Session, bool, error) {
	return client.Session{ID: "t-1"}, false, nil
}

// A listing that drops the chosen account leaves it chosen, every field
// as it was, says so, and start sends nothing; ← then chooses auto.
func TestAGoneAccountSendsNothing(t *testing.T) {
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me"}, CreateFn: sessionsNewStarts}
	h := sessionsNewOpen(t, f, sessionsNewListing(), nil)
	run(t, h, press("right")...)
	sessionsNewTo(t, h, sessionsNewWorktree)
	run(t, h, press("space")...)
	sessionsNewTo(t, h, sessionsNewStart)
	without := sessionsNewListing()
	without.Accounts, without.Default = without.Accounts[1:], 13
	run(t, h, listingMsg{Listing: without})
	if l := ansi.Strip(sessionsNewStartLine(h)); !strings.Contains(l, "#12 work@example.com is gone (removed elsewhere)") {
		t.Errorf("before enter, beside Start: %q", l)
	}
	run(t, h, press("enter")...)
	if got := f.calls(); len(got) != 0 {
		t.Fatalf("a gone account was sent: %v", got)
	}
	fm := h.form()
	if fm.account != 12 || fm.folder.Value() != "/home/me/api" || !fm.worktree || fm.at != sessionsNewStart {
		t.Errorf("a gone account changed the form: account %d folder %q worktree %v at %d",
			fm.account, fm.folder.Value(), fm.worktree, fm.at)
	}
	if l := sessionsNewLine(h, "#12 work@example.com · claude · gone"); l == "" || !strings.Contains(ansi.Strip(l), "(*)") {
		t.Errorf("the gone account is not drawn chosen and gone: %q\n%s", l, h.plain())
	}
	if l := ansi.Strip(sessionsNewStartLine(h)); !strings.Contains(l, "#12 work@example.com is gone (removed elsewhere)") {
		t.Errorf("beside Start: %q", l)
	}
	// Listed again, it is as it was.
	run(t, h, listingMsg{Listing: sessionsNewListing()})
	if strings.Contains(h.plain(), "gone") {
		t.Errorf("#12 listed again still reads gone:\n%s", h.plain())
	}
	// Gone again; ← chooses auto, whose folder it now takes.
	run(t, h, listingMsg{Listing: without})
	for h.form().at != sessionsNewAccount {
		run(t, h, press("shift+tab")...)
	}
	run(t, h, press("left")...)
	if fm := h.form(); fm.account != 0 || fm.folder.Value() != "/home/me" || strings.Contains(h.plain(), "gone") {
		t.Errorf("← from a gone account: account %d folder %q\n%s", fm.account, fm.folder.Value(), h.plain())
	}
	// → from a gone account chooses the first that can be chosen.
	run(t, h, listingMsg{Listing: sessionsNewListing()}, press("right")[0], listingMsg{Listing: without}, press("right")[0])
	if h.form().account != 3 {
		t.Errorf("→ from a gone account chose %d, not #3", h.form().account)
	}
}

// An account that dies while chosen is refused at Start, with why it died.
func TestADeadAccountAtStartSendsNothing(t *testing.T) {
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me"}, CreateFn: sessionsNewStarts}
	h := sessionsNewOpen(t, f, sessionsNewListing(), nil)
	run(t, h, press("right", "right", "right")...)
	if h.form().account != 13 {
		t.Fatalf("chose %d", h.form().account)
	}
	dead := sessionsNewListing()
	dead.Accounts[2].Status, dead.Accounts[2].DeadReason = rota.StatusReauth, "the login was \x1b[2Jrevoked"
	sessionsNewTo(t, h, sessionsNewStart)
	run(t, h, listingMsg{Listing: dead})
	run(t, h, press("enter")...)
	if got := f.calls(); len(got) != 0 {
		t.Fatalf("a dead account was sent: %v", got)
	}
	if l := sessionsNewStartLine(h); !strings.Contains(ansi.Strip(l), "#13 home@example.com is dead: the login was revoked; choose another account") || strings.Contains(l, "\x1b[2J") {
		t.Errorf("beside Start: %q", l)
	}
}

// A folder from the listing that holds escapes and a bidi override is
// drawn cleaned, focused or not, and sent as the field holds it; and it
// still follows the choice.
func TestAHostileFolderIsDrawnCleanAndSentAsTyped(t *testing.T) {
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me"}, CreateFn: sessionsNewStarts}
	list := sessionsNewListing()
	list.Accounts[0].Cwd = "/home/\u202eevil\x1b]0;pwn\x07\x1b[2J/x\tz"
	h := sessionsNewOpen(t, f, list, nil)
	clean := func(when string) {
		t.Helper()
		v := h.o.View(200, 60)
		for _, bad := range []string{"\u202e", "\x1b]", "\x1b[2J", "\x07", "\t"} {
			if strings.Contains(v, bad) {
				t.Errorf("%s the view holds %q", when, bad)
			}
		}
		if !strings.Contains(ansi.Strip(v), "evil") {
			t.Errorf("%s the folder is not drawn:\n%s", when, ansi.Strip(v))
		}
	}
	clean("unfocused,")
	run(t, h, press("tab")...)
	clean("focused,")
	held := h.form().folder.Value()
	run(t, h, press("shift+tab", "right", "right")...)
	if got := h.form().folder.Value(); got != "/home/me" {
		t.Errorf("#3 chosen, the folder kept #12's: %q", got)
	}
	run(t, h, press("left")...)
	if got := h.form().folder.Value(); got != held {
		t.Errorf("back on #12 the folder is %q, not %q", got, held)
	}
	sessionsNewTo(t, h, sessionsNewStart)
	run(t, h, press("enter")...)
	if got := sessionsNewCreated(f); len(got) != 1 || got[0].Cwd != held {
		t.Errorf("sent %+v, want the folder as held, %q", got, held)
	}
}

// A paste goes to the text field with focus, and nowhere else.
func TestAPasteReachesOnlyTheFocusedField(t *testing.T) {
	h := sessionsNewOpen(t, &fakeSessions{Def: Defaults{Cwd: "/home/me"}}, sessionsNewListing(), nil)
	run(t, h, tea.PasteMsg{Content: "zz"})
	if fm := h.form(); fm.folder.Value() != "/home/me/api" || fm.name.Value() != "" {
		t.Errorf("a paste on the account reached a field: %q %q", fm.folder.Value(), fm.name.Value())
	}
	run(t, h, press("tab")...)
	run(t, h, tea.PasteMsg{Content: "/p"})
	run(t, h, press("tab")...)
	run(t, h, tea.PasteMsg{Content: "nm"})
	if fm := h.form(); fm.folder.Value() != "/home/me/api/p" || fm.name.Value() != "nm" {
		t.Errorf("pastes: folder %q name %q", fm.folder.Value(), fm.name.Value())
	}
}

// A folder pasted with its line break loses it; a space typed at its end
// is sent as typed.
func TestAPastedFolderDropsItsLineBreak(t *testing.T) {
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me"}, CreateFn: sessionsNewStarts}
	h := sessionsNewOpen(t, f, sessionsNewListing(), nil)
	run(t, h, press("tab")...)
	for _, end := range []string{"\r\n", "\n", "\r", ""} {
		run(t, h, press("ctrl+a", "ctrl+k")...)
		run(t, h, tea.PasteMsg{Content: "/srv/a b" + end})
		if got := h.form().folder.Value(); got != "/srv/a b" {
			t.Errorf("pasted with %q, the folder is %q", end, got)
		}
	}
	run(t, h, press("ctrl+a", "ctrl+k", "/", "x", "space")...)
	sessionsNewTo(t, h, sessionsNewStart)
	run(t, h, press("enter")...)
	if got := sessionsNewCreated(f); len(got) != 1 || got[0].Cwd != "/x " {
		t.Errorf("sent %+v, want the folder as typed, %q", got, "/x ")
	}
}

// A create cut by its deadline may still start on the daemon, and says
// so; one cancelled does not.
func TestACutCreateSaysItMayHaveStarted(t *testing.T) {
	const hint = "it may have started, and the list shows it if it did"
	for _, c := range []struct {
		err  error
		hint bool
	}{
		{context.DeadlineExceeded, true},
		{fmt.Errorf("no answer: %w", context.DeadlineExceeded), true},
		{context.Canceled, false},
	} {
		f := &fakeSessions{Def: Defaults{Cwd: "/home/me"},
			CreateFn: func(context.Context, NewSession) (client.Session, bool, error) { return client.Session{}, false, c.err }}
		h := sessionsNewOpen(t, f, sessionsNewListing(), nil)
		sessionsNewTo(t, h, sessionsNewStart)
		run(t, h, press("enter")...)
		l := ansi.Strip(sessionsNewStartLine(h))
		if !strings.Contains(l, c.err.Error()) || strings.Contains(l, hint) != c.hint {
			t.Errorf("%v: beside Start %q (the hint wanted: %v)", c.err, l, c.hint)
		}
	}
}

// While a create is out no key and no paste changes anything, and the
// form offers no key.
func TestKeysWaitWhileStarting(t *testing.T) {
	release := make(chan struct{})
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me"},
		CreateFn: func(context.Context, NewSession) (client.Session, bool, error) {
			<-release
			return client.Session{ID: "t-1"}, false, nil
		}}
	e := newP4Env(t, Options{Sessions: f}, "control", sessionsNewListing())
	o := newSessionForm(e, nil)
	fm := o.(*sessionsNewForm)
	fm.focus(sessionsNewName)
	o, _ = o.Update(press("a")[0])
	fm.focus(sessionsNewStart)
	o, cmd := o.Update(press("enter")[0])
	if cmd == nil || !fm.starting {
		t.Fatal("enter on Start started nothing")
	}
	for _, msg := range append(press("esc", "tab", "shift+tab", "left", "right", "space", "enter", "x"), tea.PasteMsg{Content: "p"}) {
		var c tea.Cmd
		if o, c = o.Update(msg); c != nil || o.Closed() || fm.at != sessionsNewStart || fm.name.Value() != "a" {
			t.Errorf("%v while starting: cmd %v closed %v at %d name %q", msg, c != nil, o.Closed(), fm.at, fm.name.Value())
		}
	}
	if o.Typing() || len(o.Keys()) != 0 || !strings.Contains(ansi.Strip(o.View(80, 24)), "starting…") {
		t.Errorf("while starting: typing %v keys %d\n%s", o.Typing(), len(o.Keys()), ansi.Strip(o.View(80, 24)))
	}
	close(release)
	o, done := o.Update(cmd())
	if !o.Closed() || done == nil {
		t.Error("the answer did not close the form")
	}
}

// At the 60×14 floor every line fits, the field with focus shows, and a
// reason too long to sit beside its account has a line of its own.
func TestTheFormAtTheFloor(t *testing.T) {
	m, _ := sessionsNewShell(t, Defaults{Cwd: "/home/me", Host: "devbox", RemoteControl: true})
	run(t, m, size(60, 14), press("right")[0])
	if !strings.Contains(plain(m), "    busy: held by session audit") {
		t.Errorf("at 60 columns the reason is not on its own line:\n%s", plain(m))
	}
	for _, fd := range []sessionsNewField{sessionsNewAccount, sessionsNewFolder, sessionsNewName, sessionsNewWorktree, sessionsNewRemote, sessionsNewStart} {
		f := m.stack[0].(*sessionsNewForm)
		if f.at != fd {
			t.Fatalf("focus is on %d, want %d", f.at, fd)
		}
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) > 14 {
			t.Errorf("%d lines in 14 rows", len(lines))
		}
		for _, l := range lines {
			if n := textWidth(ansi.Strip(l)); n > 60 {
				t.Errorf("%q is %d wide", ansi.Strip(l), n)
			}
		}
		want := "> " + sessionsNewLabels[fd]
		if fd == sessionsNewAccount {
			want = "(*) #12"
		}
		if !strings.Contains(plain(m), want) {
			t.Errorf("with focus on %s it is not shown:\n%s", sessionsNewLabels[fd], plain(m))
		}
		run(t, m, press("tab")...)
	}
}
