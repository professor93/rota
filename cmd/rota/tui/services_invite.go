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
	e      *env
	keys   servicesInviteBindings
	inv    Invite
	qr     []string
	closed bool
}

// servicesInviteOpen makes the overlay for inv, its QR code drawn once.
func servicesInviteOpen(e *env, inv Invite) overlay {
	return &servicesInvite{e: e, keys: servicesInviteKeys(), inv: inv, qr: qrRows(inv.URL)}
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

func (o *servicesInvite) View(w, h int) string {
	th := o.e.th
	out := []string{servicesViewHead(th, "An invite to this rota", w), ""}
	out = append(out, servicesViewWrap(th.Accent, clean(o.inv.URL), w, 0)...)
	if o.lasts() {
		out = append(out, th.Muted.Render(servicesViewLine("expires in "+timeLeft(o.inv.Expires, o.e.now())+" · c copies it", w)))
	} else {
		out = append(out, th.Warn.Render(servicesViewLine("expired: esc closes it, and v asks for another", w)))
	}
	if len(o.qr) > 0 {
		fits := len(out)+1+len(o.qr) <= h
		for _, r := range o.qr {
			fits = fits && textWidth(r) <= w
		}
		if fits {
			out = append(append(out, ""), o.qr...)
		} else {
			out = append(out, th.Muted.Render(servicesViewLine("a larger terminal shows a QR code", w)))
		}
	}
	return strings.Join(servicesViewCut(out, h), "\n")
}
