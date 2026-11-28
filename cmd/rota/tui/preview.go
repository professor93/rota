package tui

import (
	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
)

// preview is the Sessions tab's live preview of the selected session: a
// watch attach drawn at the session's own size and cropped to its pane
// (R13). Until Task 11 fills it in it shows nothing and opens nothing.
type preview struct{}

func newPreview(e *env) *preview { return &preview{} }

// follow previews s once the selection has rested; nil stops previewing.
func (p *preview) follow(s *client.Session) tea.Cmd { return nil }

// Update hears every message the tab hears but a key, a paste or the
// mouse.
func (p *preview) Update(msg tea.Msg) tea.Cmd { return nil }

// View draws the preview in width×height.
func (p *preview) View(width, height int) string { return "" }

// close ends the preview's stream, if one is open.
func (p *preview) close() {}
