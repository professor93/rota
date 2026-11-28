package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/professor93/rota/api"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/notify"
	"github.com/professor93/rota/cmd/rota/tui"
	"github.com/professor93/rota/internal/holdwire"
)

// tuiServicesOptions is what the Services tab's backend reads and runs:
// the store at Home and its Terminals directory, the machine's name (Host),
// whether the TUI runs on that machine as its owner (Local) rather than
// over SSH inside the daemon, how to reach the daemon (Dial), how to run
// this rota (Run, selfCmd locally), and the environment the editor is read
// from (Env; nil is this process's).
type tuiServicesOptions struct {
	Home, Terminals, Host string
	Local                 bool
	Dial                  func() (*rotaclient.Client, error)
	Run                   func(args ...string) *exec.Cmd
	Env                   []string
}

// tuiServices is the ServiceBackend over the store's files and `rota
// serve`: the state is read from daemon.pid, the records, sinks.json and
// the unit file (R21), and every action is the command's own, run as a
// child (R23).
type tuiServices struct{ o tuiServicesOptions }

// newTUIServices is the Services tab's backend for the store o names.
func newTUIServices(o tuiServicesOptions) tui.ServiceBackend { return &tuiServices{o: o} }

// tuiServicesActs is every act Act runs: `rota serve` and one of these,
// with nothing after it, so `stop --all` is never one.
var tuiServicesActs = []string{"start", "stop", "install", "uninstall"}

// tuiServicesActWait is how long a run of `rota serve <act>` may hold its
// output open after it has exited: a daemon it started holds none, and one
// that did would otherwise keep Act waiting for ever.
const tuiServicesActWait = 2 * time.Second

// tuiServicesTestWait is the longest a sink test waits for the sinks to
// answer.
const tuiServicesTestWait = 15 * time.Second

// tuiServicesAuditBytes is how much of the end of the daemon's log the
// audit tail reads (R20), and tuiServicesAuditLines how many lines it gives.
const (
	tuiServicesAuditBytes = 64 << 10
	tuiServicesAuditLines = 20
)

// tuiServicesAuditKinds is the start of every message the audit tail keeps.
var tuiServicesAuditKinds = []string{"terminal ", "keyboard ", "invite ", "signed ", "remote control"}

// tuiServicesNoWeb is an invite's refusal where the daemon serves no page.
var tuiServicesNoWeb = errors.New("the rota daemon serves no web page; [server] listen in server.toml gives it one")

func (s *tuiServices) Service(ctx context.Context) (tui.Service, error) {
	if err := ctx.Err(); err != nil {
		return tui.Service{}, err
	}
	return serviceState(s.o), nil
}

// Act runs `rota serve <act>` with no standard input and its output
// captured, and answers its last line; one that exits other than 0 is an
// error in that line. Over SSH nothing is run: the answer says where to.
func (s *tuiServices) Act(ctx context.Context, act string) (string, error) {
	if !slices.Contains(tuiServicesActs, act) {
		return "", fmt.Errorf("rota serve %q is not something the TUI runs", act)
	}
	if !s.o.Local {
		host := tuiServicesClean(s.o.Host)
		if strings.TrimSpace(host) == "" {
			host = "the daemon's machine"
		}
		return "", fmt.Errorf("on %s: rota serve %s", host, act)
	}
	if s.o.Run == nil {
		return "", errors.New("rota cannot run itself here")
	}
	cmd := s.o.Run("serve", act)
	out := &tuiServicesTail{}
	// Whatever input Run gave it is taken away: nil is /dev/null, so a
	// question the command asks is answered by its end, never by the TUI's
	// terminal.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, out, out
	cmd.WaitDelay = tuiServicesActWait
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-done
		return out.last(), fmt.Errorf("rota serve %s: %w", act, ctx.Err())
	}
	said := out.last()
	// A child that exited 0 but left its output held open (WaitDelay cut the
	// wait for it) did what it was asked.
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		err = nil
	}
	if err != nil {
		if said == "" {
			said = tuiServicesClean(err.Error())
		}
		return "", errors.New(said)
	}
	return said, nil
}

// Edit is the editor on the store's server.toml, locally; over SSH there
// is no terminal of the daemon's machine to hand, and it is nil.
func (s *tuiServices) Edit() *exec.Cmd {
	if !s.o.Local {
		return nil
	}
	env := s.o.Env
	if env == nil {
		env = os.Environ()
	}
	return editorCmd(filepath.Join(s.o.Home, api.ConfigName), env)
}

// Invite asks the daemon for an invite lasting ttl, and links its code at
// the address a phone reaches (R22): the API builds its link from the Host
// header, which on a socket is made up, so only the code is taken from it.
func (s *tuiServices) Invite(ctx context.Context, ttl time.Duration) (tui.Invite, error) {
	cfg, err := tuiServicesLoad(filepath.Join(s.o.Home, api.ConfigName))
	if err != nil {
		return tui.Invite{}, errors.New(tuiServicesClean(err.Error()))
	}
	d, _ := holdwire.RunningDaemon(s.o.Terminals)
	base, ok := inviteBase(cfg, d, s.o.Host)
	if !ok {
		return tui.Invite{}, tuiServicesNoWeb
	}
	c, err := s.dial()
	if err != nil {
		return tui.Invite{}, err
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	body, err := json.Marshal(map[string]string{"ttl": tuiServicesTTL(ttl)})
	if err != nil {
		return tui.Invite{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://rota/v1/invites", bytes.NewReader(body))
	if err != nil {
		return tui.Invite{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP().Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the URL is the client's own, and says nothing
		}
		return tui.Invite{}, fmt.Errorf("the rota daemon did not answer: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return tui.Invite{}, fmt.Errorf("the rota daemon's invite could not be read: %w", err)
	}
	var out struct {
		URL     string    `json:"url"`
		Expires time.Time `json:"expires"`
		Error   string    `json:"error"`
	}
	jerr := json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK {
		if jerr == nil && strings.TrimSpace(out.Error) != "" {
			return tui.Invite{}, errors.New(tuiServicesClean(out.Error))
		}
		return tui.Invite{}, fmt.Errorf("the rota daemon answered %s", tuiServicesClean(resp.Status))
	}
	if jerr != nil {
		return tui.Invite{}, fmt.Errorf("the rota daemon's invite could not be read: %w", jerr)
	}
	code, ok := tuiServicesCode(out.URL)
	if !ok {
		return tui.Invite{}, errors.New("the rota daemon's invite held no code")
	}
	return tui.Invite{URL: base + "/invite/" + code, Expires: out.Expires}, nil
}

// TestSink sends a test event to sink, or every sink for "", and waits up
// to 15 seconds for each to answer in sinks.json (notify.Test). The wait
// ends a second before ctx does (R27: each layer outwaits the one inside
// it), so a sink that has not answered is said as no answer, beside the
// answers of those that did, rather than lost with them to ctx. With no
// daemon running nothing is dialled.
func (s *tuiServices) TestSink(ctx context.Context, sink string) ([]tui.SinkOutcome, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	within := tuiServicesTestWait
	// The second's slack covers the daemon check, the dial and the request
	// too, which the daemon answers in process or over loopback.
	if dl, ok := ctx.Deadline(); ok {
		within = min(within, time.Until(dl)-time.Second)
	}
	if within <= 0 {
		return nil, context.DeadlineExceeded
	}
	if _, running := holdwire.RunningDaemon(s.o.Terminals); !running {
		return nil, rotaclient.ErrNoDaemon
	}
	c, err := s.dial()
	if err != nil {
		return nil, err
	}
	type answer struct {
		outs []notify.Outcome
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		outs, err := notify.Test(c, s.o.Terminals, sink, within)
		done <- answer{outs, err}
	}()
	select {
	case a := <-done:
		if a.err != nil {
			return nil, errors.New(tuiServicesClean(a.err.Error()))
		}
		return tuiServicesOutcomes(a.outs), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// dial is the daemon's client, or why there is none.
func (s *tuiServices) dial() (*rotaclient.Client, error) {
	if s.o.Dial == nil {
		return nil, rotaclient.ErrNoDaemon
	}
	return s.o.Dial()
}

// serviceState is the daemon as the store's files say it stands (R21):
// daemon.pid, the sessions' records, sinks.json, server.toml, the log and
// the unit file. A server.toml that cannot be read is said in Err, and
// everything else is still filled in, by the defaults where it decides.
func serviceState(o tuiServicesOptions) tui.Service {
	config := filepath.Join(o.Home, api.ConfigName)
	s := tui.Service{
		Store:  o.Home,
		Ctl:    holdwire.CtlSock(o.Terminals),
		Config: config,
		Unit:   unitPath(o.Home),
		Local:  o.Local,
		Host:   o.Host,
	}
	cfg, err := tuiServicesLoad(config)
	if err != nil {
		s.Err = tuiServicesClean(err.Error())
		cfg = nil
	}
	s.Log = daemonLog(o.Home, cfg)
	if s.Unit != "" {
		_, err := os.Stat(s.Unit)
		s.Installed = err == nil
	}
	d, running := holdwire.RunningDaemon(o.Terminals)
	if running {
		s.Running, s.PID, s.Version, s.Started = true, d.PID, tuiServicesClean(d.Version), d.Started
		s.HTTP, s.SSH, s.SSHKey = tuiServicesClean(d.HTTP), tuiServicesClean(d.SSH), tuiServicesClean(d.SSHHostKey)
	}
	for _, r := range holdwire.Scan(o.Terminals) {
		switch {
		case r.Locked:
			s.Live++
		case r.State == holdwire.StateEnded || r.State == holdwire.StateInterrupted:
			s.Stopped++
		}
	}
	var sinks []notify.Status
	if f, err := notify.ReadStatus(o.Terminals); err == nil && f != nil && running && d.PID != 0 && f.PID == d.PID {
		sinks = f.Sinks
	} else if cfg != nil {
		sinks = notify.Describe(cfg.Events)
	}
	for _, k := range sinks {
		s.Sinks = append(s.Sinks, tuiServicesSink(k))
	}
	if o.Local {
		s.Audit = auditTail(s.Log, tuiServicesAuditLines)
	}
	return s
}

// tuiServicesLoad is the store's server.toml as the daemon reads it
// (serverConfig), or the defaults where there is none.
func tuiServicesLoad(path string) (*api.Config, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return api.DefaultConfig(), nil
	}
	return serverConfig(path)
}

// tuiServicesSink is one sink as the tab shows it, each word on one line.
func tuiServicesSink(k notify.Status) tui.Sink {
	out := tui.Sink{
		Name: tuiServicesClean(k.Name), Type: tuiServicesClean(k.Type), Target: tuiServicesClean(k.Target), State: tuiServicesClean(k.State),
		LastError: tuiServicesClean(k.LastError), Sent: k.Sent, Dropped: k.Dropped,
		LastSent: k.LastSent, LastErrorAt: k.LastErrorAt,
	}
	if t := k.LastTest; t != nil {
		out.LastTest = "delivered"
		if !t.OK {
			out.LastTest = "failed"
			if why := strings.TrimSpace(tuiServicesClean(t.Error)); why != "" {
				out.LastTest += ": " + why
			}
		}
	}
	return out
}

// tuiServicesOutcomes is each sink's answer to a test, as the tab takes it.
func tuiServicesOutcomes(outs []notify.Outcome) []tui.SinkOutcome {
	res := make([]tui.SinkOutcome, 0, len(outs))
	for _, o := range outs {
		res = append(res, tui.SinkOutcome{Sink: tuiServicesClean(o.Sink), Answered: o.Answered, OK: o.OK, Error: tuiServicesClean(o.Error)})
	}
	return res
}

// auditTail is the newest n lines of the daemon's log at path that say who
// did what (R20): a message starting with one of tuiServicesAuditKinds,
// oldest first, each as its time and its message followed by its own
// keys, on one line. Only the last 64 KiB of the log is read, so a long log
// costs no more than a short one. A log that cannot be read has none, and
// neither has one that is not a plain file: it is looked at before it is
// opened, since opening a FIFO would wait for a writer.
func auditTail(path string, n int) []tui.AuditLine {
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	from := max(fi.Size()-tuiServicesAuditBytes, 0)
	raw, err := io.ReadAll(io.NewSectionReader(f, from, fi.Size()-from))
	if err != nil {
		return nil
	}
	if from > 0 {
		// The read began inside a line, whose start is not there to read.
		i := bytes.IndexByte(raw, '\n')
		if i < 0 {
			return nil
		}
		raw = raw[i+1:]
	}
	var out []tui.AuditLine
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 4096), tuiServicesAuditBytes+1)
	for sc.Scan() {
		if l, ok := tuiServicesAudit(sc.Text()); ok {
			out = append(out, l)
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// tuiServicesAudit is one line of the daemon's log, as slog's text handler
// writes it, as an audit line: its time, and its message with the keys
// after it, less the daemon's own pid that every line of its carries. A
// line that is not about one of the audit's kinds is not one.
//
// slog writes a control character in a value as letters (\n, \t, \x1b[1m),
// and a credential right after them would then follow a letter, where
// nothing takes it for one. So each value is read back to what was logged,
// its control sequences each made a space (tuiServicesClean), and only then
// written again, quoted where slog quoted it but with only \ and " escaped,
// so a joiner the cleaning kept stays itself. Last, whatever is shaped like
// a credential is taken out wherever it starts (tuiServicesUnsecret), what
// comes before it whatever it is, and the tab's clean takes out the rest.
func tuiServicesAudit(line string) (tui.AuditLine, bool) {
	var (
		at     time.Time
		msg    string
		hasMsg bool
		rest   []string
		gotPID bool
	)
	for line = strings.TrimLeft(line, " "); line != ""; line = strings.TrimLeft(line, " ") {
		eq := strings.IndexByte(line, '=')
		if eq <= 0 || strings.ContainsAny(line[:eq], " \"") {
			return tui.AuditLine{}, false
		}
		key, val := line[:eq], line[eq+1:]
		token := val
		if strings.HasPrefix(val, `"`) {
			q, err := strconv.QuotedPrefix(val)
			if err != nil {
				return tui.AuditLine{}, false
			}
			token = q
		} else if sp := strings.IndexByte(val, ' '); sp >= 0 {
			token = val[:sp]
		}
		line = val[len(token):]
		plain := token
		if strings.HasPrefix(token, `"`) {
			plain, _ = strconv.Unquote(token)
		}
		plain = tuiServicesClean(plain)
		if strings.HasPrefix(token, `"`) {
			token = `"` + tuiServicesQuote.Replace(plain) + `"`
		} else {
			token = plain
		}
		switch {
		case key == "time" && at.IsZero() && !hasMsg:
			at, _ = time.Parse(time.RFC3339Nano, plain)
		case key == "level" && !hasMsg:
		case key == "msg" && !hasMsg:
			msg, hasMsg = strings.Join(strings.Fields(plain), " "), true
		case key == "pid" && hasMsg && !gotPID && len(rest) == 0:
			gotPID = true // the daemon's own, which slog's With put first
		default:
			if hasMsg {
				rest = append(rest, key+"="+token)
			}
		}
	}
	if !hasMsg || !slices.ContainsFunc(tuiServicesAuditKinds, func(k string) bool { return strings.HasPrefix(msg, k) }) {
		return tui.AuditLine{}, false
	}
	text := strings.Join(append([]string{msg}, rest...), " ")
	return tui.AuditLine{At: at, Text: tuiServicesUnsecret(tuiServicesClean(text))}, true
}

// tuiServicesQuote escapes what a quoted value must, for a value already
// cleaned of everything else.
var tuiServicesQuote = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// The shapes tuiServicesUnsecret takes out, wherever they start: wire's
// credential (sk-ant- and 16 key characters) with nothing asked of what
// comes before it, and what is left of one whose first letters something
// took, ant- and 20 key characters among which a digit, _ or a capital
// stands, as in every key and in no run of plain words. Besides, the other
// providers' keys as the API's events take them out (api's otherSecret):
// an OpenAI key (sk-, sk-proj-…) or an xAI key (xai-…) standing as a word
// of its own.
var (
	tuiServicesKey      = regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{16,}`)
	tuiServicesKeyTail  = regexp.MustCompile(`ant-[A-Za-z0-9_-]{20,}`)
	tuiServicesKeyOther = regexp.MustCompile(`(^|[^A-Za-z0-9])(sk|xai)-[A-Za-z0-9_-]{16,}`)
)

// tuiServicesUnsecret is s with every credential taken out, in
// wire.Unsecret's words, whatever character stands before it: a letter a
// joiner or an escape left there does not make one a word of something
// else's. A long run after ant- with a digit, _ or a capital in it is taken
// for one too, and so are an OpenAI and an xAI key.
func tuiServicesUnsecret(s string) string {
	s = tuiServicesKey.ReplaceAllString(s, "sk-ant-[not repeated]")
	s = tuiServicesKeyTail.ReplaceAllStringFunc(s, func(run string) string {
		if strings.ContainsFunc(run[len("ant-"):], func(r rune) bool { return r == '_' || unicode.IsDigit(r) || unicode.IsUpper(r) }) {
			return "ant-[not repeated]"
		}
		return run
	})
	return tuiServicesKeyOther.ReplaceAllString(s, "${1}${2}-[not repeated]")
}

// tuiServicesClean is s on one line with nothing a terminal would act on: a
// control sequence (after ESC, or CSI's 0x9b, its parameters and final
// byte, or a string up to its terminator) is one space, and so is every
// other control or unprintable character and every byte that is not UTF-8.
// Taking a sequence out whole, rather than its ESC alone, leaves no [1m to
// stand before a word, so a credential after one is still a word of its own.
func tuiServicesClean(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == 0x1b:
			i += size + tuiServicesEscape(s[i+size:])
			b.WriteByte(' ')
			continue
		case r == 0x9b, r == utf8.RuneError && size == 1 && s[i] == 0x9b:
			// CSI as one character, U+009B or the lone byte 0x9b.
			i += size + tuiServicesEscape("["+s[i+size:]) - 1
			b.WriteByte(' ')
			continue
		case r == 0x200c, r == 0x200d:
			// The joiners, which join an emoji or a word: the tab's clean
			// keeps them too.
			b.WriteString(s[i : i+size])
		case r == utf8.RuneError && size == 1, r != ' ' && !unicode.IsPrint(r):
			b.WriteByte(' ')
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// tuiServicesEscape is how many bytes of rest, what follows an ESC, belong
// to its sequence: a CSI's parameters, intermediates and final byte; an
// OSC, DCS, SOS, PM or APC string up to BEL or ESC \; or any intermediate
// bytes and the final byte of any other escape.
func tuiServicesEscape(rest string) int {
	if rest == "" {
		return 0
	}
	switch rest[0] {
	case 0x1b:
		return 0 // ESC ESC: the second starts a sequence of its own
	case '[':
		i := 1
		for i < len(rest) && rest[i] >= 0x20 && rest[i] <= 0x3f {
			i++
		}
		if i < len(rest) && rest[i] >= 0x40 && rest[i] <= 0x7e {
			i++
		}
		return i
	case ']', 'P', 'X', '^', '_':
		for i := 1; i < len(rest); i++ {
			if rest[i] == 0x07 {
				return i + 1
			}
			if rest[i] == 0x1b && i+1 < len(rest) && rest[i+1] == '\\' {
				return i + 2
			}
		}
		return len(rest)
	}
	// nF and Fp/Fe/Fs escapes: intermediates 0x20–0x2F, then one final
	// byte, as ESC ( B and ESC % G.
	i := 0
	for i < len(rest) && rest[i] >= 0x20 && rest[i] <= 0x2f {
		i++
	}
	if i < len(rest) && rest[i] >= 0x30 && rest[i] <= 0x7e {
		return i + 1
	}
	if i > 0 {
		return i
	}
	_, size := utf8.DecodeRuneInString(rest)
	return size
}

// editorCmd is the editor on path (R24): $VISUAL, else $EDITOR, else vi,
// as env has them, split on spaces, with path as one more argument. No
// shell is between: a word of either variable is an argument, never a
// command. Its environment is env; the editor's name is looked up on this
// process's PATH, which is env's own wherever env is this process's.
func editorCmd(path string, env []string) *exec.Cmd {
	words := strings.Fields(tuiServicesEnv(env, "VISUAL"))
	if len(words) == 0 {
		words = strings.Fields(tuiServicesEnv(env, "EDITOR"))
	}
	if len(words) == 0 {
		words = []string{"vi"}
	}
	cmd := exec.Command(words[0], append(words[1:], path)...)
	cmd.Env = env
	return cmd
}

// tuiServicesEnv is the last value env gives name, as the environment a
// program is started with is read.
func tuiServicesEnv(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], name+"="); ok {
			return v
		}
	}
	return ""
}

// inviteBase is where an invite's link begins (R22): [events] link when it
// is set, else the daemon's own HTTP address, with host, this machine's
// name, for an address on every interface, and https where [tls] is set.
// There is none while the daemon serves no HTTP, so no page to invite to.
// cfg is server.toml as it is now, which an edit since the daemon started
// may have changed; R24's line after an edit says to restart it.
func inviteBase(cfg *api.Config, d *holdwire.Daemon, host string) (string, bool) {
	if d == nil || d.HTTP == "" {
		return "", false
	}
	if cfg != nil && cfg.Events.Link != "" {
		return strings.TrimRight(cfg.Events.Link, "/"), true
	}
	h, port, err := net.SplitHostPort(d.HTTP)
	if err != nil {
		return "", false
	}
	if ip := net.ParseIP(h); h == "" || ip != nil && ip.IsUnspecified() {
		h = host
		if h == "" {
			h = "localhost"
		}
	}
	scheme := "http"
	if cfg != nil && cfg.TLS.Cert != "" {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(h, port), true
}

// tuiServicesCode is the invite's code in the link the API answered: what
// follows /invite/, and only a code, nothing that would move the link
// elsewhere.
func tuiServicesCode(link string) (string, bool) {
	_, code, ok := strings.Cut(link, "/invite/")
	if !ok || code == "" {
		return "", false
	}
	for _, c := range code {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return "", false
		}
	}
	return code, true
}

// tuiServicesTTL is ttl as the API reads one, without its zero parts:
// "10m", not "10m0s".
func tuiServicesTTL(ttl time.Duration) string {
	s := ttl.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// tuiServicesTail keeps the end of what a command says, enough for its
// last lines, however much it says.
type tuiServicesTail struct{ b []byte }

func (t *tuiServicesTail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if over := len(t.b) - 8<<10; over > 0 {
		t.b = slices.Delete(t.b, 0, over)
	}
	return len(p), nil
}

// last is the last line that says something, on one line.
func (t *tuiServicesTail) last() string {
	lines := strings.Split(string(t.b), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(tuiServicesClean(lines[i])); l != "" {
			return l
		}
	}
	return ""
}
