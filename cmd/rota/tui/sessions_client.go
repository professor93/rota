package tui

import (
	"context"
	"errors"
	"net/http"

	"github.com/professor93/rota/cmd/rota/client"
)

// SessionsConfig is what NewSessions reaches held sessions through.
//
// API is an HTTP client for the accounts-level reads, whose every request
// reaches rota's API whatever its host: the in-process server's client
// locally, the SSH user's over SSH. Nil means the conversations cannot be
// read here.
//
// Dial reaches the daemon. With start set it may start one where none runs,
// and started says it did; without it, no daemon is client.ErrNoDaemon.
// Only Create dials with start. Nil means no daemon can be reached.
//
// Attach makes phase 2's attach to a session on c, the command to hand the
// terminal to; watch attaches without the keyboard. Nil means attaching is
// not offered here.
//
// Env is the caller's environment, filtered as `rota run --detach` filters
// it, which a session starts, resumes or moves with in place of the
// daemon's. The daemon takes it only over its control socket, so nil, which
// sends none, is the setting everywhere else.
//
// Defaults is what Defaults answers.
type SessionsConfig struct {
	API      *http.Client
	Dial     func(start bool) (c *client.Client, started bool, err error)
	Attach   func(c *client.Client, id string, watch bool) Attachment
	Env      func() []string
	Defaults Defaults
}

// NewSessions is the SessionBackend over the daemon's client: the one
// implementation there is, since Watch answers this package's termStream.
//
// The daemon's client takes no context, so each call is made aside and
// given up on once its context ends: the request itself then ends within
// the client's own deadline, and a watch it opened meanwhile is closed.
func NewSessions(cfg SessionsConfig) SessionBackend {
	return &sessionsClient{cfg: cfg}
}

// sessionsClient is NewSessions' backend.
type sessionsClient struct {
	cfg SessionsConfig
}

// sessionsClientNoAttach is the answer where no attach is offered.
var sessionsClientNoAttach = errors.New("attaching to a held session is not offered here")

// sessionsClientNoAPI is the answer where the accounts cannot be read.
var sessionsClientNoAPI = errors.New("the conversations cannot be read from here")

// sessionsClientAccountsPath is the listing the conversations come from:
// each account's ten most recent.
const sessionsClientAccountsPath = "/v1/accounts?sessions=1&recent=10"

// dial is the running daemon, never one started for the asking.
func (b *sessionsClient) dial() (*client.Client, error) {
	if b.cfg.Dial == nil {
		return nil, client.ErrNoDaemon
	}
	c, _, err := b.cfg.Dial(false)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// env is the environment a session is started with, or nil for the
// daemon's.
func (b *sessionsClient) env() []string {
	if b.cfg.Env == nil {
		return nil
	}
	return b.cfg.Env()
}

func (b *sessionsClient) Sessions(ctx context.Context) ([]client.Session, error) {
	return sessionsClientWithin(ctx, nil, func() ([]client.Session, error) {
		c, err := b.dial()
		if err != nil {
			return nil, err
		}
		return c.List()
	})
}

func (b *sessionsClient) Conversations(ctx context.Context) ([]Conversation, error) {
	if b.cfg.API == nil {
		return nil, sessionsClientNoAPI
	}
	// The host is no place: the client's every request reaches rota.
	api := &backendHTTP{hc: b.cfg.API, base: "http://rota"}
	var doc struct {
		Sessions []Conversation `json:"sessions"`
	}
	if err := api.call(ctx, http.MethodGet, sessionsClientAccountsPath, nil, &doc); err != nil {
		return nil, err
	}
	return doc.Sessions, nil
}

func (b *sessionsClient) Create(ctx context.Context, n NewSession) (client.Session, bool, error) {
	type made struct {
		s       client.Session
		started bool
	}
	m, err := sessionsClientWithin(ctx, nil, func() (made, error) {
		if b.cfg.Dial == nil {
			return made{}, client.ErrNoDaemon
		}
		c, started, err := b.cfg.Dial(true)
		if err != nil {
			return made{started: started}, err
		}
		r := client.Create{Account: n.Account, Cwd: n.Cwd, Label: n.Label, Resume: n.Resume,
			RemoteControl: n.RemoteControl, Env: b.env()}
		r.Cols, r.Rows = sessionsClientSize(n.Cols, n.Rows)
		if n.Worktree {
			r.Args = []string{"--worktree"}
		}
		s, err := c.Create(r)
		return made{s, started}, err
	})
	return m.s, m.started, err
}

func (b *sessionsClient) Resume(ctx context.Context, id string, cols, rows int) (client.Session, error) {
	ch := client.Change{Resume: true, Env: b.env()}
	ch.Cols, ch.Rows = sessionsClientSize(cols, rows)
	return b.change(ctx, id, ch)
}

func (b *sessionsClient) Move(ctx context.Context, id string, account int, confirm bool, cols, rows int) (client.Session, error) {
	ch := client.Change{Account: account, Confirm: confirm, Env: b.env()}
	ch.Cols, ch.Rows = sessionsClientSize(cols, rows)
	return b.change(ctx, id, ch)
}

func (b *sessionsClient) Forget(ctx context.Context, id string) error {
	_, err := b.change(ctx, id, client.Change{Forget: true})
	return err
}

// change is one PATCH of a held session.
func (b *sessionsClient) change(ctx context.Context, id string, ch client.Change) (client.Session, error) {
	return sessionsClientWithin(ctx, nil, func() (client.Session, error) {
		c, err := b.dial()
		if err != nil {
			return client.Session{}, err
		}
		return c.Change(id, ch)
	})
}

func (b *sessionsClient) Stop(ctx context.Context, id string) error {
	_, err := sessionsClientWithin(ctx, nil, func() (struct{}, error) {
		c, err := b.dial()
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, c.Stop(id)
	})
	return err
}

func (b *sessionsClient) Watch(ctx context.Context, id string) (termStream, error) {
	t, err := sessionsClientWithin(ctx, func(t *client.Term) { t.Close() }, func() (*client.Term, error) {
		c, err := b.dial()
		if err != nil {
			return nil, err
		}
		return c.Attach(id, true)
	})
	if err != nil {
		// Never a nil *client.Term inside a termStream that is not nil.
		return nil, err
	}
	return t, nil
}

func (b *sessionsClient) Attach(id string, watch bool) (Attachment, error) {
	if b.cfg.Attach == nil {
		return nil, sessionsClientNoAttach
	}
	c, err := b.dial()
	if err != nil {
		return nil, err
	}
	return b.cfg.Attach(c, id, watch), nil
}

func (b *sessionsClient) Defaults() Defaults { return b.cfg.Defaults }

// sessionsClientSize is a size as the daemon takes one. A side that is not
// positive is 0, which is left out of the request, and the daemon then
// chooses; one past what a terminal can be is the most it can.
func sessionsClientSize(cols, rows int) (uint16, uint16) {
	side := func(n int) uint16 {
		switch {
		case n <= 0:
			return 0
		case n > 0xffff:
			return 0xffff
		}
		return uint16(n)
	}
	return side(cols), side(rows)
}

// sessionsClientWithin is f's answer, or ctx's error once ctx ends first.
// f is then left to finish on its own, and drop, when set, is handed what it
// made after all, so that nothing it opened is left open.
func sessionsClientWithin[T any](ctx context.Context, drop func(T), f func() (T, error)) (T, error) {
	var none T
	if err := ctx.Err(); err != nil {
		return none, err
	}
	type answer struct {
		v   T
		err error
	}
	got := make(chan answer, 1)
	go func() {
		v, err := f()
		got <- answer{v, err}
	}()
	select {
	case a := <-got:
		return a.v, a.err
	case <-ctx.Done():
		if drop != nil {
			go func() {
				if a := <-got; a.err == nil {
					drop(a.v)
				}
			}()
		}
		return none, ctx.Err()
	}
}
