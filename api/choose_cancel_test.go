package api

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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

// A run left to the rotation reads usage before it chooses, and an expired
// token is refreshed for that reading. A caller that hangs up while the
// provider answers that refresh gets no run: the refresh is waited for, saved
// and written into the home, and then the request ends there. Before, the
// rotation went on to choose and the run started anyway — one that stays open
// then sat for the server's input grace with nobody to read it, on the
// account's quota.
func TestARunWhoseCallerHangsUpWhileTheRotationRefreshesStartsNothing(t *testing.T) {
	w := newCancelWorld(t, -1, "/v1/run", "R0")
	ran := openRunFake(t)
	w.hangUpDuringRefresh(t, "/v1/run", map[string]any{"prompt": "p", "input": true, "stream": true})
	w.startedNothing(t, ran, "for a caller that had gone")
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}

// The same for an open run on an account named by id: the rotation refreshes
// nothing for a choice by id, so the refresh the caller hangs up during is
// the launch's own. It is waited for, saved and written into the home, and
// no CLI is started. Before, the launch was made under the server's context
// alone, and the run started for nobody.
func TestAnOpenRunWhoseCallerHangsUpWhileItsLaunchRefreshesStartsNothing(t *testing.T) {
	w := newCancelWorld(t, -1, "/v1/accounts/1/run", "R0")
	ran := openRunFake(t)
	w.hangUpDuringRefresh(t, "/v1/accounts/1/run", map[string]any{"prompt": "p", "input": true, "stream": true})
	w.startedNothing(t, ran, "for a caller that had gone")
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}

// A server that stops while the rotation reads usage for a run starts no run
// either, and tells the caller still waiting that it is stopping.
func TestARunLeftToTheRotationWhileTheServerStopsIsRefusedAndStartsNothing(t *testing.T) {
	w := newCancelWorld(t, -1, "/v1/run", "R0")
	ran := openRunFake(t)
	type answer struct {
		code int
		body string
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		req, _ := http.NewRequest("POST", w.srv.URL+"/v1/run", strings.NewReader(`{"prompt":"p","input":true,"stream":true}`))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		answered <- answer{code: resp.StatusCode, body: string(body)}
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
	wait(t, w.handled, "the run's handler to return")
	wait(t, stopped, "Stop to return")
	select {
	case got := <-answered:
		if got.err != nil || got.code != http.StatusServiceUnavailable || !strings.Contains(got.body, "this server is stopping") {
			t.Errorf("the caller was answered %d %s (%v), want 503 saying the server is stopping", got.code, got.body, got.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the caller was never answered")
	}
	w.startedNothing(t, ran, "while the server stopped")
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}
