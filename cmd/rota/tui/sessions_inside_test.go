package tui

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/professor93/rota/cmd/rota/client"
)

// The session this TUI runs in (Defaults().Inside) is never previewed,
// however long it stays selected: shown here, it would be shown its own
// output, without end (N-7). Another session still is.
func TestThePreviewNeverFollowsTheSessionThisTUIRunsIn(t *testing.T) {
	ticks := &fakeTicks{clock: p4FakesNow}
	var mu sync.Mutex
	var watched []string
	host, _ := sessionsActOn(t, "control", Options{Tick: ticks.tick}, func(f *fakeSessions) {
		f.Def = Defaults{Inside: "t-refactor"}
		f.WatchFn = func(_ context.Context, id string) (termStream, error) {
			mu.Lock()
			watched = append(watched, id)
			mu.Unlock()
			return &fakeStream{T: t, Hi: client.Hello{ID: id, Cols: 120, Rows: 40}}, nil
		}
	})
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(watched)
	}
	s := host.tab()
	sessionsSelect(t, s, "refactor")
	run(t, host, ticks.advance(1500*time.Millisecond)...)
	if got := seen(); slices.Contains(got, "t-refactor") {
		t.Errorf("the session this TUI runs in was previewed: %q", got)
	}
	if s.following == "t-refactor" {
		t.Errorf("the tab follows the session it runs in")
	}
	sessionsSelect(t, s, "audit")
	run(t, host, ticks.advance(1500*time.Millisecond)...)
	got := seen()
	if !slices.Contains(got, "t-audit") && s.following != "t-audit" {
		t.Errorf("another session was not followed: watched %q, following %q", got, s.following)
	}
	if slices.Contains(got, "t-refactor") {
		t.Errorf("the session this TUI runs in was previewed: %q", got)
	}
}
