//go:build linux || darwin

package api

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/professor93/rota/internal/holdwire"
)

// A daemon's terminal left to the rotation (POST /v1/terminals with no
// account) whose caller hangs up while the rotation refreshes: no holder is
// spawned and no session is recorded. Before, the holder was started and the
// session went on running, with nobody attached, until its idle timeout.
func TestAHeldTerminalWhoseCallerHangsUpWhileTheRotationRefreshesStartsNothing(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "holder.log")
	w := newCancelWorldWith(t, -1, "/v1/terminals", func(o *Options) {
		o.Routes.Terminal = true
		o.HoldCommand = func() *exec.Cmd {
			cmd := exec.Command(exe, "serve", "hold")
			cmd.Env = append(os.Environ(), "ROTA_FAKE_HOLDER=1", "FAKE_HOLDER_LOG="+log)
			return cmd
		}
	}, "R0")
	t.Cleanup(func() {
		for _, pid := range heldPIDs(w.dir) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	w.hangUpDuringRefresh(t, "/v1/terminals", map[string]any{"cols": 80, "rows": 24})
	// A spawn waits for its holder's answer before its handler returns, so a
	// holder started for this request has written its log and its record by
	// now; the pause covers one slower to show it.
	time.Sleep(300 * time.Millisecond)
	if recs := holdwire.Scan(filepath.Join(w.dir, "terminals")); len(recs) != 0 {
		t.Errorf("%d held session(s) were recorded for a caller that had gone", len(recs))
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("a holder was spawned for a caller that had gone")
	}
	w.holds(t, 1, "R0+")
	w.presented(t, "R0")
}
