package api

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/professor93/rota/internal/fakecli"
)

// A run left to the rotation reads usage before it chooses, and an expired
// token is refreshed for that reading. A caller that hangs up while the
// provider answers that refresh gets no run: the refresh is waited for, saved
// and written into the home, and then the request ends there. Before, the
// rotation went on to choose and the run started anyway — one that stays open
// then sat for the server's input grace with nobody to read it, on the
// account's quota.
func TestARunWhoseCallerHangsUpWhileTheRotationRefreshesStartsNothing(t *testing.T) {
	w := newCancelWorld(t, -1, "/v1/run", "R0")
	bin := t.TempDir()
	ran := filepath.Join(bin, "ready")
	fakecli.Install(t, bin, "claude", fakecli.Spec{Echo: true, Ready: ran})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	asked := w.ask(ctx, "POST", "/v1/run", map[string]any{"prompt": "p", "input": true, "stream": true})
	if rt := w.arrival(t); rt != "R0" {
		t.Fatalf("presented %s", rt)
	}
	hangUp()
	wait(t, asked, "the client to give up")
	wait(t, w.gone, "the server to notice the client had gone")
	w.notAbandoned(t)
	w.p.letGo()
	wait(t, w.handled, "the run's handler to return")

	if runs := w.api.everyRun(); len(runs) != 0 {
		t.Errorf("%d run(s) were started for a caller that had gone", len(runs))
	}
	if _, err := os.Stat(ran + ".ran"); err == nil {
		t.Error("the CLI was started for a caller that had gone")
	}
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}
