package sshd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/professor93/rota/api"
)

// One connection, from the handshake to its end: what it may negotiate, how
// it signs in, the channels it opens and the commands they run, and the
// questions that keep it, or stop keeping it, open.

// sshdIdleWait is how long a signed-in connection may sit with no command
// running before it is closed: answering keepalives, or holding a channel
// that never asks for anything, is not using a place. A test knob.
var sshdIdleWait = 60 * time.Second

// sshdKeepalives is how many keepalive intervals may pass with one
// unanswered before the connection is closed.
const sshdKeepalives = 3

// sshdOffered is how many refused keys' fingerprints a refusal names.
const sshdOffered = 3

// sshdKeyExchanges are the key exchanges the server takes: elliptic curves
// and ML-KEM, and none of the finite-field Diffie-Hellman groups, which cost
// the server the most for a peer that has not signed in.
var sshdKeyExchanges = []string{
	ssh.KeyExchangeMLKEM768X25519,
	ssh.KeyExchangeCurve25519, "curve25519-sha256@libssh.org",
	ssh.KeyExchangeECDHP256, ssh.KeyExchangeECDHP384, ssh.KeyExchangeECDHP521,
}

// sshdMACs are the MACs a cipher that is not an AEAD may use: SHA-2 alone,
// never SHA-1 and never one cut to 96 bits.
var sshdMACs = []string{ssh.HMACSHA256ETM, ssh.HMACSHA512ETM, ssh.HMACSHA256, ssh.HMACSHA512}

// sshdConn is one signed-in connection, as its channels need it.
type sshdConn struct {
	s       *Server
	sc      *ssh.ServerConn
	user    User
	login   string
	handler http.Handler

	mu       sync.Mutex
	channels int // open
	running  int // running a command
	attached int
	ended    bool
	idle     *time.Timer
}

// sshdConfig is the server's configuration for one connection: offered
// gathers the fingerprints of the keys it refused. The person and the key
// that signed in are carried only in the Permissions the accepting callback
// returns, which the library hands back for the key whose signature it
// checked.
func (s *Server) sshdConfig(offered *[]string) *ssh.ServerConfig {
	c := &ssh.ServerConfig{
		Config:                  ssh.Config{KeyExchanges: sshdKeyExchanges, MACs: sshdMACs},
		MaxAuthTries:            3,
		ServerVersion:           "SSH-2.0-rota",
		PublicKeyAuthAlgorithms: keysAlgorithms,
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			fp := ssh.FingerprintSHA256(k)
			if ui, ok := s.known[string(k.Marshal())]; ok {
				return &ssh.Permissions{Extensions: map[string]string{
					"rota-user": s.o.Users[ui].Name, "rota-fp": fp,
				}}, nil
			}
			if len(*offered) < sshdOffered && !slices.Contains(*offered, fp) {
				*offered = append(*offered, fp)
			}
			return nil, errors.New("no")
		},
	}
	c.AddHostKey(s.key)
	return c
}

// sshdServe is one connection, from the handshake to its end.
func (s *Server) sshdServe(nc net.Conn, peer string) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, nc)
		s.mu.Unlock()
		nc.Close()
	}()
	// The place it holds among those signing in is given back once, after
	// the handshake, or by this if the handshake panics.
	var signedIn sync.Once
	giveBack := func() {
		signedIn.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.unauthed--
			if s.peers[peer]--; s.peers[peer] <= 0 {
				delete(s.peers, peer)
			}
		})
	}
	defer giveBack()
	defer s.sshdRecover(nil)
	addr := nc.RemoteAddr().String()
	var offered []string
	_ = nc.SetDeadline(time.Now().Add(s.wait))
	sc, chans, reqs, err := ssh.NewServerConn(nc, s.sshdConfig(&offered))
	giveBack()
	if err != nil {
		if !s.sshdClosed() {
			s.limitsRefused(peer, "addr", addr, "fingerprints", offered)
		}
		return
	}
	defer sc.Close()
	_ = nc.SetDeadline(time.Time{})

	ext := sc.Permissions.Extensions
	u := s.sshdUser(ext["rota-user"])
	leave, why := s.limitsAdmit(u)
	if why != "" {
		s.limitsRefused(peer, "addr", addr, "name", u.Name, "fingerprint", ext["rota-fp"], "reason", why)
		return
	}
	defer leave()

	c := &sshdConn{s: s, sc: sc, user: u, login: sc.User()}
	c.idle = time.AfterFunc(s.idle, func() { sc.Close() })
	ctx, cancel := context.WithCancel(s.ctx)
	var wg sync.WaitGroup
	// Registered before anything that may panic, so a panic still waits for
	// this connection's goroutines before the server counts it gone.
	defer func() {
		cancel()
		sc.Close()
		c.mu.Lock()
		c.ended = true
		c.idle.Stop()
		c.mu.Unlock()
		wg.Wait()
		s.log.Info("ssh signed out", "name", u.Name)
	}()
	s.log.Info("ssh signed in", "name", u.Name, "login", sshdLogin(c.login), "fingerprint", ext["rota-fp"], "addr", addr)
	if s.o.Handler != nil {
		c.handler = s.o.Handler(&api.Principal{Name: u.Name, Role: u.Role, Via: "user"})
	}
	end := func() { sc.Close() }
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer s.sshdRecover(end)
		// The client's own keepalives are answered; anything else it asks of
		// the connection, forwarding first of all, is refused.
		for r := range reqs {
			if r.WantReply {
				_ = r.Reply(r.Type == "keepalive@openssh.com", nil)
			}
		}
	}()
	go func() {
		defer wg.Done()
		defer s.sshdRecover(end)
		s.sshdKeepalive(ctx, sc, &wg)
	}()
	for nch := range chans {
		if nch.ChannelType() != "session" {
			_ = nch.Reject(ssh.Prohibited, "rota opens session channels alone")
			continue
		}
		if !c.sshdOpen() {
			_ = nch.Reject(ssh.ResourceShortage, fmt.Sprintf("rota opens at most %d sessions on one connection", maxChannels))
			continue
		}
		ch, creqs, err := nch.Accept()
		if err != nil {
			c.sshdShut()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer c.sshdShut()
			defer s.sshdRecover(end)
			channelServe(ctx, c, ch, creqs)
		}()
	}
}

// sshdOpen counts a channel open, if there is room for it.
func (c *sshdConn) sshdOpen() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.channels >= maxChannels {
		return false
	}
	c.channels++
	return true
}

// sshdShut counts a channel closed.
func (c *sshdConn) sshdShut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.channels--
}

// sshdBusy counts a command started, which stops the idle clock, and which
// a closing server waits for until the client has closed its channel
// (channelServe gives it back then).
func (c *sshdConn) sshdBusy() {
	c.s.busy.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running++
	c.idle.Stop()
}

// sshdRest counts a command ended, and starts the idle clock when it was
// the last running, unless the connection has ended meanwhile.
func (c *sshdConn) sshdRest() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running--; c.running == 0 && !c.ended {
		c.idle.Reset(c.s.idle)
	}
}

// sshdUser is the person a sign-in named.
func (s *Server) sshdUser(name string) User {
	for _, u := range s.o.Users {
		if u.Name == name {
			return u
		}
	}
	return User{Name: name, Role: api.RoleWatch}
}

// sshdKeepalive asks the client every s.every whether it is there, one
// question at a time, and closes the connection once sshdKeepalives
// intervals have passed with a question unanswered. A refusal is an answer:
// the client is there.
func (s *Server) sshdKeepalive(ctx context.Context, sc *ssh.ServerConn, wg *sync.WaitGroup) {
	t := time.NewTicker(s.every)
	defer t.Stop()
	answered := make(chan struct{}, 1)
	asking, missed := false, 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-answered:
			asking, missed = false, 0
		case <-t.C:
			if !asking {
				asking = true
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer s.sshdRecover(func() { sc.Close() })
					if _, _, err := sc.SendRequest("keepalive@openssh.com", true, nil); err == nil {
						answered <- struct{}{}
					}
				}()
				continue
			}
			if missed++; missed >= sshdKeepalives {
				sc.Close()
				return
			}
		}
	}
}

// sshdLogin is the login name as the log gives it: what the client typed,
// cut short at a character's edge. It decides nothing, so it is never worth
// a long line.
func sshdLogin(login string) string {
	const most = 64
	if len(login) <= most {
		return login
	}
	cut := most
	for cut > 0 && !utf8.RuneStart(login[cut]) {
		cut--
	}
	return login[:cut] + "…"
}
