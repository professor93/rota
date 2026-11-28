package tui

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/wire"
)

// The Sessions tab's actions on a row (R15): attach, watch, resume, stop,
// forget and copy. Each one that reaches the daemon does it in a command,
// under its deadline (R27), and comes back as a message the tab hears in
// acted.

// The actions' deadlines (R27), and how soon after it started a session
// that ends is said to have ended at once (Review Focus 4).
const (
	sessionsActAttachWait = 10 * time.Second
	sessionsActResumeWait = 60 * time.Second
	sessionsActShortWait  = 10 * time.Second // stop and forget
	sessionsActAtOnce     = 10 * time.Second
	// sessionsActForgetAfter is how long a session this tab started is
	// watched for ending at once, at most, whatever the polls said.
	sessionsActForgetAfter = time.Minute
	// sessionsActHoldPolls is the hold on a session while this tab's own
	// resume of it is out: as many polls as it takes, since a session on its
	// way back can be missing from the list for up to 30 s.
	sessionsActHoldPolls = 1 << 20
)

// attachedMsg is an attach ended, or never begun: the session's id, the
// one line the attach ended with, and why it failed, if it did.
type attachedMsg struct {
	ID, Said string
	Err      error
}

// sessionsAct is what the actions keep between messages. attached is the
// session the terminal is handed to, or is being handed to: its preview is
// closed meanwhile (M19). out is each resume under way, by row key, and
// holding the session it holds listed. started is when each session this
// tab saw started or resumed began, which a poll that lists it ended
// within sessionsActAtOnce is said against; seen is when the tab heard of
// it, which lets it go.
type sessionsAct struct {
	attached string
	out      map[string]bool
	holding  string
	started  map[string]sessionsActStart
}

type sessionsActStart struct {
	from, seen time.Time
}

// sessionsActAnswer is an action's answer: key is the resume it ends in
// out ("" for none), poll asks for a poll and a conversations read (R14),
// and then is what to do next.
type sessionsActAnswer struct {
	key  string
	poll bool
	then []tea.Cmd
}

// sessionsActAttachment is an Attachment as it is handed the terminal. It
// is also an Attached, which is what the shell knows an attach by: over
// SSH it holds the shared input for an Attached, so the first key typed
// after the hand-off reaches the session (X2). Ended is read after Run
// returns; Code is -1, since Said is all an Attachment says of the end.
type sessionsActAttachment struct {
	Attachment
	name string
	err  error
}

func (a *sessionsActAttachment) Run() error {
	a.err = a.Attachment.Run()
	return a.err
}

func (a *sessionsActAttachment) Ended() AttachEnd {
	return AttachEnd{Session: a.name, Code: -1, Err: a.err}
}

// acted hears every message the tab hears, after the tab has taken it:
// where the actions' own answers (an attach's end, a stop or a forget
// answered) and each poll's sessionsMsg come back to them.
func (t *sessionsTab) acted(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case attachedMsg:
		return t.actAttachEnded(msg)
	case sessionsActAnswer:
		delete(t.act.out, msg.key)
		if msg.key == "s:"+t.act.holding {
			t.act.holding = ""
			if t.want != "" {
				t.wantPolls = min(t.wantPolls, sessionsWantPolls)
			}
		}
		cmds := slices.Clone(msg.then)
		if msg.poll {
			cmds = append(cmds, t.poll(), t.askConvs())
		}
		return tea.Batch(cmds...)
	case sessionChangedMsg:
		if s := msg.Session; s.ID != "" && sessionsLive(s) {
			if t.act.started == nil {
				t.act.started = map[string]sessionsActStart{}
			}
			now := t.e.now()
			from := now
			if !s.Started.IsZero() {
				from = s.Started
			}
			t.act.started[s.ID] = sessionsActStart{from: from, seen: now}
		}
	case sessionsMsg:
		if msg.Err != nil {
			return nil
		}
		if id := t.act.holding; id != "" {
			// The tab's own resume is still out: its session stays listed,
			// and selected, however many polls leave it out.
			t.want, t.wantPolls = id, sessionsActHoldPolls
		}
		return t.actEndedAtOnce()
	}
	return nil
}

// actEndedAtOnce says each session this tab saw started that a poll now lists
// as ended within sessionsActAtOnce of its start (Review Focus 4): its
// CLI most likely did not find its conversation.
func (t *sessionsTab) actEndedAtOnce() tea.Cmd {
	var cmds []tea.Cmd
	now := t.e.now()
	for id, st := range t.act.started {
		i := slices.IndexFunc(t.list, func(s client.Session) bool { return s.ID == id })
		if i < 0 {
			if now.Sub(st.seen) > sessionsActForgetAfter {
				delete(t.act.started, id)
			}
			continue
		}
		s := t.list[i]
		if s.Ended == nil {
			if now.Sub(st.seen) > sessionsActForgetAfter {
				delete(t.act.started, id)
			}
			continue
		}
		if d := s.Ended.Sub(st.from); d < 0 {
			continue // the record from before it started, from a poll under way then
		} else if d <= sessionsActAtOnce {
			exit := "no exit code"
			if s.Exit != nil {
				exit = "exit " + strconv.Itoa(*s.Exit)
			}
			cmds = append(cmds, toast(levelWarn, "%s ended right after it started (%s); its conversation may not be in this account's home",
				sessionsName(s), exit))
		}
		delete(t.act.started, id)
	}
	return tea.Batch(cmds...)
}

// attach hands the terminal to s, watching when watch is set. The preview
// is closed first, so the session does not count this TUI twice, and is
// opened again once the attach ends (M19): until then the tab says it
// follows s, so follow opens nothing. The session this TUI runs in is
// never attached to: it would be fed its own output, without end.
func (t *sessionsTab) attach(s client.Session, watch bool) tea.Cmd {
	b := t.e.o.Sessions
	if b == nil || s.ID == "" || t.act.attached != "" {
		return nil
	}
	if in := b.Defaults().Inside; in != "" && in == s.ID {
		return toast(levelWarn, "you are inside %s; attaching to it would feed it its own output", sessionsName(s))
	}
	t.act.attached = s.ID
	t.pv.close()
	t.following = s.ID
	id, name := s.ID, sessionsName(s)
	failed := func(err error) tea.Msg { return attachedMsg{ID: id, Err: err} }
	return t.e.callOr(sessionsActAttachWait, func(context.Context) tea.Msg {
		a, err := b.Attach(id, watch)
		switch {
		case err != nil:
			return failed(err)
		case a == nil:
			return failed(errors.New("there was nothing to attach to"))
		}
		x := &sessionsActAttachment{Attachment: a, name: name}
		return handOffMsg{Cmd: x, Done: func(err error) tea.Msg {
			return attachedMsg{ID: id, Said: x.Said(), Err: err}
		}}
	}, failed, nil)
}

// actAttachEnded is the terminal back: the preview opens again, the attach's
// last line is said, and the sessions are read.
func (t *sessionsTab) actAttachEnded(msg attachedMsg) tea.Cmd {
	if msg.ID != t.act.attached {
		return nil
	}
	t.act.attached = ""
	t.following = ""
	// One line: an attach that failed says why in its last line, and its
	// error is mostly that same sentence.
	var said tea.Cmd
	switch line := clean(msg.Said); {
	case msg.Err != nil && line != "":
		said = toast(levelErr, "%s", line)
	case msg.Err != nil:
		said = toast(levelErr, "%s", clean(msg.Err.Error()))
	case line != "":
		said = toast(levelInfo, "%s", line)
	}
	return tea.Batch(said, t.poll())
}

// resume starts a stopped session, or a conversation, again, at this
// terminal's size, and attaches (R15).
func (t *sessionsTab) resume(r sessRow) tea.Cmd {
	b := t.e.o.Sessions
	if b == nil || !t.e.control() {
		return nil
	}
	key := sessionsKey(r)
	if t.act.out[key] {
		return nil
	}
	if r.C != nil {
		return t.actResumeConversation(b, *r.C, key)
	}
	s := *r.S
	if sessionsLive(s) || !s.Resumable {
		return nil
	}
	t.actOut(key)
	t.act.holding = s.ID
	t.want, t.wantPolls = s.ID, sessionsActHoldPolls
	id, name, cols, rows := s.ID, sessionsName(s), t.e.width, t.e.height
	failed := func(err error) tea.Msg {
		return sessionsActAnswer{key: key, poll: true, then: []tea.Cmd{sessionsActRefused(name+" was not resumed", err)}}
	}
	return tea.Batch(toast(levelInfo, "resuming %s…", name), t.e.callOr(sessionsActResumeWait, func(ctx context.Context) tea.Msg {
		got, err := b.Resume(ctx, id, cols, rows)
		if err != nil {
			return failed(err)
		}
		return sessionsActAnswer{key: key, then: []tea.Cmd{func() tea.Msg {
			return sessionChangedMsg{Session: got, Attach: true, Said: "resumed " + name}
		}}}
	}, failed, nil))
}

// actResumeConversation starts a session on conversation c: on its own
// account, or for one in the shared home on the first claude account that
// keeps its conversations there (R12). An account that cannot take it now
// is not passed over for another by itself: m moves it, after asking
// (Q6 b, M21).
func (t *sessionsTab) actResumeConversation(b SessionBackend, c Conversation, key string) tea.Cmd {
	if c.Provider != "claude" {
		return nil
	}
	name := sessionsRowName(sessRow{C: &c})
	acct, listed := t.actAccount(c)
	if !listed {
		if len(t.e.list.Accounts) == 0 {
			return toast(levelInfo, "the accounts are not read yet; r resumes %s once they are", name)
		}
		if c.Account == 0 {
			return toast(levelWarn, "no claude account keeps its conversations in the shared home; m moves %s to an account", name)
		}
		acct = wire.Account{ID: c.Account, Name: c.Label}
	} else if state, spent := sessionsActSpent(acct, t.e.now()); spent {
		return toast(levelWarn, "#%d %s cannot take it now (%s); m moves it to another account",
			acct.ID, accountsLabel(acct), state)
	}
	t.actOut(key)
	n := NewSession{Account: acct.ID, Resume: c.ID, Cwd: c.Dir, Cols: t.e.width, Rows: t.e.height}
	store := b.Defaults().Store
	failed := func(err error) tea.Msg {
		return sessionsActAnswer{key: key, poll: true, then: []tea.Cmd{sessionsActRefused(name+" was not resumed", err)}}
	}
	daemon := func() tea.Cmd {
		return toast(levelInfo, "started the rota daemon for %s (control socket only; rota serve stop ends it)", clean(store))
	}
	return tea.Batch(toast(levelInfo, "resuming %s…", name), t.e.callOr(sessionsActResumeWait, func(ctx context.Context) tea.Msg {
		got, started, err := b.Create(ctx, n)
		if err != nil {
			// A daemon started for it is said even though the session
			// then did not start: it runs on.
			msg := failed(err).(sessionsActAnswer)
			if started {
				msg.then = append(msg.then, daemon())
			}
			return msg
		}
		then := []tea.Cmd{func() tea.Msg {
			return sessionChangedMsg{Session: got, Attach: true, Said: "resumed " + name}
		}}
		if started {
			then = append(then, daemon())
		}
		return sessionsActAnswer{key: key, then: then}
	}, failed, nil))
}

// actOut marks the resume of key as under way.
func (t *sessionsTab) actOut(key string) {
	if t.act.out == nil {
		t.act.out = map[string]bool{}
	}
	t.act.out[key] = true
}

// actAccount is the account conversation c resumes on: its own, or for one
// in the shared home the first claude account, in listing order, whose
// conversations are kept there. listed is false when there is none in the
// listing.
func (t *sessionsTab) actAccount(c Conversation) (wire.Account, bool) {
	for _, a := range t.e.list.Accounts {
		switch {
		case c.Account != 0 && a.ID == c.Account:
			return a, true
		case c.Account == 0 && a.Provider == "claude" && (a.Sessions == "" || a.Sessions == "shared"):
			return a, true
		}
	}
	return wire.Account{}, false
}

// sessionsActSpent says why a cannot start a session now, as the Accounts
// tab says it: dead, its login past its end, out of credit, limited, or
// over its threshold.
func sessionsActSpent(a wire.Account, now time.Time) (string, bool) {
	threshold := barsThreshold(a.Threshold)
	switch {
	case a.Status == rota.StatusReauth:
		return "dead", true
	case !barsTime(a.LoginUntil).IsZero() && !barsTime(a.LoginUntil).After(now):
		return "login ended", true
	case barsTime(a.NoCreditUntil).After(now):
		return "no credit", true
	case a.Status == rota.StatusLimited:
		return "limited", true
	case a.Metered && a.Percent >= float64(threshold):
		return "over its " + strconv.Itoa(threshold) + "%", true
	}
	return "", false
}

// stop asks first, then stops s.
func (t *sessionsTab) stop(s client.Session) overlay {
	b := t.e.o.Sessions
	if b == nil || !t.e.control() || !sessionsLive(s) {
		return overlayClosed()
	}
	e, id, name := t.e, s.ID, sessionsName(s)
	return newConfirm(e, "Stop "+name+"?", "Its CLI is sent a hangup. A worktree it used is left as it is.", func() tea.Cmd {
		failed := func(err error) tea.Msg {
			return sessionsActAnswer{poll: true, then: []tea.Cmd{sessionsActRefused(name+" was not stopped", err)}}
		}
		return e.callOr(sessionsActShortWait, func(ctx context.Context) tea.Msg {
			if err := b.Stop(ctx, id); err != nil {
				return failed(err)
			}
			return sessionsActAnswer{poll: true, then: []tea.Cmd{toast(levelInfo, "stopped %s", name)}}
		}, failed, nil)
	})
}

// forget asks first, then forgets s's record. A session on its way back
// (resuming) is not forgotten: the daemon would refuse it.
func (t *sessionsTab) forget(s client.Session) overlay {
	b := t.e.o.Sessions
	if b == nil || !t.e.control() || sessionsLive(s) || s.State == "resuming" {
		return overlayClosed()
	}
	e, id, name := t.e, s.ID, sessionsName(s)
	body := "Its record goes; the conversation stays in the account's home"
	switch {
	case s.Conversation == "":
		body = "Its record goes."
	case s.Provider == "claude":
		body += ", and rota run " + strconv.Itoa(s.Account) + " --resume " + clean(s.Conversation) + " still resumes it."
	default:
		body += "."
	}
	return newConfirm(e, "Forget "+name+"?", body, func() tea.Cmd {
		failed := func(err error) tea.Msg {
			// moving: the daemon is resuming it. Any other refusal, a
			// record it cannot read among them, is said in its words.
			var no *client.Refusal
			if errors.As(err, &no) && no.Status == http.StatusConflict && no.Reason == "moving" {
				return sessionsActAnswer{poll: true, then: []tea.Cmd{toast(levelWarn, "%s is being resumed; it was not forgotten", name)}}
			}
			return sessionsActAnswer{poll: true, then: []tea.Cmd{sessionsActRefused(name+" was not forgotten", err)}}
		}
		return e.callOr(sessionsActShortWait, func(ctx context.Context) tea.Msg {
			if err := b.Forget(ctx, id); err != nil {
				return failed(err)
			}
			return sessionsActAnswer{poll: true, then: []tea.Cmd{toast(levelInfo, "forgot %s", name)}}
		}, failed, nil)
	})
}

// copyPath copies the folder s's conversation lives in: its worktree's,
// else its own. A path that is not UTF-8, or holds what a terminal acts on
// (a newline, an escape, any control character) or a bidirectional
// control, is not copied: pasted into a shell, a newline runs what follows,
// and a bidirectional control makes the path read otherwise than what
// runs. Any other character, an emoji or a ZWJ sequence a folder may be
// named with among them, is copied as it is.
func (t *sessionsTab) copyPath(s client.Session) tea.Cmd {
	path := sessionsFolder(s)
	switch {
	case path == "":
		return nil
	case !utf8.ValidString(path) || strings.ContainsFunc(path, sessionsActUnsafe):
		return toast(levelWarn, "the folder's path holds characters a terminal acts on; it was not copied")
	}
	return tea.Batch(copyText(path), toast(levelInfo, "copied %s", clean(path)))
}

// sessionsActUnsafe says r is not copied in a path: a control character
// (Cc), or a bidirectional control (ALM, LRM, RLM, the embeddings and
// overrides LRE to RLO, and the isolates LRI to PDI).
func sessionsActUnsafe(r rune) bool {
	switch {
	case unicode.IsControl(r), r == 0x061c, r == 0x200e, r == 0x200f,
		r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// sessionsActRefused says what failed and why, in the daemon's own words
// when it refused, cleaned.
func sessionsActRefused(what string, err error) tea.Cmd {
	level := levelErr
	var no *client.Refusal
	if errors.As(err, &no) {
		level = levelWarn
	}
	return toast(level, "%s: %s", clean(what), clean(err.Error()))
}
