package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/professor93/rota/cmd/rota/client"
)

// The preview's timings (R13, M8): how long the selection rests before a
// stream is opened, locally and over SSH; how often, at most, what it read
// is drawn; how long after a lost link it dials again; and how long a
// watch may take to open.
const (
	previewRest       = 250 * time.Millisecond
	previewRestRemote = time.Second
	previewEvery      = 100 * time.Millisecond
	previewRedial     = 2 * time.Second
	previewWatchWait  = 30 * time.Second
	// previewPendMax bounds what output keeps back from the screen while a
	// sequence is open, as the attach view's viewPendMax does.
	previewPendMax = 64 << 10
)

// What the preview says in its last row: its link failed other than by
// the session's end, so it dials again; and its screen gave up on what
// the session printed (hold.Screen's emulator panicked).
const (
	previewLost    = "the preview lost its link; it tries again"
	previewRetired = "the preview cannot draw this session; ⏎ attaches"
)

// previewMsg says the preview of generation gen has a new crop to draw, or
// ended: ended is the line saying its session ended, lost the line saying
// its link failed. A message of an older generation is let go.
type previewMsg struct {
	gen         int
	ended, lost string
}

// previewRestMsg is the rest's timer, or the redial's, of generation gen:
// the selection rested, so the stream is opened.
type previewRestMsg struct{ gen int }

// preview is the Sessions tab's live preview of the selected session: a
// watch attach drawn at the session's own size and cropped to its pane
// (R13). It opens once the selection has rested, one stream at a time, and
// it calls nothing on its stream but Hello, Next and Close: it never types,
// never resizes and never takes the keyboard.
//
// Update and View run on the program's goroutine and never touch the
// screen, whose writes can hold its lock for seconds: a reader goroutine
// writes it, a command crops it into rows, and View draws the last rows
// cropped. Closing the stream, which may write to its socket, and the
// screen run on a goroutine of their own.
type preview struct {
	e *env
	// gen is bumped by every follow, close and open, so only what the
	// newest asked for is heard.
	gen int
	// s is the session followed, nil for none, and name what it is called.
	s    *client.Session
	name string
	// link is the stream open or last open for s, nil before the rest.
	link *previewLink
	// ended and lost are what the link last ended with.
	ended, lost string
}

func newPreview(e *env) *preview { return &preview{e: e} }

// follow previews s once the selection has rested; nil stops previewing.
// Each call starts the rest again, so moving fast past several sessions
// opens one stream, for the one the selection stops on.
func (p *preview) follow(s *client.Session) tea.Cmd {
	p.close()
	if s == nil || p.e.o.Sessions == nil {
		return nil
	}
	c := *s
	p.s, p.name = &c, sessionsName(c)
	rest := previewRest
	if p.e.o.Remote {
		rest = previewRestRemote
	}
	return p.restIn(rest)
}

// restIn opens the stream after d, unless the generation moved on.
func (p *preview) restIn(d time.Duration) tea.Cmd {
	gen := p.gen
	return p.e.tick(d, func(time.Time) tea.Msg { return previewRestMsg{gen: gen} })
}

// Update hears every message the tab hears but a key, a paste or the
// mouse.
func (p *preview) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case shownMsg:
		if msg.Place != tabsSessions {
			p.close()
		}
	case previewRestMsg:
		if msg.gen == p.gen && p.s != nil {
			return p.open()
		}
	case previewMsg:
		if msg.gen != p.gen || p.link == nil {
			return nil
		}
		switch {
		case msg.ended != "":
			p.ended, p.lost = msg.ended, ""
		case msg.lost != "":
			p.lost = msg.lost
			return p.restIn(previewRedial)
		default:
			p.lost = ""
		}
		// An ended link still crops again for a pane of another size.
		return p.link.wait(p.gen)
	}
	return nil
}

// open dials the followed session watching, in a command, and reads it
// from there on. A link left from before, lost, is let go.
func (p *preview) open() tea.Cmd {
	b := p.e.o.Sessions
	if b == nil || p.s == nil {
		return nil
	}
	if p.link != nil {
		p.link.shut()
	}
	p.gen++
	parent := p.e.ctx
	if parent == nil {
		parent = context.Background()
	}
	l := newPreviewLink(parent, p.e.th.Profile < colorprofile.ANSI)
	p.link, p.ended = l, ""
	gen, id, name := p.gen, p.s.ID, p.name
	return func() (msg tea.Msg) {
		defer func() {
			if r := recover(); r != nil {
				msg = previewMsg{gen: gen, lost: previewLost}
			}
		}()
		ctx, cancel := context.WithTimeout(l.ctx, previewWatchWait)
		st, err := b.Watch(ctx, id)
		cancel()
		if err != nil || st == nil {
			return previewDialFailed(gen, err)
		}
		if !l.start(st, name) {
			// Closed while it dialled: nobody hears this generation now.
			return previewMsg{gen: gen}
		}
		return l.wait(gen)()
	}
}

// previewDialFailed is what a failed watch of generation gen says. A
// refusal dialling again cannot change (a bad request, no right to watch,
// no such session, or one that has ended) ends the preview in its own
// words. Any other refusal (a holder not answering yet, too many requests)
// is said in its own words too, and dialled again as a lost link is; a
// failure that is no refusal is a lost link.
func previewDialFailed(gen int, err error) previewMsg {
	var ref *client.Refusal
	if !errors.As(err, &ref) {
		return previewMsg{gen: gen, lost: previewLost}
	}
	say := strings.TrimSpace(clean(ref.Message))
	if say == "" {
		say = fmt.Sprintf("the rota daemon refused it (%d)", ref.Status)
	}
	say = "the preview: " + say
	switch ref.Status {
	case 400, 401, 403, 404, 410:
		return previewMsg{gen: gen, ended: say}
	case 409:
		if strings.Contains(ref.Message, "has ended") {
			return previewMsg{gen: gen, ended: say}
		}
	}
	return previewMsg{gen: gen, lost: say}
}

// close ends the preview's stream, if one is open, and forgets the
// session followed.
func (p *preview) close() {
	p.gen++
	p.s, p.name = nil, ""
	p.ended, p.lost = "", ""
	if p.link != nil {
		p.link.shut()
		p.link = nil
	}
}

// View draws the preview in width×height: the last crop of the session's
// screen, its bottom rows moved up only as far as its cursor needs, at the
// session's own size, never resized. A line saying the session ended, the
// link was lost, or no screen is kept takes the last row. Before the rest
// it draws nothing.
//
// It reads only what the link's crop left, under a lock held for nothing
// else. A pane of another size than that crop's asks for a new one, and is
// drawn from the old cut or padded until it comes.
func (p *preview) View(width, height int) string {
	if width <= 0 || height <= 0 || p.link == nil && p.lost == "" {
		return ""
	}
	note := p.ended
	if note == "" {
		note = p.lost
	}
	var rows []string
	if p.link != nil {
		var snap previewSnap
		note, snap = p.link.look(note, width, height)
		rows = snap.fitted(width, height-min(len(note), 1))
	}
	if note != "" {
		rows = append(rows, p.e.th.Muted.Render(fit(clean(note), width)))
	}
	return strings.Join(rows, "\n")
}

// previewSnap is one crop's rows, each drawn as previewRow gives it, for a
// pane of width×height.
type previewSnap struct {
	rows          []string
	width, height int
}

// fitted is the snap's rows for a pane of width×height: as cropped when
// the sizes agree, else its last height rows, each cut or padded to width.
func (s previewSnap) fitted(width, height int) []string {
	if height <= 0 || len(s.rows) == 0 {
		return nil
	}
	rows := s.rows[max(len(s.rows)-height, 0):]
	if s.width == width {
		return rows
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = fit(ansi.TruncateWc(r, width, ""), width)
	}
	return out
}

// previewRow is one cropped row, safe to draw and exactly width columns.
// Its text is what clean gives: a row whose text clean leaves as it is, and
// whose only escapes set the pen, keeps its colours, and any other row is
// drawn as clean's text, plain, so a key or a character the measures
// disagree on is never drawn as the session wrote it. With plain set (no
// colour, colorprofile.Ascii) every row is plain.
func previewRow(r string, width int, plain bool) string {
	text := ansi.Strip(r)
	c := clean(text)
	if plain || c != text || !previewSGROnly(r) {
		return fit(c, width)
	}
	return fit(ansi.TruncateWc(r, width, ""), width)
}

// previewSGROnly says r is UTF-8 whose only controls are CSIs that set the
// pen, as Crop writes them: ESC [ parameters m. Any other escape, C0 or C1
// control, DEL or byte that is not UTF-8 says false.
func previewSGROnly(r string) bool {
	for i := 0; i < len(r); {
		c, n := utf8.DecodeRuneInString(r[i:])
		switch {
		case c == 0x1b:
			j := i + 1
			if j >= len(r) || r[j] != '[' {
				return false
			}
			j++
			for j < len(r) && (r[j] >= '0' && r[j] <= '9' || r[j] == ';' || r[j] == ':') {
				j++
			}
			if j >= len(r) || r[j] != 'm' {
				return false
			}
			i = j + 1
			continue
		case c == utf8.RuneError && n == 1, c < 0x20, c >= 0x7f && c < 0xa0:
			return false
		}
		i += n
	}
	return true
}
