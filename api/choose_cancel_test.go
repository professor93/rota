package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/professor93/rota/internal/fakecli"
)

// openRunFake puts a claude fake first on PATH that takes messages for as
// long as its input is open, and returns ran: a file that exists once the fake
// has run at all.
func openRunFake(t *testing.T) (ran string) {
	t.Helper()
	bin := t.TempDir()
	ready := filepath.Join(bin, "ready")
	fakecli.Install(t, bin, "claude", fakecli.Spec{Echo: true, Ready: ready})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return ready + ".ran"
}

// serverLog is the server's log, which a test reads while the server may
// still be writing to it from several goroutines.
type serverLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *serverLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *serverLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// loggedWorld is newCancelWorldWith over one account on R0, its server
// logging into the log returned, and tune applied after that.
func loggedWorld(t *testing.T, watch string, tune func(*Options)) (*cancelWorld, *serverLog) {
	t.Helper()
	log := &serverLog{}
	w := newCancelWorldWith(t, -1, watch, func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelInfo}))
		if tune != nil {
			tune(o)
		}
	}, "R0")
	return w, log
}

// nothingFailed checks that the server logged no failure: a request whose
// caller went away before anything was started is nobody's error.
func nothingFailed(t *testing.T, log *serverLog) {
	t.Helper()
	if out := log.String(); strings.Contains(out, "level=ERROR") || strings.Contains(out, "request failed") {
		t.Errorf("the server logged a failure for a caller that had gone:\n%s", out)
	}
}

// startedNothing checks that no run is listed and the fake never ran.
func (w *cancelWorld) startedNothing(t *testing.T, ran, why string) {
	t.Helper()
	if runs := w.api.everyRun(); len(runs) != 0 {
		t.Errorf("%d run(s) were started %s", len(runs), why)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Errorf("the CLI was started %s", why)
	}
}

// hangUpDuringRefresh asks for path with body, hangs up once the refresh
// reaches the provider, then lets the provider answer and waits for the
// handler to return.
func (w *cancelWorld) hangUpDuringRefresh(t *testing.T, path string, body any) {
	t.Helper()
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	asked := w.ask(ctx, "POST", path, body)
	if rt := w.arrival(t); rt != "R0" {
		t.Fatalf("presented %s", rt)
	}
	hangUp()
	wait(t, asked, "the client to give up")
	wait(t, w.gone, "the server to notice the client had gone")
	w.notAbandoned(t)
	w.p.letGo()
	wait(t, w.handled, "the handler to return")
}

// stopDuringRefresh asks for path with body, stops the server once the
// refresh reaches the provider, lets the provider answer, and returns what
// the caller, still waiting, was answered.
func (w *cancelWorld) stopDuringRefresh(t *testing.T, path, body string) (int, string) {
	t.Helper()
	type answer struct {
		code int
		body string
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		req, _ := http.NewRequest("POST", w.srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		answered <- answer{code: resp.StatusCode, body: string(raw)}
	}()
	if rt := w.arrival(t); rt != "R0" {
		t.Fatalf("presented %s", rt)
	}
	stopped := make(chan struct{})
	go func() {
		w.api.Stop()
		close(stopped)
	}()
	wait(t, w.api.ctx.Done(), "the server to stop")
	w.p.letGo()
	wait(t, w.handled, "the handler to return")
	wait(t, stopped, "Stop to return")
	select {
	case got := <-answered:
		if got.err != nil {
			t.Fatalf("the caller got no answer: %v", got.err)
		}
		return got.code, got.body
	case <-time.After(10 * time.Second):
		t.Fatal("the caller was never answered")
		return 0, ""
	}
}

// A run left to the rotation reads usage before it chooses, and an expired
// token is refreshed for that reading. A caller that hangs up while the
// provider answers that refresh gets no run: the refresh is waited for, saved
// and written into the home, and then the request ends there, with nothing
// answered and nothing logged as a failure. Before, the rotation went on to
// choose and the run started anyway — one that stays open then sat for the
// server's input grace with nobody to read it, on the account's quota.
func TestARunWhoseCallerHangsUpWhileTheRotationRefreshesStartsNothing(t *testing.T) {
	w, log := loggedWorld(t, "/v1/run", nil)
	ran := openRunFake(t)
	w.hangUpDuringRefresh(t, "/v1/run", map[string]any{"prompt": "p", "input": true, "stream": true})
	w.startedNothing(t, ran, "for a caller that had gone")
	nothingFailed(t, log)
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}

// The same for an open run on an account named by id: the rotation refreshes
// nothing for a choice by id, so the refresh the caller hangs up during is
// the launch's own. It is waited for, saved and written into the home, and
// no CLI is started. Before, the launch was made under the server's context
// alone, and the run started for nobody.
func TestAnOpenRunWhoseCallerHangsUpWhileItsLaunchRefreshesStartsNothing(t *testing.T) {
	w, log := loggedWorld(t, "/v1/accounts/1/run", nil)
	ran := openRunFake(t)
	w.hangUpDuringRefresh(t, "/v1/accounts/1/run", map[string]any{"prompt": "p", "input": true, "stream": true})
	w.startedNothing(t, ran, "for a caller that had gone")
	nothingFailed(t, log)
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}

// A server that stops while the rotation reads usage for a run starts no run
// either, and tells the caller still waiting that it is stopping.
func TestARunLeftToTheRotationWhileTheServerStopsIsRefusedAndStartsNothing(t *testing.T) {
	w := newCancelWorld(t, -1, "/v1/run", "R0")
	ran := openRunFake(t)
	code, body := w.stopDuringRefresh(t, "/v1/run", `{"prompt":"p","input":true,"stream":true}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "this server is stopping") {
		t.Errorf("the caller was answered %d %s, want 503 saying the server is stopping", code, body)
	}
	w.startedNothing(t, ran, "while the server stopped")
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}

// A socket start the server stops under while the rotation reads usage is
// let go with 1001, saying the server is stopping, and starts nothing. It used
// to be sent an internal error and closed with 1011.
func TestASocketStartLeftToTheRotationWhileTheServerStopsIsLetGo(t *testing.T) {
	w := newCancelWorld(t, -1, "", "R0")
	ran := openRunFake(t)
	c := dialRun(t, &harness{t: t, srv: w.srv, token: "secret", dir: w.dir, api: w.api}, "/v1/ws")
	c.say(map[string]any{"type": "start", "prompt": "p"})
	if rt := w.arrival(t); rt != "R0" {
		t.Fatalf("presented %s", rt)
	}
	stopped := make(chan struct{})
	go func() {
		w.api.Stop()
		close(stopped)
	}()
	wait(t, w.api.ctx.Done(), "the server to stop")
	w.p.letGo()
	for i := 0; ; i++ {
		if i == 400 {
			t.Fatal("no close frame arrived")
		}
		op, payload := c.read()
		if op != opClose {
			continue
		}
		if got := closeCode(payload); got != wsGoing || !strings.Contains(string(payload[2:]), "the server is stopping") {
			t.Errorf("the socket closed with %d %q, want %d saying the server is stopping", got, payload, wsGoing)
		}
		break
	}
	for _, doc := range c.log {
		if doc["type"] == "error" {
			t.Errorf("the socket was sent an error before it was let go: %v", doc)
		}
	}
	c.send(0x80|opClose, []byte{0x03, 0xe8})
	wait(t, stopped, "Stop to return")
	w.startedNothing(t, ran, "while the server stopped")
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}
