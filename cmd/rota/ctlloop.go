package main

import (
	"encoding/json"
	"fmt"
	nethttp "net/http"
	"strings"
	"sync"
)

// Two held sessions attached into each other — inside A an attach to B,
// and inside B one to A — would each draw the other drawing itself: every
// byte A prints is printed by B, then by A again, without end. Options.Inside
// keeps an attach off the session it runs in, one level; the control socket
// keeps it off a loop of any length, since it is where every attach made
// inside a held session comes in, and it can place each one: the session its
// caller runs inside is known (heldSessionOf), and the session it shows is
// the one in its path.
//
// So the control socket keeps, while each such attach lasts, that the
// session it is made inside shows the one it is to. An attach that would
// close a loop, to a session that shows the one it is made inside already,
// through one attach or a chain of them, is refused before it is served. An
// attach made outside every held session, or by a caller that cannot be
// placed, is no part of a loop rota can see and is let through, as is one
// over SSH or from the page, which comes in elsewhere: a guard against a
// mistake, as the watch role inside a session is, not a wall.

// ctlInsideKey is where a connection's context keeps the held session its
// caller runs inside: a func() string, "" for none or for a caller that
// cannot be placed, asked once per connection.
type ctlInsideKey struct{}

// ctlLoopRefusal is what an attach that would close a loop is told: to,
// the session asked for, shows inside, the session the caller runs in,
// already. ctlSelfRefusal is what one to the session it is made inside is
// told, as rota run --attach tells it before it asks.
const (
	ctlLoopRefusal = "session %[1]s shows session %[2]s already, through an attach inside it; " +
		"attaching to %[1]s from inside %[2]s would feed both their own output without end"
	ctlSelfRefusal = "you are inside %s; attaching to it would feed it its own output"
)

// ctlLoops is which held session shows which, through the attaches made
// inside one to another on the control socket, each counted for as long as
// it is served.
type ctlLoops struct {
	mu    sync.Mutex
	shows map[ctlShow]int
}

// ctlShow is one session, from, showing another, to.
type ctlShow struct{ from, to string }

// guard serves next, refusing with 409 an attach that would close a loop.
func (g *ctlLoops) guard(next nethttp.Handler) nethttp.Handler {
	return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		to, attach := ctlAttachTo(r)
		inside := ""
		if f, ok := r.Context().Value(ctlInsideKey{}).(func() string); ok && attach {
			inside = f()
		}
		if inside == "" {
			next.ServeHTTP(w, r)
			return
		}
		if !g.add(inside, to) {
			msg := fmt.Sprintf(ctlLoopRefusal, to, inside)
			if to == inside {
				msg = fmt.Sprintf(ctlSelfRefusal, to)
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(nethttp.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
			return
		}
		defer g.remove(inside, to)
		next.ServeHTTP(w, r)
	})
}

// ctlAttachTo is the session r attaches to, when it is an attach: GET
// /v1/terminals/{id}/ws, or HEAD, which the API's mux routes there too and
// whose upgrade looks at no method.
func ctlAttachTo(r *nethttp.Request) (string, bool) {
	if r.Method != nethttp.MethodGet && r.Method != nethttp.MethodHead {
		return "", false
	}
	id, ok := strings.CutPrefix(r.URL.Path, "/v1/terminals/")
	if !ok {
		return "", false
	}
	if id, ok = strings.CutSuffix(id, "/ws"); !ok || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// add counts from showing to, unless to shows from already, itself or
// through others, or is from: then it says false and counts nothing.
func (g *ctlLoops) add(from, to string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reaches(to, from) {
		return false
	}
	if g.shows == nil {
		g.shows = map[ctlShow]int{}
	}
	g.shows[ctlShow{from, to}]++
	return true
}

// remove counts one less of from showing to.
func (g *ctlLoops) remove(from, to string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	k := ctlShow{from, to}
	if g.shows[k]--; g.shows[k] <= 0 {
		delete(g.shows, k)
	}
}

// reaches says whether a is b, or shows b through one show or more. Called
// with mu held.
func (g *ctlLoops) reaches(a, b string) bool {
	seen := map[string]bool{a: true}
	for next := []string{a}; len(next) > 0; {
		at := next[0]
		next = next[1:]
		if at == b {
			return true
		}
		for s := range g.shows {
			if s.from == at && !seen[s.to] {
				seen[s.to] = true
				next = append(next, s.to)
			}
		}
	}
	return false
}
