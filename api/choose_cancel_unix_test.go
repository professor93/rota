//go:build linux || darwin

package api

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/professor93/rota/internal/holdwire"
)

// heldWorld is loggedWorld with terminals on and every terminal a fake
// holder, which writes to holderLog when it runs at all.
func heldWorld(t *testing.T) (w *cancelWorld, log *serverLog, holderLog string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	holderLog = filepath.Join(t.TempDir(), "holder.log")
	w, log = loggedWorld(t, "/v1/terminals", func(o *Options) {
		o.Routes.Terminal = true
		o.HoldCommand = func() *exec.Cmd {
			cmd := exec.Command(exe, "serve", "hold")
			cmd.Env = append(os.Environ(), "ROTA_FAKE_HOLDER=1", "FAKE_HOLDER_LOG="+holderLog)
			return cmd
		}
	})
	t.Cleanup(func() {
		for _, pid := range heldPIDs(w.dir) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return w, log, holderLog
}

// noHolder checks that no holder was spawned and no session recorded. A
// spawn waits for its holder to be ready before its handler returns, and the
// fake writes its log before that, so a holder started for the request has
// shown itself by now.
func noHolder(t *testing.T, w *cancelWorld, holderLog, why string) {
	t.Helper()
	if recs := holdwire.Scan(filepath.Join(w.dir, "terminals")); len(recs) != 0 {
		t.Errorf("%d held session(s) were recorded %s", len(recs), why)
	}
	if _, err := os.Stat(holderLog); err == nil {
		t.Errorf("a holder was spawned %s", why)
	}
}

// A daemon's terminal left to the rotation (POST /v1/terminals with no
// account) whose caller hangs up while the rotation refreshes: no holder is
// spawned, no session is recorded, and nothing is logged as a failure.
// Before, the holder was started and the session went on running, with
// nobody attached, until its idle timeout.
func TestAHeldTerminalWhoseCallerHangsUpWhileTheRotationRefreshesStartsNothing(t *testing.T) {
	w, log, holderLog := heldWorld(t)
	w.hangUpDuringRefresh(t, "/v1/terminals", map[string]any{"cols": 80, "rows": 24})
	noHolder(t, w, holderLog, "for a caller that had gone")
	nothingFailed(t, log)
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}

// The same terminal while the server stops is refused with 503 and the
// terminal's own words, and spawns no holder. It used to be spawned, and
// answered that it was started and goes on running.
func TestAHeldTerminalLeftToTheRotationWhileTheServerStopsIsRefusedAndStartsNothing(t *testing.T) {
	w, _, holderLog := heldWorld(t)
	code, body := w.stopDuringRefresh(t, "/v1/terminals", `{"cols":80,"rows":24}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, termStopping) {
		t.Errorf("the caller was answered %d %s, want 503 %q", code, body, termStopping)
	}
	noHolder(t, w, holderLog, "while the server stopped")
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}
