// Package sshd is rota's SSH server, on golang.org/x/crypto/ssh and nothing
// in between. It admits the public keys server.toml lists and nothing else:
// no password, no keyboard-interactive, three tries. A signed-in connection
// may open session channels alone, and a session runs one command from a
// fixed list (commands), reaching the API as the person the key belongs to
// through Options.Handler. Nothing is forwarded, no agent and no subsystem
// is served, and no environment but TERM is taken.
//
// A peer that has not signed in costs a bounded share of the server and
// learns nothing but that it is an SSH server: the version string names no
// version, a refusal says only which methods there are, and the log names
// a key by its fingerprint and never by the key. The server runs inside
// the daemon, so a panic anywhere in a connection ends that connection and
// nothing else.
package sshd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/professor93/rota/api"
	"github.com/professor93/rota/cmd/rota/attach"
	"github.com/professor93/rota/cmd/rota/client"
)

// User is one [[users]] entry that lists ssh_keys: its name, its role, and
// its keys as authorized_keys lines.
type User struct {
	Name string
	Role api.Role
	Keys []string
}

// Options is what a server is started with.
type Options struct {
	// Listen is the address to bind, as net.Listen takes it.
	Listen string
	// HostKey is the host key's absolute path. With NewHostKey, an ed25519
	// key is made there when there is none; without it, the file must exist.
	HostKey    string
	NewHostKey bool
	// Users are the people who may sign in, each by one of their keys.
	Users []User
	// Handler gives the API as one person: the server's LocalHandler.
	Handler func(p *api.Principal) http.Handler
	// Log is where sign-ins, refusals and commands are said; nil is nowhere.
	Log *slog.Logger
	// Key is the chord's key, zero meaning Ctrl-\. Taught is each attach's
	// Options.Teach: asked before an attach shows a session, it says true
	// for a person still to be shown the chord, and records them as shown,
	// as attach.TaughtFile does; nil shows nobody. Both are handed to each
	// Channel.
	Key    byte
	Taught func(person string) bool
	// TUI, when set, is what a bare `ssh host` on a terminal runs. It must
	// return once ctx is done, which it is when the person's channel or
	// connection closes and when the server stops: Close waits for it.
	TUI func(ctx context.Context, s TUISession) error
	// CloseWait, when above zero, stands in for sshdCloseWait in Close: the
	// bound on how long the commands running are given to end before each
	// connection is cut. Zero is the usual second; only a test sets it.
	CloseWait time.Duration
}

// TUISession is what Options.TUI is given: the person's terminal, its TERM
// (Env holds only TERM=…) and size, its resizes, a client for the API as
// that person, and the chord's key. Taught is each attach's Options.Teach,
// as Options.Taught is: true for a person still to be shown the chord,
// recording them as shown.
//
// Slot is taken before each attach the TUI makes and given back after it,
// by calling done: an attach keeps a copy of a session's screen in the
// daemon, so a TUI's attaches count against the same places an `ssh host
// attach` does. Its error is the sentence to show.
//
// In is the one reader of what the person types (a pump), which every
// receiver of it shares, one at a time, so that nothing typed is lost or
// reordered as the terminal goes from the TUI to an attach and back. Beside
// Read it has the methods
//
//	Input() <-chan []byte // each chunk typed, for an attach
//	Hold()                // end a waiting Read with io.EOF, taking nothing, until Resume
//	Resume()              // let Reads go on
//
// Before the TUI hands the terminal to an attach, it calls Hold; the attach
// receives on Input (attach.Command takes as stdin a file, a pump such as
// this one, or nil, and refuses anything else); and once the attach has
// returned the TUI calls Resume and reads again. A Read must never be
// waiting while an attach runs: it would take the attach's first key.
//
// With Bubble Tea, where each goes is fixed (measured with v2.1.1):
//   - Hold in Update, right before returning the tea.Exec of the attach,
//     never inside the exec command: by then Bubble Tea has only marked its
//     reader cancelled, its Read still waits here, and the key it takes is
//     dropped.
//   - Resume at the end of the exec command's own Run, after the attach has
//     returned: never at Run's start, which hands the attach's keys back to
//     Bubble Tea's Read, and never in tea.Exec's callback, which comes after
//     Bubble Tea has started reading again, so its first Read meets the hold,
//     ends with io.EOF and leaves the TUI deaf.
type TUISession struct {
	In         io.Reader
	Out        io.Writer
	Env        []string
	Cols, Rows int
	Resize     <-chan [2]int
	Client     *client.Client
	Key        byte
	Taught     func(person string) bool
	Slot       func() (done func(), err error)
}

// Timings, test knobs both: how long a connection has to sign in, and how
// often a signed-in one is asked whether it is still there.
var (
	handshakeWait  = 20 * time.Second
	keepaliveEvery = 30 * time.Second
)

// The limits (Ruling 7): connections still signing in, connections open,
// session channels on one connection, and bytes in one command line.
const (
	maxUnauthed = 32
	maxConns    = 64
	maxChannels = 8
	maxLine     = 4096
)

// More limits. One address may hold only a share of the connections still
// signing in, so a peer that opens them and says nothing cannot shut out
// everybody else. And each attach keeps a copy of a session's screen in the
// daemon, up to about 52 MB, so the server holds at most maxAttaches of
// them, and one connection at most maxAttachesPerConn; Channel.slot is how
// an attach takes its place.
const (
	maxUnauthedPerAddr = 8
	maxAttaches        = 16
	maxAttachesPerConn = 2
)

// sshdCloseWait is how long Close gives the commands running, told by their
// context, to end and say so on their channels, an attach its last line and
// every command its exit-status, and each client to close its channel in
// answer, which says it has all of that, before each connection is cut. It
// bounds the cut only: Close still returns once every command has. A test
// knob.
var sshdCloseWait = time.Second

// sshdStopping is why a command's context ends when the server stops, which
// an attach says in its last line.
var sshdStopping = errors.New("the SSH server is stopping")

// sshdPeer is the address a connection's share of the unauthenticated
// places is counted by: its host, whatever its port, and for IPv6 its /64,
// which is what one host is given. A test knob.
var sshdPeer = func(a net.Addr) string {
	var ip net.IP
	if t, ok := a.(*net.TCPAddr); ok {
		ip = t.IP
	} else if host, _, err := net.SplitHostPort(a.String()); err == nil {
		ip = net.ParseIP(host)
		if ip == nil {
			return host
		}
	} else {
		return a.String()
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// Server is one SSH listener and the connections it has taken.
type Server struct {
	o        Options
	log      *slog.Logger
	ln       net.Listener
	key      ssh.Signer
	fp       string
	known    map[string]int     // a key's wire form → its person's index in o.Users
	commands map[string]command // commands when it started
	wait     time.Duration      // handshakeWait when it started
	every    time.Duration      // keepaliveEvery when it started
	idle     time.Duration      // sshdIdleWait when it started
	refusing time.Duration      // limitsRefusedEvery when it started
	closing  time.Duration      // Options.CloseWait, or sshdCloseWait when it started
	peer     func(net.Addr) string
	ctx      context.Context
	cancel   context.CancelCauseFunc
	busy     atomic.Int64 // channels with a command whose client has yet to close them

	mu       sync.Mutex
	closed   bool
	conns    map[net.Conn]struct{}
	unauthed int
	peers    map[string]int // unauthenticated connections by sshdPeer
	wg       sync.WaitGroup
	limits   // the signed-in shares, under mu
}

// Listen checks every person's keys, loads or makes the host key, and only
// then binds, so a refused start leaves nothing listening. The commands are
// the ones registered when it is called.
func Listen(o Options) (*Server, error) {
	known, err := keysParse(o.Users)
	if err != nil {
		return nil, err
	}
	key, err := hostkeyLoad(o.HostKey, o.NewHostKey)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", o.Listen)
	if err != nil {
		return nil, err
	}
	o.Users = slices.Clone(o.Users)
	if o.Key == 0 {
		o.Key = attach.DefaultKey
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	closing := sshdCloseWait
	if o.CloseWait > 0 {
		closing = o.CloseWait
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	return &Server{
		o: o, log: log, ln: ln, key: key, fp: ssh.FingerprintSHA256(key.PublicKey()),
		known: known, commands: maps.Clone(commands),
		wait: handshakeWait, every: keepaliveEvery, idle: sshdIdleWait, refusing: limitsRefusedEvery, closing: closing,
		peer: sshdPeer, ctx: ctx, cancel: cancel,
		conns: map[net.Conn]struct{}{}, peers: map[string]int{}, limits: limitsNew(),
	}, nil
}

// Addr is the address the server listens on.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Fingerprint is the host key's SHA256 fingerprint, as ssh prints it.
func (s *Server) Fingerprint() string { return s.fp }

// Serve takes connections until Close, and then returns nil. A connection
// past maxConns open, past maxUnauthed still signing in, or past
// maxUnauthedPerAddr from its address, is closed as soon as it is taken,
// before a byte is written to it.
func (s *Server) Serve() error {
	var delay time.Duration
	for {
		nc, err := s.ln.Accept()
		if err != nil {
			if s.sshdClosed() {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			// Out of file descriptors, say: wait, rather than spin.
			delay = min(max(2*delay, 5*time.Millisecond), time.Second)
			time.Sleep(delay)
			continue
		}
		delay = 0
		peer := s.peer(nc.RemoteAddr())
		s.mu.Lock()
		if s.closed || len(s.conns) >= maxConns || s.unauthed >= maxUnauthed || s.peers[peer] >= maxUnauthedPerAddr {
			s.mu.Unlock()
			nc.Close()
			continue
		}
		s.conns[nc] = struct{}{}
		s.unauthed++
		s.peers[peer]++
		s.wg.Add(1)
		s.mu.Unlock()
		go s.sshdServe(nc, peer)
	}
}

// Close stops listening, tells every command by its context that the
// server is stopping, and gives them up to sshdCloseWait to end, say so on
// their channels (an attach ends lost, with its line) and have each client
// close its channel in answer. Then it cuts every connection, and returns
// once every connection's goroutines have: the wait bounds the cut, not a
// command that will not end.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.wg.Wait()
		return nil
	}
	s.closed = true
	err := s.ln.Close()
	s.cancel(sshdStopping)
	s.mu.Unlock()
	for until := time.Now().Add(s.closing); s.busy.Load() > 0 && time.Now().Before(until); {
		time.Sleep(5 * time.Millisecond)
	}
	s.mu.Lock()
	for nc := range s.conns {
		nc.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
	return err
}

func (s *Server) sshdClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// sshdRecover, deferred directly, turns a panic into one log line with its
// stack and the end of the connection end closes; the daemon carries on.
func (s *Server) sshdRecover(end func()) {
	v := recover()
	if v == nil {
		return
	}
	s.log.Error("ssh panic", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
	if end != nil {
		end()
	}
}
