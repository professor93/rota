package api

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/professor93/rota/internal/owner"
	"github.com/professor93/rota/internal/pty"
	"github.com/professor93/rota/internal/toml"
)

// ConfigName is what the file is called when nobody names another: it sits
// in the store directory, beside the accounts it serves.
const ConfigName = "server.toml"

// Config is the whole of server.toml — one file for running the server and
// for the routes it answers, so that starting one is reading a file rather
// than remembering a command line.
//
// Every section is its own struct because the file grows by sections: users
// with roles, a login page and a terminal each arrive as one more table here
// and one more field below, and nothing already written has to move.
//
// rota has no database. The store directory is what persists, and [store]
// is where it is said.
type Config struct {
	Server   ServerSection   `toml:"server"`
	TLS      TLSSection      `toml:"tls"`
	Auth     AuthSection     `toml:"auth"`
	Routes   RoutesSection   `toml:"routes"`
	Runs     RunsSection     `toml:"runs"`
	Terminal TerminalSection `toml:"terminal"`
	SSH      SSHSection      `toml:"ssh"`
	Store    StoreSection    `toml:"store"`
	// Events is where the daemon sends what happens; nothing by default.
	Events EventsSection `toml:"events"`
	// Users and Tokens are the principals besides the one bearer token: the
	// people who sign in on the page or over SSH, and the tokens a script
	// carries. They are arrays of tables rather than more keys under [auth]
	// because each one is a thing with a name and a role, and [auth] is
	// about one credential this server has always had.
	Users  []UserEntry  `toml:"users"`
	Tokens []TokenEntry `toml:"tokens"`

	// From says where each value came from, by dotted key: "runs.timeout" ->
	// "file", "auth.token" -> "env ROTA_TOKEN". Nothing reads it to decide
	// anything — it is what --print-config prints beside each line — and a
	// key it has no entry for still has its default. LoadConfig fills in
	// what the file won; the command fills in what the command line and the
	// environment won, because only the command knows what was typed.
	From map[string]string `toml:"-"`
}

// ServerSection is the address side of the server, and where it says what
// it is doing.
type ServerSection struct {
	Listen string `toml:"listen"`
	Quiet  bool   `toml:"quiet"`
	// LogFile is where the server writes its log instead of stderr, so it
	// can run without a terminal. Empty is stderr. The command opens it and
	// rotates it; the configuration only insists the path is absolute,
	// because a relative one would depend on wherever the server happened
	// to be started.
	LogFile string `toml:"log_file"`
}

// TLSSection is the certificate pair, or neither.
type TLSSection struct {
	Cert string `toml:"cert"`
	Key  string `toml:"key"`
}

// AuthSection is where the one bearer token comes from. The three are
// alternatives, not layers: a token written here, a file holding one, or the
// name of an environment variable that does.
type AuthSection struct {
	Token     string `toml:"token,secret"`
	TokenFile string `toml:"token_file"`
	TokenEnv  string `toml:"token_env"`
	// SessionTTL is how long a sign-in on the page lasts. It belongs here
	// rather than beside the users because it is the same for all of them:
	// a per-user lifetime would be one more thing to get wrong in a file
	// somebody edits by hand.
	SessionTTL time.Duration `toml:"session_ttl"`
	// LocalUser is the person the control socket's principal, local, is
	// for the keyboard of a held session: the [[users]] entry it names,
	// which may control. Empty is the only control user when there is
	// exactly one, and local as a person of its own otherwise.
	LocalUser string `toml:"local_user"`
}

// UserEntry is one person who may sign in: a name, a role, and a password
// nobody can read back out of the file, or the public keys they sign in
// with over SSH, or both.
//
// The password is stored derived — see passwd.go for the shape — and rota
// never writes this file: `rota serve passwd <name>` prints the block to
// paste, which keeps the only copy of the plain password in the head of
// whoever typed it.
type UserEntry struct {
	Name     string `toml:"name"`
	Role     string `toml:"role"`
	Password string `toml:"password,secret"`
	// SSHKeys are the public keys this person signs in with over SSH, each
	// one line as authorized_keys writes it: "<type> <base64> [comment]",
	// with nothing before the type, because rota reads no options. A user
	// with keys needs no password; one without a password signs in over
	// SSH and never on the page, and Serve leaves them out of
	// Options.Users. One key is one person's, so the same key under two
	// users is refused. A public key is not a secret, and is printed as
	// written.
	SSHKeys []string `toml:"ssh_keys"`
}

// TokenEntry is one more bearer token, with a role of its own: a CI job that
// may look and not touch is this, rather than a second server.
//
// Only the SHA-256 of the token is written down, so a file somebody reads
// gives them nothing to send. `rota serve token <name>` prints the token
// once and the block that holds its hash.
type TokenEntry struct {
	Name   string `toml:"name"`
	Role   string `toml:"role"`
	SHA256 string `toml:"sha256,secret"`
}

// RoutesSection switches whole groups of routes on and off. A group that is
// off is not registered at all, so its paths answer 404 like any other path
// this server has never heard of.
type RoutesSection struct {
	API        bool `toml:"api"`
	Playground bool `toml:"playground"`
	WebSocket  bool `toml:"websocket"`
	Health     bool `toml:"health"`
	// Terminal is the one group that is off in the defaults. Whoever can
	// reach it with a control sign-in runs commands on this machine as the
	// user the server runs as, which is a thing to turn on deliberately.
	Terminal bool `toml:"terminal"`
}

// TerminalSection is everything about the terminals this server holds. None
// of it means anything unless routes.terminal is on.
type TerminalSection struct {
	// Shell allows a terminal running the person's login shell as well as
	// the accounts' CLIs.
	Shell bool `toml:"shell"`
	// RemoteControl lets a control principal over TCP start a terminal with
	// Claude Code's Remote Control on, which turns the account's remote
	// control setting on first, as over the control socket.
	RemoteControl bool `toml:"remote_control"`
	// MaxSessions is how many terminals may run at once, and
	// ScrollbackBytes how much of each one's output is kept for whoever
	// attaches to it.
	MaxSessions     int `toml:"max_sessions"`
	ScrollbackBytes int `toml:"scrollback_bytes"`
	// IdleTimeout ends a terminal nobody has been attached to for this
	// long, so a CLI left running over a weekend is not still holding an
	// account on Monday.
	IdleTimeout time.Duration `toml:"idle_timeout"`
	// KeepStopped is how long a held session that has stopped — ended, or
	// interrupted by its holder going — stays listed with what is known
	// about it, so it can be resumed or read about, before its record is
	// forgotten.
	KeepStopped time.Duration `toml:"keep_stopped"`
	// Record keeps what each terminal printed — and never what was typed
	// into it — under the store, up to RecordMaxBytes each.
	Record         bool  `toml:"record"`
	RecordMaxBytes int64 `toml:"record_max_bytes"`
	// Share lets somebody sitting at a terminal on this machine offer it to
	// this server with `rota run --share`, over a socket in the store. It
	// is on with the terminal group, because the socket is inside a
	// directory only the user this server runs as can enter: it offers
	// somebody their own terminal, not a way onto the machine.
	Share bool `toml:"share"`
}

// SSHSection is the SSH server, which reaches the held sessions from a
// terminal anywhere: `ssh -p 2222 host attach <id>`. It runs inside `rota
// serve` and the daemon `rota serve start` starts, never inside a daemon a
// session started by itself, and only when Enabled.
//
// A person signs in with a key their [[users]] entry lists in ssh_keys and
// with nothing else: no password, no keyboard-interactive. Whoever signs in
// as a control user can run commands on this machine as the user the server
// runs as, as on the page.
type SSHSection struct {
	// Enabled turns the SSH server on. It is off unless the file says so,
	// and on with no [[users]] entry holding ssh_keys is refused, since
	// nobody could sign in.
	Enabled bool `toml:"enabled"`
	// Listen is where it listens, written as server.listen is: a host:port,
	// or a bare port for every interface. An address other than the
	// loopback needs no certificate, because SSH encrypts by itself.
	Listen string `toml:"listen"`
	// HostKey is the path of the server's own ed25519 private key, which an
	// ssh client remembers this server by. It is absolute. Empty is
	// ssh_host_ed25519_key in the store, made on first use; a file named
	// here must already exist. Either is refused unless only its owner can
	// read it.
	HostKey string `toml:"host_key"`
}

// RunsSection is everything about the CLIs this server starts.
type RunsSection struct {
	Timeout        time.Duration `toml:"timeout"`
	MaxConcurrent  int           `toml:"max_concurrent"`
	InputTimeout   time.Duration `toml:"input_timeout"`
	InputGrace     time.Duration `toml:"input_grace"`
	Replay         int           `toml:"replay"`
	RefreshEvery   time.Duration `toml:"refresh_every"`
	Roots          []string      `toml:"roots"`
	AllowDangerous bool          `toml:"allow_dangerous"`
	AllowRawFlags  bool          `toml:"allow_raw_flags"`
}

// StoreSection says where rota keeps everything it has. Empty is $ROTA_HOME
// or ~/.rota, which is where every other rota command looks.
type StoreSection struct {
	Dir string `toml:"dir"`
}

// DefaultConfig is what a server is without a file: exactly what rota serve
// did before this file existed. Every default here is the one the code
// already applies, so a file that says nothing changes nothing.
func DefaultConfig() *Config {
	return &Config{
		Server: ServerSection{Listen: "127.0.0.1:8787"},
		Auth:   AuthSection{TokenEnv: "ROTA_TOKEN", SessionTTL: defaultSessionTTL},
		Routes: RoutesSection{API: true, Playground: true, WebSocket: true, Health: true},
		Runs: RunsSection{
			Timeout: 10 * time.Minute, MaxConcurrent: 8,
			InputTimeout: time.Hour, InputGrace: time.Minute,
			Replay: 1000, RefreshEvery: defaultRefreshEvery,
			Roots: []string{},
		},
		Terminal: TerminalSection{
			MaxSessions: 8, ScrollbackBytes: defaultScrollback,
			IdleTimeout: 12 * time.Hour, KeepStopped: defaultKeepStopped,
			RecordMaxBytes: 50 << 20, Share: true,
		},
		SSH:  SSHSection{Listen: "127.0.0.1:2222"},
		From: map[string]string{},
	}
}

// LoadConfig reads one server.toml. Whatever the file leaves out keeps its
// default, and every key it sets is remembered as the file's, so
// --print-config can say so.
//
// The file is refused if anyone but its owner can read or write it: it may
// hold the bearer token, and a token that authorizes running every account
// on the machine is not a thing to leave world-readable. Windows has neither
// those bits nor that convention, so the rule is unix's.
//
// It must be a plain file of at most 4 MiB: a FIFO or a device at path is
// refused at once rather than waited on.
func LoadConfig(path string) (*Config, error) {
	data, mode, err := owner.ReadPlain(path, configMax)
	if err != nil {
		return nil, err
	}
	if err := owner.Only(path, mode); err != nil {
		return nil, err
	}
	c := DefaultConfig()
	keys, err := toml.UnmarshalKeys(data, c)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, k := range keys {
		c.From[k] = "file"
	}
	if err := c.Check(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Check says what is wrong with a configuration, in the file's own words. It
// is what LoadConfig applies to a file, and what Serve applies again once
// the command line has had its say, so a contradiction made by mixing the
// two is caught as well.
func (c *Config) Check() error {
	if c.Auth.Token != "" && c.Auth.TokenFile != "" {
		return errors.New("auth.token and auth.token_file are two ways to say the same thing; keep one")
	}
	if (c.TLS.Cert == "") != (c.TLS.Key == "") {
		return errors.New("tls.cert and tls.key go together")
	}
	// What each group of routes needs from another, as a table rather than a
	// chain of ifs: a group added later is a row, and the reason it depends
	// on what it depends on is written beside it. health needs nothing,
	// which is the whole point of it — a probe that goes off with the page
	// is not a probe.
	for _, dep := range []struct {
		group, needs, why string
		on, has           bool
	}{
		{"playground", "api", "the page has nothing to call without it", c.Routes.Playground, c.Routes.API},
		{"websocket", "api", "a socket is the same run by another door", c.Routes.WebSocket, c.Routes.API},
		{"terminal", "api", "a terminal is started and listed over it", c.Routes.Terminal, c.Routes.API},
		{"terminal", "websocket", "a terminal is carried on a socket and nothing else", c.Routes.Terminal, c.Routes.WebSocket},
	} {
		if dep.on && !dep.has {
			return fmt.Errorf("routes.%s needs routes.%s: %s", dep.group, dep.needs, dep.why)
		}
	}
	if err := c.checkTerminal(); err != nil {
		return err
	}
	if err := c.checkPrincipals(); err != nil {
		return err
	}
	if err := c.checkSSH(); err != nil {
		return err
	}
	if c.Auth.SessionTTL <= 0 {
		return errors.New("auth.session_ttl must be longer than nothing")
	}
	if err := c.checkLocalUser(); err != nil {
		return err
	}
	for _, d := range []struct {
		key string
		val time.Duration
	}{{"runs.timeout", c.Runs.Timeout}, {"runs.input_timeout", c.Runs.InputTimeout}} {
		if d.val <= 0 {
			return fmt.Errorf("%s must be longer than nothing", d.key)
		}
	}
	for _, n := range []struct {
		key string
		val int64
	}{
		{"runs.max_concurrent", int64(c.Runs.MaxConcurrent)},
		{"runs.replay", int64(c.Runs.Replay)},
		{"terminal.max_sessions", int64(c.Terminal.MaxSessions)},
		{"terminal.scrollback_bytes", int64(c.Terminal.ScrollbackBytes)},
		{"terminal.record_max_bytes", c.Terminal.RecordMaxBytes},
	} {
		if n.val <= 0 {
			return fmt.Errorf("%s must be more than nothing", n.key)
		}
	}
	if c.Terminal.IdleTimeout <= 0 {
		return errors.New("terminal.idle_timeout must be longer than nothing")
	}
	if c.Terminal.KeepStopped <= 0 {
		return errors.New("terminal.keep_stopped must be longer than nothing")
	}
	if _, err := ListenAddr(c.Server.Listen); err != nil {
		return fmt.Errorf("server.listen: %w", err)
	}
	if p := c.Server.LogFile; p != "" && !filepath.IsAbs(p) {
		return fmt.Errorf("server.log_file must be an absolute path, not %q: "+
			"a relative one would depend on the directory the server was started in", p)
	}
	return c.checkEvents()
}

// checkTerminal says what is wrong with a terminal this file asks for, and
// it is two questions rather than one.
//
// The first is whether this machine can: a pseudo-terminal is a Unix device,
// and a configuration asking for one where there is none should fail while
// somebody is looking at the start-up rather than at the first terminal
// nobody can open.
//
// The second is who can reach it. Every other route here answers questions
// about accounts and runs; this one is a shell prompt on the machine, and a
// control sign-in that travels in clear text over a network is a password
// given away. So a listen address that is not the loopback is refused
// without a certificate — not warned about, refused: the cost of being
// wrong is the machine.
func (c *Config) checkTerminal() error {
	if !c.Routes.Terminal {
		return nil
	}
	if !pty.Supported {
		return fmt.Errorf("routes.terminal is on, but %s has no pseudo-terminal; rota's terminal runs on linux and macOS", runtime.GOOS)
	}
	addr, err := ListenAddr(c.Server.Listen)
	if err != nil {
		return fmt.Errorf("server.listen: %w", err)
	}
	if loopback(addr) || (c.TLS.Cert != "" && c.TLS.Key != "") {
		return nil
	}
	return fmt.Errorf("routes.terminal on %s needs tls.cert and tls.key: "+
		"whoever reaches this address with a control sign-in runs commands on this machine, "+
		"and without TLS that sign-in travels in clear text", c.Server.Listen)
}

// loopback reports whether an address is reachable only from this machine.
// A host that is not an address at all — a name somebody put in the file —
// counts as reachable from elsewhere unless it is localhost: what a name
// resolves to is not this file's to decide. localhost is compared as ASCII,
// because Unicode case folding would let another spelling, such as one with
// a long s, pass for it.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if asciiLower(host) == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// asciiLower lowers A-Z and leaves every other byte as it is.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// checkPrincipals says what is wrong with the people and the tokens this
// file names. Every message names the entry it is about — by its name where
// it has one, by its position where it does not — and the field, because
// the person reading it is looking at a file with several of these in it.
func (c *Config) checkPrincipals() error {
	seen := map[string]bool{}
	// listed is who listed each key first, by the key's body, and where: one
	// key is one person, whatever its comment says.
	type place struct{ user, n int }
	listed := map[string]place{}
	for i, u := range c.Users {
		at := entryName("users", i, u.Name)
		if u.Name == "" {
			return fmt.Errorf("%s: name is empty; every user needs one to be logged as", at)
		}
		if seen[u.Name] {
			return fmt.Errorf("%s: there is already a user called %q", at, u.Name)
		}
		seen[u.Name] = true
		if _, err := parseRole(u.Role); err != nil {
			return fmt.Errorf("%s: role: %w", at, err)
		}
		if u.Password == "" && len(u.SSHKeys) == 0 {
			return fmt.Errorf("%s: password is empty; make one with `rota serve passwd %s`", at, u.Name)
		}
		if u.Password != "" {
			if _, err := parsePassword(u.Password); err != nil {
				return fmt.Errorf("%s: password: %w", at, err)
			}
		}
		for k, line := range u.SSHKeys {
			blob, err := parseSSHKey(line)
			if err != nil {
				return fmt.Errorf("%s: ssh_keys #%d: %w", at, k+1, err)
			}
			if first, ok := listed[string(blob)]; ok {
				if first.user == i {
					return fmt.Errorf("%s: ssh_keys #%d is also #%d; write each key once", at, k+1, first.n+1)
				}
				return fmt.Errorf("%s: ssh_keys #%d is also %q's; one key is one person", at, k+1, c.Users[first.user].Name)
			}
			listed[string(blob)] = place{i, k}
		}
	}
	seen = map[string]bool{}
	for i, t := range c.Tokens {
		at := entryName("tokens", i, t.Name)
		if t.Name == "" {
			return fmt.Errorf("%s: name is empty; every token needs one to be logged as", at)
		}
		if seen[t.Name] {
			return fmt.Errorf("%s: there is already a token called %q", at, t.Name)
		}
		seen[t.Name] = true
		if _, err := parseRole(t.Role); err != nil {
			return fmt.Errorf("%s: role: %w", at, err)
		}
		if _, err := parseSum(t.SHA256); err != nil {
			return fmt.Errorf("%s: sha256: %w", at, err)
		}
	}
	return nil
}

// checkSSH says what is wrong with the [ssh] section. Off, it asks nothing
// of where it would listen or of who has keys, so a file may list its keys
// first and turn SSH on later; a host key is a path either way, and one
// that depends on where the server was started is refused at once.
func (c *Config) checkSSH() error {
	if c.SSH.Enabled {
		if strings.TrimSpace(c.SSH.Listen) == "" {
			return errors.New("ssh.listen is empty; write a host:port such as 127.0.0.1:2222")
		}
		if _, err := ListenAddr(c.SSH.Listen); err != nil {
			return fmt.Errorf("ssh.listen: %w", err)
		}
		keyed := false
		for _, u := range c.Users {
			keyed = keyed || len(u.SSHKeys) > 0
		}
		if !keyed {
			return errors.New("ssh.enabled is true, and no [[users]] entry has ssh_keys, so nobody could sign in")
		}
	}
	if p := c.SSH.HostKey; p != "" && !filepath.IsAbs(p) {
		return fmt.Errorf("ssh.host_key must be an absolute path, not %q", p)
	}
	return nil
}

// sshKeyTypes are the public keys a person may list: ed25519, ECDSA on the
// three NIST curves, the two security-key kinds, and RSA. Certificates and
// DSA are not among them.
var sshKeyTypes = []string{
	"ssh-ed25519",
	"ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
	"sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com",
	"ssh-rsa",
}

// sshKeyTypeMax is the length of the longest name in sshKeyTypes.
var sshKeyTypeMax = len(slices.MaxFunc(sshKeyTypes, func(a, b string) int { return len(a) - len(b) }))

// parseSSHKey reads one ssh_keys line and gives the key's body, which is
// what says whether two lines are one key. It checks the line's shape, its
// type, that the body names the type the line says, and an RSA key's size,
// with the standard library alone; the SSH server parses each key again,
// fully, when it starts. No refusal repeats the key.
func parseSSHKey(line string) ([]byte, error) {
	f := strings.Fields(line)
	if strings.ContainsAny(line, "\r\n") || len(f) < 2 {
		return nil, errors.New(`is not "<type> <base64> [comment]"`)
	}
	if len(f[0]) > sshKeyTypeMax {
		// Longer than any type: a body with the type left off, most
		// likely, which is not repeated back.
		return nil, errors.New(`is not "<type> <base64> [comment]"`)
	}
	if !slices.Contains(sshKeyTypes, f[0]) {
		// Options come first and the key after them: a type further along,
		// with a body after it, is a key behind options.
		for _, w := range f[1 : len(f)-1] {
			if slices.Contains(sshKeyTypes, w) {
				return nil, errors.New("options before the key, such as from=, are not read; give the key alone")
			}
		}
		return nil, fmt.Errorf("%q is not a key type rota takes; use ssh-ed25519, ecdsa-sha2-nistp256/384/521, "+
			"ssh-rsa, or a security key's sk- type", f[0])
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return nil, errors.New("its base64 does not decode")
	}
	inner, ok := sshKeyName(blob)
	if !ok {
		return nil, errors.New("its base64 holds no key")
	}
	if inner != f[0] {
		return nil, fmt.Errorf("says it is %s and holds a %s key", f[0], inner)
	}
	if inner == "ssh-rsa" {
		bits, ok := sshRSABits(blob)
		if !ok {
			return nil, errors.New("its base64 holds no key")
		}
		if bits < sshRSAMinBits {
			return nil, fmt.Errorf("is an RSA key of %d bits; rota takes %d bits or more", bits, sshRSAMinBits)
		}
	}
	return blob, nil
}

// sshRSAMinBits is the shortest RSA modulus taken.
const sshRSAMinBits = 2048

// sshRSABits is the length of an ssh-rsa key's modulus: the key is the
// type, the exponent and the modulus, each a length-prefixed string, the
// two numbers big-endian.
func sshRSABits(blob []byte) (int, bool) {
	var parts [3][]byte
	for i := range parts {
		if len(blob) < 4 {
			return 0, false
		}
		n := binary.BigEndian.Uint32(blob)
		if uint64(n) > uint64(len(blob)-4) {
			return 0, false
		}
		parts[i], blob = blob[4:4+n], blob[4+n:]
	}
	e, mod := parts[1], parts[2]
	if len(e) == 0 || len(mod) == 0 {
		return 0, false
	}
	return new(big.Int).SetBytes(mod).BitLen(), true
}

// sshKeyName is the first string of a key's SSH wire form, which is its
// type: a four-byte big-endian length, then that many bytes. A length no
// type has, or bytes that are not printable, are no key at all.
func sshKeyName(blob []byte) (string, bool) {
	if len(blob) < 4 {
		return "", false
	}
	n := binary.BigEndian.Uint32(blob)
	if n == 0 || n > 64 || uint64(n) > uint64(len(blob)-4) {
		return "", false
	}
	name := blob[4 : 4+n]
	for _, b := range name {
		if b <= ' ' || b > '~' {
			return "", false
		}
	}
	return string(name), true
}

// checkLocalUser refuses an auth.local_user that is not somebody who may
// sign in and control: the local principal typing as a watcher, or as a
// name nobody signs in with, would be a person the file never meant.
func (c *Config) checkLocalUser() error {
	name := c.Auth.LocalUser
	if name == "" {
		return nil
	}
	for _, u := range c.Users {
		if u.Name == name && Role(u.Role) == RoleControl {
			return nil
		}
	}
	return fmt.Errorf("auth.local_user names %q, who is not a [[users]] entry that may control", name)
}

// localUser is the person this machine's own terminal types as, counted
// over every [[users]] entry: auth.local_user, else the one user who may
// control, else local when more than one may. The server is not given the
// users who sign in by key alone, so it cannot count them by itself, and
// the keyboard would not follow one person from SSH to this terminal.
func (c *Config) localUser() string {
	if c.Auth.LocalUser != "" {
		return c.Auth.LocalUser
	}
	only, n := "", 0
	for _, u := range c.Users {
		if Role(u.Role) == RoleControl {
			only, n = u.Name, n+1
		}
	}
	switch {
	case n == 1:
		return only
	case n > 1:
		return localName
	}
	return ""
}

// entryName is how one entry of an array of tables is pointed at in a
// message: by its name if it has one, by where it is if it does not.
func entryName(table string, i int, name string) string {
	if name == "" {
		return fmt.Sprintf("[[%s]] #%d", table, i+1)
	}
	return fmt.Sprintf("[[%s]] %q", table, name)
}

// parseRole reads the one word a role is written as.
func parseRole(s string) (Role, error) {
	switch Role(s) {
	case RoleWatch, RoleControl:
		return Role(s), nil
	case "":
		return "", fmt.Errorf("is empty; write %q or %q", RoleControl, RoleWatch)
	}
	return "", fmt.Errorf("%q is not a role; write %q or %q", s, RoleControl, RoleWatch)
}

// parseSum reads the hex SHA-256 a token entry is written as.
func parseSum(s string) ([32]byte, error) {
	var out [32]byte
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != len(out) {
		return out, fmt.Errorf("%q is not 64 hexadecimal characters; make one with `rota serve token <name>`", s)
	}
	copy(out[:], raw)
	return out, nil
}

// configMax bounds server.toml: a file of users, tokens and sinks written
// by hand is a few kilobytes, and four mebibytes is room for thousands.
const configMax = 4 << 20

// tokenFileMax bounds auth.token_file: a token is 64 characters, and one
// kept in a file has no reason to be more than a line.
const tokenFileMax = 64 << 10

// Token is the bearer token this configuration describes, and where it came
// from. The environment beats the file, as everywhere else here: the
// variable auth.token_env names, then auth.token, then the file
// auth.token_file points at. The command line beats all three, and the
// command applies that itself.
//
// The file must be a plain file of at most 64 KiB: a FIFO or a device there
// is refused at once rather than waited on, and a larger file is refused
// rather than cut short.
//
// An empty token is not an error here. Refusing to serve without one is the
// command's to say, in the words it has always said it in.
func (c *Config) Token() (token, from string, err error) {
	if name := c.Auth.TokenEnv; name != "" {
		if v := os.Getenv(name); v != "" {
			return v, "env " + name, nil
		}
	}
	if c.Auth.Token != "" {
		return c.Auth.Token, "file", nil
	}
	if path := c.Auth.TokenFile; path != "" {
		raw, mode, err := owner.ReadPlain(path, tokenFileMax)
		if err != nil {
			return "", "", fmt.Errorf("auth.token_file: %w", err)
		}
		if err := owner.Only(path, mode); err != nil {
			return "", "", fmt.Errorf("auth.token_file: %w", err)
		}
		tok := strings.TrimSpace(string(raw))
		if tok == "" {
			return "", "", fmt.Errorf("auth.token_file: %s holds no token", path)
		}
		return tok, "file", nil
	}
	return "", "", nil
}

// Listener is the address side of a running server: where it listens, and
// the certificate pair it answers with, if it has one.
type Listener struct {
	Addr string
	Cert string
	Key  string
}

// Serve turns a configuration into the two things needed to start a server:
// the options New takes, and the listener around it.
//
// It fills everything but the token and the log. Those two belong to the
// command: only it knows what was typed on the command line, and only it
// knows where a server's own output goes — server.log_file is checked here
// and opened there.
//
// A user with no password signs in over SSH alone, so they are left out of
// Options.Users: the page answers their name as one it has never heard of.
// [ssh] and every user's keys are read from the configuration itself by
// whatever runs the SSH server.
func (c *Config) Serve() (Options, Listener, error) {
	if err := c.Check(); err != nil {
		return Options{}, Listener{}, err
	}
	addr, err := ListenAddr(c.Server.Listen)
	if err != nil {
		return Options{}, Listener{}, fmt.Errorf("server.listen: %w", err)
	}
	roots := make([]string, 0, len(c.Runs.Roots))
	for _, r := range c.Runs.Roots {
		abs, err := filepath.Abs(r)
		if err != nil {
			return Options{}, Listener{}, fmt.Errorf("root %q: %v", r, err)
		}
		if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
			return Options{}, Listener{}, fmt.Errorf("root %q is not an existing directory", r)
		}
		roots = append(roots, abs)
	}
	// A refresh somebody turned off is zero to them and "the default" to the
	// option, so say off explicitly.
	refresh := c.Runs.RefreshEvery
	if refresh <= 0 {
		refresh = -1
	}
	routes := Routes{API: c.Routes.API, Playground: c.Routes.Playground,
		WebSocket: c.Routes.WebSocket, Health: c.Routes.Health, Terminal: c.Routes.Terminal}
	users := make([]User, 0, len(c.Users))
	for _, u := range c.Users {
		if u.Password == "" {
			continue
		}
		users = append(users, User{Name: u.Name, Role: Role(u.Role), Password: u.Password})
	}
	// Taken into a variable of its own because the option is a pointer: the
	// file always has an answer, and nil there means "nobody said".
	share := c.Terminal.Share
	tokens := make([]TokenPrincipal, 0, len(c.Tokens))
	for _, t := range c.Tokens {
		tokens = append(tokens, TokenPrincipal{Name: t.Name, Role: Role(t.Role), SHA256: t.SHA256})
	}
	return Options{
		Dir:            c.Store.Dir,
		Users:          users,
		Tokens:         tokens,
		SessionTTL:     c.Auth.SessionTTL,
		LocalUser:      c.localUser(),
		Roots:          roots,
		AllowDangerous: c.Runs.AllowDangerous,
		AllowRawFlags:  c.Runs.AllowRawFlags,
		Timeout:        c.Runs.Timeout,
		MaxConcurrent:  c.Runs.MaxConcurrent,
		InputTimeout:   c.Runs.InputTimeout,
		InputGrace:     c.Runs.InputGrace,
		Replay:         c.Runs.Replay,
		RefreshEvery:   refresh,
		Routes:         &routes,
		Terminal: Terminal{
			Shell: c.Terminal.Shell, RemoteControl: c.Terminal.RemoteControl,
			MaxSessions: c.Terminal.MaxSessions, Scrollback: c.Terminal.ScrollbackBytes,
			IdleTimeout: c.Terminal.IdleTimeout,
			KeepStopped: c.Terminal.KeepStopped,
			Record:      c.Terminal.Record, RecordMax: c.Terminal.RecordMaxBytes,
			Share: &share,
		},
	}, Listener{Addr: addr, Cert: c.TLS.Cert, Key: c.TLS.Key}, nil
}

// ListenAddr turns what a person typed into an address net.Listen accepts. A
// bare port means every interface, because someone who writes "8787" rather
// than "127.0.0.1:8787" is asking to be reachable from elsewhere.
//
// It is here rather than in the command because [server] listen takes the
// same spellings as the address on the command line, and one rule read two
// ways is two rules.
func ListenAddr(in string) (string, error) {
	in = strings.TrimSpace(in)
	switch {
	case in == "":
		return "127.0.0.1:8787", nil
	case !strings.Contains(in, ":"):
		port, err := strconv.Atoi(in)
		if err != nil || port < 1 || port > 65535 {
			return "", fmt.Errorf("%q is not a port or a host:port", in)
		}
		return "0.0.0.0:" + in, nil
	}
	if _, _, err := net.SplitHostPort(in); err != nil {
		return "", fmt.Errorf("%q is not a host:port: %w", in, err)
	}
	return in, nil
}

// Print writes the configuration as TOML: every key of the schema, in the
// order the file has them, each with a comment saying where its value came
// from.
//
// No secret is written down, only whether there is one — every field tagged
// `secret` in the schema above comes out as "(set)" — so the output can be
// pasted where the file itself could not. A server with no secrets set is a
// file this parser reads straight back; one with them is a report, and says
// so at the top, because "(set)" is not a password.
func (c *Config) Print(w io.Writer, token string) error {
	var b, body strings.Builder
	masked := false
	key := func(name string, rendered string) {
		short := name[strings.LastIndexByte(name, '.')+1:]
		fmt.Fprintf(&body, "%-15s = %-18s # %s\n", short, rendered, c.origin(name))
	}
	str := func(name, v string) {
		if v != "" && isSecret(name) {
			v, masked = "(set)", true
		}
		key(name, quote(v))
	}
	yes := func(name string, v bool) { key(name, strconv.FormatBool(v)) }
	num := func(name string, v int) { key(name, strconv.Itoa(v)) }
	span := func(name string, v time.Duration) { key(name, quote(duration(v))) }
	list := func(name string, v []string) {
		if len(v) > 0 && isSecret(name) {
			key(name, quote("(set)"))
			masked = true
			return
		}
		quoted := make([]string, 0, len(v))
		for _, s := range v {
			quoted = append(quoted, quote(s))
		}
		key(name, "["+strings.Join(quoted, ", ")+"]")
	}

	body.WriteString("[server]\n")
	str("server.listen", c.Server.Listen)
	yes("server.quiet", c.Server.Quiet)
	str("server.log_file", c.Server.LogFile)

	body.WriteString("\n[tls]\n")
	str("tls.cert", c.TLS.Cert)
	str("tls.key", c.TLS.Key)

	body.WriteString("\n[auth]\n")
	// The token printed is the one this server would actually use, whatever
	// it came from — and it comes out masked, like every other secret.
	str("auth.token", token)
	str("auth.token_file", c.Auth.TokenFile)
	str("auth.token_env", c.Auth.TokenEnv)
	span("auth.session_ttl", c.Auth.SessionTTL)
	str("auth.local_user", c.Auth.LocalUser)

	body.WriteString("\n[routes]\n")
	yes("routes.api", c.Routes.API)
	yes("routes.playground", c.Routes.Playground)
	yes("routes.websocket", c.Routes.WebSocket)
	yes("routes.health", c.Routes.Health)
	yes("routes.terminal", c.Routes.Terminal)

	body.WriteString("\n[runs]\n")
	span("runs.timeout", c.Runs.Timeout)
	num("runs.max_concurrent", c.Runs.MaxConcurrent)
	span("runs.input_timeout", c.Runs.InputTimeout)
	span("runs.input_grace", c.Runs.InputGrace)
	num("runs.replay", c.Runs.Replay)
	span("runs.refresh_every", c.Runs.RefreshEvery)
	list("runs.roots", c.Runs.Roots)
	yes("runs.allow_dangerous", c.Runs.AllowDangerous)
	yes("runs.allow_raw_flags", c.Runs.AllowRawFlags)

	body.WriteString("\n[terminal]\n")
	yes("terminal.shell", c.Terminal.Shell)
	yes("terminal.remote_control", c.Terminal.RemoteControl)
	num("terminal.max_sessions", c.Terminal.MaxSessions)
	num("terminal.scrollback_bytes", c.Terminal.ScrollbackBytes)
	span("terminal.idle_timeout", c.Terminal.IdleTimeout)
	span("terminal.keep_stopped", c.Terminal.KeepStopped)
	yes("terminal.record", c.Terminal.Record)
	key("terminal.record_max_bytes", strconv.FormatInt(c.Terminal.RecordMaxBytes, 10))
	yes("terminal.share", c.Terminal.Share)

	body.WriteString("\n[ssh]\n")
	yes("ssh.enabled", c.SSH.Enabled)
	str("ssh.listen", c.SSH.Listen)
	str("ssh.host_key", c.SSH.HostKey)

	body.WriteString("\n[store]\n")
	str("store.dir", c.Store.Dir)

	c.printEvents(&body, str, list)

	for i, u := range c.Users {
		body.WriteString("\n[[users]]\n")
		str(fmt.Sprintf("users.%d.name", i), u.Name)
		str(fmt.Sprintf("users.%d.role", i), u.Role)
		str(fmt.Sprintf("users.%d.password", i), u.Password)
		if len(u.SSHKeys) > 0 {
			quoted := make([]string, 0, len(u.SSHKeys))
			for _, k := range u.SSHKeys {
				quoted = append(quoted, quote(k))
			}
			key(fmt.Sprintf("users.%d.ssh_keys", i), "["+strings.Join(quoted, ", ")+"]")
		}
	}
	for i, t := range c.Tokens {
		body.WriteString("\n[[tokens]]\n")
		str(fmt.Sprintf("tokens.%d.name", i), t.Name)
		str(fmt.Sprintf("tokens.%d.role", i), t.Role)
		str(fmt.Sprintf("tokens.%d.sha256", i), t.SHA256)
	}

	if masked {
		b.WriteString("# A secret shows as \"(set)\": this is a report of what rota would\n" +
			"# serve with, not a file to load back.\n\n")
	}
	b.WriteString(body.String())
	_, err := io.WriteString(w, b.String())
	return err
}

// isSecret reports whether the value at one dotted key is a secret, by
// looking the key up in the schema above and asking the tag. The keys of an
// array of tables carry their index — "users.0.password" — which is dropped
// here: which entry it is does not change what the field is.
func isSecret(key string) bool { return secretKeys()[strings.Join(unindex(key), ".")] }

func unindex(key string) []string {
	parts := strings.Split(key, ".")
	out := parts[:0]
	for _, p := range parts {
		if _, err := strconv.Atoi(p); err == nil {
			continue
		}
		out = append(out, p)
	}
	return out
}

// secretKeys walks the schema once and collects the dotted key of every
// field tagged secret. It is derived rather than listed so that a field
// added to one of the structs above is masked by saying so where it is
// declared, and not by remembering to edit a second list down here.
var secretKeys = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{}
	var walk func(t reflect.Type, path string)
	walk = func(t reflect.Type, path string) {
		for i := range t.NumField() {
			f := t.Field(i)
			name := toml.Name(f)
			if name == "" {
				continue
			}
			at := name
			if path != "" {
				at = path + "." + name
			}
			if toml.Option(f, "secret") {
				out[at] = true
			}
			ft := f.Type
			if ft.Kind() == reflect.Slice {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct && ft != durationStruct {
				walk(ft, at)
			}
		}
	}
	walk(reflect.TypeOf(Config{}), "")
	return out
})

// durationStruct is what the walk above must not descend into: a
// time.Duration is an integer, but a time.Time — if one ever appears here —
// is a struct with unexported fields and nothing to say about secrets.
var durationStruct = reflect.TypeOf(time.Time{})

// origin is where one key's value came from, with "default" for the keys
// nobody has spoken for.
func (c *Config) origin(key string) string {
	// An entry of an array of tables is recorded once for the table, not
	// once per row — the file said "users.name", whichever user it was — so
	// the index this printer carries is dropped before looking it up.
	if from := c.From[strings.Join(unindex(key), ".")]; from != "" {
		return from
	}
	return "default"
}

// quote writes a string the way this parser reads one back, with the five
// escapes it knows and \u for anything else that cannot be written plain.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// duration writes a length of time the short way, so what was written "10m"
// comes back as "10m" rather than "10m0s".
func duration(d time.Duration) string {
	switch {
	case d == 0:
		return "0s"
	case d%time.Hour == 0:
		return strconv.FormatInt(int64(d/time.Hour), 10) + "h"
	case d%time.Minute == 0:
		return strconv.FormatInt(int64(d/time.Minute), 10) + "m"
	case d%time.Second == 0:
		return strconv.FormatInt(int64(d/time.Second), 10) + "s"
	}
	return d.String()
}
