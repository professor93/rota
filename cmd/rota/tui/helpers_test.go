package tui

import (
	"context"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// Helpers the program itself has no use for, kept here for its tests.

// call is callOr whose failure, a panic or a deadline f ignored, is a
// levelErr toast and nothing else.
func (e *env) call(d time.Duration, f func(ctx context.Context) tea.Msg) tea.Cmd {
	return e.callOr(d, f, func(err error) tea.Msg {
		return toastMsg{Text: err.Error(), Level: levelErr}
	}, nil)
}

// len is how many bytes the ring holds.
func (r *effectsRing) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.buf)
}

// overlayNotYet is a step that says "not yet" and does nothing else, for a
// test that needs a step and no particular one.
func overlayNotYet() step { return overlayStub{} }

type overlayStub struct{}

func (overlayStub) Init() tea.Cmd                    { return nil }
func (s overlayStub) Update(tea.Msg) (step, tea.Cmd) { return s, nil }
func (overlayStub) View(int) string                  { return "not yet" }
func (overlayStub) Keys() []key.Binding              { return nil }
func (overlayStub) Typing() bool                     { return false }
