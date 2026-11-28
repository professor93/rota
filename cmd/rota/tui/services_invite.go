package tui

// The invite the Services tab shows over the tabs. Its link carries the
// code that lets someone in, so it is drawn and copied only while this is
// open, and nothing of it stays behind on the tab.

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// servicesInviteBindings are the invite's keys: c copies its link while it
// lasts, and esc or enter closes it.
type servicesInviteBindings struct{ Copy, Close key.Binding }

func servicesInviteKeys() servicesInviteBindings {
	c := servicesTabKeys().Copy
	c.SetHelp("c", "copy the link")
	return servicesInviteBindings{
		Copy:  c,
		Close: key.NewBinding(key.WithKeys("esc", "enter"), key.WithHelp("esc", "close")),
	}
}

// servicesInvite shows an invite: its link, wrapped whole, how long it
// lasts, and its QR code when there is one and it fits.
type servicesInvite struct {
	e    *env
	keys servicesInviteBindings
	inv  Invite
	// qr is the code's rows as text, to measure, and painted the same rows
	// in the code's own colours, to draw.
	qr, painted []string
	closed      bool
}

const (
	// servicesInviteGap is the space between the link and its code.
	servicesInviteGap = 2
	// servicesInviteText is the narrowest the link's column may be for the
	// code to stand beside it: as wide as "expires in 9m · c copies it".
	servicesInviteText = 28
)

// servicesInviteOpen makes the overlay for inv, its QR code drawn once.
func servicesInviteOpen(e *env, inv Invite) overlay {
	qr := qrRows(inv.URL)
	return &servicesInvite{e: e, keys: servicesInviteKeys(), inv: inv, qr: qr, painted: qrPaint(e.th, qr)}
}

func (o *servicesInvite) About() (string, int) { return "invite", 0 }
func (o *servicesInvite) Closed() bool         { return o.closed }
func (o *servicesInvite) Typing() bool         { return false }

func (o *servicesInvite) lasts() bool { return o.e.now().Before(o.inv.Expires) }

func (o *servicesInvite) Keys() []key.Binding {
	o.keys.Copy.SetEnabled(o.lasts())
	if o.lasts() {
		return []key.Binding{o.keys.Copy, o.keys.Close}
	}
	return []key.Binding{o.keys.Close}
}

func (o *servicesInvite) Update(msg tea.Msg) (overlay, tea.Cmd) {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return o, nil
	}
	o.keys.Copy.SetEnabled(o.lasts())
	switch {
	case key.Matches(k, o.keys.Close):
		o.closed = true
	case key.Matches(k, o.keys.Copy):
		return o, servicesCopy(o.inv.URL)
	}
	return o, nil
}

// View draws the code beside the link where both fit, under it where only
// that fits, and otherwise one line saying why, with the link alone.
func (o *servicesInvite) View(w, h int) string {
	if len(o.qr) == 0 {
		return strings.Join(servicesViewCut(o.text(w), h), "\n")
	}
	why := "a larger terminal shows a QR code"
	if cw, ok := qrWidth(o.qr); !ok {
		// Where the blocks are drawn two columns wide and a space one,
		// the code's columns no longer line up, and no size helps.
		why = "this terminal draws block characters wide, so no QR code"
	} else {
		if tw := w - cw - servicesInviteGap; tw >= servicesInviteText {
			if text := o.text(tw); len(text) <= h && len(o.qr) <= h {
				return strings.Join(o.beside(text, tw), "\n")
			}
		}
		if text := o.text(w); cw <= w && len(text)+1+len(o.qr) <= h {
			return strings.Join(append(append(text, ""), o.painted...), "\n")
		}
	}
	text := append(o.text(w), o.e.th.Muted.Render(servicesViewLine(why, w)))
	return strings.Join(servicesViewCut(text, h), "\n")
}

// text is the invite's words in w columns: the title, the link, and how
// long it lasts.
func (o *servicesInvite) text(w int) []string {
	th := o.e.th
	out := []string{servicesViewHead(th, "An invite to this rota", w), ""}
	out = append(out, servicesViewWrap(th.Accent, clean(o.inv.URL), w, 0)...)
	if o.lasts() {
		return append(out, th.Muted.Render(servicesViewLine("expires in "+timeLeft(o.inv.Expires, o.e.now())+" · c copies it", w)))
	}
	return append(out, th.Warn.Render(servicesViewLine("expired: esc closes it, and v asks for another", w)))
}

// beside is text, in a column tw wide, with the code to its right.
func (o *servicesInvite) beside(text []string, tw int) []string {
	out := make([]string, max(len(text), len(o.painted)))
	for i := range out {
		l := ""
		if i < len(text) {
			l = text[i]
		}
		if i < len(o.painted) {
			l += strings.Repeat(" ", max(tw-textWidth(l), 0)+servicesInviteGap) + o.painted[i]
		}
		out[i] = l
	}
	return out
}
