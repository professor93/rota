package tui

// The invite the Services tab shows over the tabs. Its link carries the
// code that lets someone in, so it is drawn and copied only while this is
// open, and nothing of it stays behind on the tab.

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"rsc.io/qr"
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
// lasts, and its QR code while it lasts, when there is one and it fits.
type servicesInvite struct {
	e      *env
	keys   servicesInviteBindings
	inv    Invite
	codes  []servicesInviteCode
	closed bool
}

// servicesInviteCode is the link's QR code at one level: its rows as text,
// to measure, and painted, the same rows in the code's own colours, to
// draw.
type servicesInviteCode struct{ rows, painted []string }

const (
	// servicesInviteGap is the space between the link and its code.
	servicesInviteGap = 2
	// servicesInviteText is the narrowest the link's column may be for the
	// code to stand beside it: as wide as "expires in 9m · c copies it".
	servicesInviteText = 28
	// servicesInviteChrome is the rows the shell draws around a body when no
	// toast is up: the header's line and the keys' line (Model.body).
	servicesInviteChrome = 2
)

// servicesInviteOpen makes the overlay for inv, its QR codes drawn once:
// at level M, and at level L for where M's is too big. L corrects fewer
// errors, which a code on a screen does not need, and holds a longer link
// (a tailnet name, an IPv6 address) in a smaller code.
func servicesInviteOpen(e *env, inv Invite) overlay {
	o := &servicesInvite{e: e, keys: servicesInviteKeys(), inv: inv}
	for _, l := range []qr.Level{qr.M, qr.L} {
		if rows := qrRowsAt(inv.URL, l); len(rows) > 0 {
			o.codes = append(o.codes, servicesInviteCode{rows, qrPaint(e.th, rows)})
		}
	}
	return o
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
	// An expired invite's code opens nothing, so it is let go as soon as
	// any message, a tick among them, finds the invite expired.
	if !o.lasts() {
		o.codes = nil
	}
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
// that fits, and otherwise one line saying why, with the link alone. Level
// M's code is drawn where it fits, and level L's where only that does. An
// expired invite's code is drawn nowhere: it would open nothing.
//
// The code is laid out in a row fewer than the body has with no toast up,
// so the toast c raises does not push it off while someone scans it.
func (o *servicesInvite) View(w, h int) string {
	if len(o.codes) == 0 || !o.lasts() {
		return strings.Join(servicesViewCut(o.text(w), h), "\n")
	}
	room := min(h, max(h, o.e.height-servicesInviteChrome)-1)
	why := "a larger terminal shows a QR code"
	for _, c := range o.codes {
		cw, ok := qrWidth(c.rows)
		if !ok {
			// Where the blocks are drawn two columns wide and a space one,
			// the code's columns no longer line up, and no size helps.
			why = "this terminal draws block characters wide, so no QR code"
			break
		}
		if tw := w - cw - servicesInviteGap; tw >= servicesInviteText {
			if text := o.text(tw); len(text) <= room && len(c.rows) <= room {
				return strings.Join(servicesInviteBeside(text, c.painted, tw), "\n")
			}
		}
		if text := o.text(w); cw <= w && len(text)+1+len(c.rows) <= room {
			return strings.Join(append(append(text, ""), c.painted...), "\n")
		}
	}
	text := append(o.text(w), o.e.th.Muted.Render(servicesViewLine(why, w)))
	return strings.Join(servicesViewCut(text, h), "\n")
}

// text is the invite's words in w columns: the title, the link, and how
// long it lasts, each wrapped whole.
func (o *servicesInvite) text(w int) []string {
	th := o.e.th
	out := []string{servicesViewHead(th, "An invite to this rota", w), ""}
	out = append(out, servicesViewWrap(th.Accent, clean(o.inv.URL), w, 0)...)
	if o.lasts() {
		return append(out, servicesViewWrap(th.Muted, "expires in "+timeLeft(o.inv.Expires, o.e.now())+" · c copies it", w, 0)...)
	}
	return append(out, servicesViewWrap(th.Warn, "expired; v asks for a new one", w, 0)...)
}

// servicesInviteBeside is text, in a column tw wide, with code to its right.
func servicesInviteBeside(text, code []string, tw int) []string {
	out := make([]string, max(len(text), len(code)))
	for i := range out {
		l := ""
		if i < len(text) {
			l = text[i]
		}
		if i < len(code) {
			l += strings.Repeat(" ", max(tw-textWidth(l), 0)+servicesInviteGap) + code[i]
		}
		out[i] = l
	}
	return out
}
