package main

import (
	"context"
	"encoding/json"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ctlLoopRig is a guard over a handler that holds every attach open until
// it is let go, as the API holds a WebSocket for its life, and answers
// anything else at once.
type ctlLoopRig struct {
	t    *testing.T
	h    nethttp.Handler
	open chan struct{} // an attach has begun to be served
}

func newCtlLoopRig(t *testing.T) *ctlLoopRig {
	// Buffered, so an attach refused wrongly is served and fails the test
	// rather than hanging it.
	r := &ctlLoopRig{t: t, open: make(chan struct{}, 8)}
	r.h = new(ctlLoops).guard(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, req *nethttp.Request) {
		if strings.HasSuffix(req.URL.Path, "/ws") {
			r.open <- struct{}{}
			<-req.Context().Done()
		}
		w.WriteHeader(nethttp.StatusOK)
	}))
	return r
}

// ctlFrom is a request's context for a caller inside the held session
// inside, "" for one outside every held session.
func ctlFrom(inside string) context.Context {
	return context.WithValue(context.Background(), ctlInsideKey{}, func() string { return inside })
}

// attach attaches from inside to the session to, and holds it open until
// the returned func is called. It fails the test unless it was served.
func (r *ctlLoopRig) attach(inside, to string) (leave func()) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(ctlFrom(inside))
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		r.h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/terminals/"+to+"/ws", nil).WithContext(ctx))
		done <- w.Code
	}()
	select {
	case <-r.open:
	case code := <-done:
		cancel()
		r.t.Fatalf("inside %q, the attach to %s was answered %d, want it served", inside, to, code)
	case <-time.After(5 * time.Second):
		r.t.Fatalf("inside %q, the attach to %s was never served", inside, to)
	}
	return func() {
		cancel()
		<-done
	}
}

// refused says what an attach from inside to the session to was told, or
// fails the test unless it was a 409.
func (r *ctlLoopRig) refused(inside, to string) string {
	r.t.Helper()
	// One served instead is held only a moment.
	ctx, cancel := context.WithTimeout(ctlFrom(inside), 100*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/terminals/"+to+"/ws", nil).WithContext(ctx))
	if w.Code != nethttp.StatusConflict {
		r.t.Fatalf("inside %q, the attach to %s was answered %d, want 409", inside, to, w.Code)
	}
	var doc struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		r.t.Fatalf("the refusal %q is not JSON: %v", w.Body, err)
	}
	return doc.Error
}

// TestTwoSessionsAttachedIntoEachOtherAreRefused: inside a an attach to b
// is served; inside b one to a would show each the other without end, and
// is refused in words, as is any attach that would close a longer loop, or
// one to the session it is made inside. An attach that closes no loop, one
// made outside every held session, and what is not an attach, are served,
// and once an attach ends it is no part of a loop.
func TestTwoSessionsAttachedIntoEachOtherAreRefused(t *testing.T) {
	r := newCtlLoopRig(t)
	leaveAB := r.attach("a", "b")
	if got, want := r.refused("b", "a"), "session a shows session b already, through an attach inside it; "+
		"attaching to a from inside b would feed both their own output without end"; got != want {
		t.Errorf("the refusal says %q, want %q", got, want)
	}
	// HEAD is routed to the attach as GET is, and refused the same.
	w := httptest.NewRecorder()
	head := httptest.NewRequest("HEAD", "/v1/terminals/a/ws", nil).WithContext(ctlFrom("b"))
	if r.h.ServeHTTP(w, head); w.Code != nethttp.StatusConflict {
		t.Errorf("HEAD of the attach inside b to a was answered %d, want 409", w.Code)
	}
	// A longer loop: c shows a, which shows b; inside b, c is refused.
	leaveCA := r.attach("c", "a")
	r.refused("b", "c")
	if got, want := r.refused("a", "a"), "you are inside a; attaching to it would feed it its own output"; got != want {
		t.Errorf("the refusal inside itself says %q, want %q", got, want)
	}
	// No loop: a second attach inside a to b, one inside b to d, and one
	// from outside every held session to a.
	leaveAB2 := r.attach("a", "b")
	leaveBD := r.attach("b", "d")
	leaveOut := r.attach("", "a")
	// What is not an attach is not looked at.
	for _, path := range []string{"/v1/terminals/a", "/v1/terminals/a/messages", "/v1/terminals"} {
		w := httptest.NewRecorder()
		r.h.ServeHTTP(w, httptest.NewRequest("GET", path, nil).WithContext(ctlFrom("b")))
		if w.Code != nethttp.StatusOK {
			t.Errorf("GET %s inside b was answered %d", path, w.Code)
		}
	}
	// A connection that says nothing of where it runs is let through.
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		r.h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/terminals/a/ws", nil).WithContext(ctx))
	}()
	select {
	case <-r.open:
	case <-time.After(5 * time.Second):
		t.Fatal("an attach whose connection says nothing was not served")
	}
	cancel()
	<-served
	// a shows b twice: once both have ended, and while c shows a and b
	// shows d, b may show a.
	leaveAB()
	r.refused("b", "a")
	leaveAB2()
	leaveBA := r.attach("b", "a")
	// And now a may not show b; c may, since b shows nothing that shows c.
	r.refused("a", "b")
	r.attach("c", "b")()
	leaveBA()
	leaveCA()
	leaveBD()
	leaveOut()
}
