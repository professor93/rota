package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/professor93/rota/cmd/rota/attach"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/tui"
	"github.com/professor93/rota/internal/holdwire"
	"github.com/professor93/rota/internal/pty"
)

// The local TUI reaches held sessions and the daemon: a session starts in
// this folder with this terminal's environment and may ask for Remote
// Control, the Services tab is the owner's, and nothing is started or
// dialled for a look. Where held sessions cannot run, neither is offered.
func TestTheLocalTUIGetsSessionsAndServices(t *testing.T) {
	shortHome(t)
	home, terminals, err := daemonStore()
	if err != nil {
		t.Fatal(err)
	}
	cwd, _ := os.Getwd()
	var got tui.Options
	var svc tui.Service
	var listed error
	tuiStarts(t, func(ctx context.Context, o tui.Options) (tui.Result, error) {
		got = o
		if o.Services != nil {
			svc, _ = o.Services.Service(ctx)
		}
		if o.Sessions != nil {
			_, listed = o.Sessions.Sessions(ctx)
		}
		return tui.Result{}, nil
	})
	c := &cli{out: &strings.Builder{}, err: &strings.Builder{}, in: strings.NewReader("")}
	if err := c.openTUI(); err != nil {
		t.Fatal(err)
	}
	if !pty.Supported {
		if got.Sessions != nil || got.Services != nil {
			t.Fatalf("held sessions were offered where none can run: %+v", got)
		}
		return
	}
	if got.Sessions == nil || got.Services == nil {
		t.Fatalf("the local TUI was started without Sessions or Services: %+v", got)
	}
	host, _ := os.Hostname()
	want := tui.Defaults{Cwd: cwd, Host: host, Store: home, OwnEnv: true, RemoteControl: true}
	if d := got.Sessions.Defaults(); d != want {
		t.Errorf("Defaults are %+v, want %+v", d, want)
	}
	if !svc.Local || svc.Running || svc.Store != home {
		t.Errorf("the service reads %+v; want the owner's, of %s, with no daemon", svc, home)
	}
	if !errors.Is(listed, rotaclient.ErrNoDaemon) {
		t.Errorf("listing with no daemon: %v, want ErrNoDaemon", listed)
	}
	if _, running := holdwire.RunningDaemon(terminals); running {
		t.Error("a look at the sessions started a daemon")
	}
}

// The channel's sizes are taken as they come, whoever reads them on: the
// window has each at once and tells its watchers, the TUI is handed the
// latest when it reads, and the reader ends with the channel's sizes or
// with the TUI, leaving nothing running.
func TestTheChannelsSizesNeverWait(t *testing.T) {
	done := make(chan struct{})
	sizes := make(chan [2]int)
	w, out := tuiSessionsWatch(done, 80, 24, sizes)
	resized, stop := w.watch()
	defer stop()
	if c, r := w.size(); c != 80 || r != 24 {
		t.Fatalf("the window starts %dx%d", c, r)
	}
	// Nobody reads what is handed on: the channel still never waits.
	for i := 1; i <= 5; i++ {
		select {
		case sizes <- [2]int{80 + i, 24 + i}:
		case <-time.After(5 * time.Second):
			t.Fatalf("size %d waited on the TUI", i)
		}
	}
	tuiSessionsWaitSize(t, w, 85, 29)
	select {
	case <-resized:
	default:
		t.Error("the window's watcher was not told of a change")
	}
	select {
	case got := <-out:
		if got != [2]int{85, 29} {
			t.Errorf("the TUI was handed %v, want the latest, 85x29", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the TUI was handed no size")
	}
	select {
	case got := <-out:
		t.Fatalf("the TUI was handed %v again", got)
	case <-time.After(50 * time.Millisecond):
	}
	// The last size is handed on before the reader ends with the channel's.
	sizes <- [2]int{90, 30}
	close(sizes)
	tuiSessionsWaitSize(t, w, 90, 30)
	if got, ok := <-out; !ok || got != [2]int{90, 30} {
		t.Errorf("the last size handed on was %v (%v)", got, ok)
	}
	tuiSessionsEnded(t, out)
	close(done)

	// The TUI going ends it too, with a size still to hand on.
	done = make(chan struct{})
	sizes = make(chan [2]int)
	_, out = tuiSessionsWatch(done, 80, 24, sizes)
	sizes <- [2]int{100, 40}
	close(done)
	for range out { // a size the reader had begun to hand on, at most
	}
	if w, out := tuiSessionsWatch(nil, 80, 24, nil); out != nil || w == nil {
		t.Errorf("with no sizes the TUI was handed %v", out)
	}
}

// tuiSessionsWaitSize waits for w to say cols×rows.
func tuiSessionsWaitSize(t *testing.T, w *tuiSessionsWindow, cols, rows int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if c, r := w.size(); c == cols && r == rows {
			return
		}
		if time.Now().After(deadline) {
			c, r := w.size()
			t.Fatalf("the window says %dx%d, want %dx%d", c, r, cols, rows)
		}
	}
}

// tuiSessionsEnded waits for out to be closed: its reader has returned.
func tuiSessionsEnded(t *testing.T, out <-chan [2]int) {
	t.Helper()
	select {
	case got, ok := <-out:
		if ok {
			t.Fatalf("the reader handed on %v after its end", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the reader never ended")
	}
}

// Said is one set of words for every tab (M14), the words the Accounts
// tab's toast says for the same end (tui's launch_held_test pins those):
// a leave, an end with its code, an end with none, and a lost attach by
// its own last line.
func TestEveryAttachSaysItsEndInOneSetOfWords(t *testing.T) {
	s := rotaclient.Session{ID: "0123456789abcdef", Name: "api"}
	for _, c := range []struct {
		r    attach.Result
		want string
	}{
		{attach.Result{Why: attach.Detached, Session: s}, "left session api; it keeps running"},
		{attach.Result{Why: attach.Ended, Session: s, Code: 0}, "session api ended (exit 0)"},
		{attach.Result{Why: attach.Ended, Session: s, Code: 3}, "session api ended (exit 3)"},
		{attach.Result{Why: attach.Ended, Session: s, Code: -1}, "session api was interrupted"},
		{attach.Result{Why: attach.Lost, Session: s, Err: errors.New("the daemon went")},
			"lost api: the daemon went; rota run --attach api tries again"},
	} {
		if got := tuiSessionsSaid(attachEnd(c.r)); got != c.want {
			t.Errorf("%+v said %q, want %q", c.r, got, c.want)
		}
	}

	x := heldAttach(nil, "0123456789abcdef", t.TempDir(), false, nil).(*tuiAttached)
	x.refused = errors.New("no place\nleft")
	if got, want := x.Said(), "no place left"; got != want {
		t.Errorf("a refused attach said %q, want %q", got, want)
	}
	if end := x.Ended(); end.Err == nil || end.Detached {
		t.Errorf("a refused attach ended %+v", end)
	}
}
