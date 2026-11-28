package tui

import (
	"context"
	"os/exec"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
)

// The TUI's contract for held sessions and the daemon's services (phase 4):
// what the Sessions and Services tabs ask of the program, beside Backend.
// Options.Sessions and Options.Services carry them; nil means held sessions
// and the daemon are not offered here.

// SessionBackend is how the Sessions tab reaches the daemon's held
// sessions. Every call that takes a context must end once it does. Sessions,
// Resume, Move, Forget, Stop, Watch and Attach answer client.ErrNoDaemon
// when no daemon runs; only Create starts one, and Conversations reads the
// accounts, not the daemon.
//
// A size is the requester's: the TUI's own cols×rows, never 0×0. A zero
// size is left out of the request, and the server then starts the session
// at 120×40 (R7).
//
// Its Watch answers a termStream, which is unexported, so nothing outside
// this package can write its own Watch: NewSessions is its one
// implementation, over the daemon's client.
type SessionBackend interface {
	// Sessions is every session the daemon holds, live and stopped:
	// GET /v1/terminals. It is client.ErrNoDaemon when no daemon runs.
	Sessions(ctx context.Context) ([]client.Session, error)
	// Conversations is the recent conversations each account's home holds,
	// which a session could resume: GET /v1/accounts?sessions=1&recent=10.
	Conversations(ctx context.Context) ([]Conversation, error)
	// Create starts a held session as n says, starting the daemon when
	// none runs; startedDaemon says it did.
	Create(ctx context.Context, n NewSession) (s client.Session, startedDaemon bool, err error)
	// Resume starts a stopped session again on its conversation, at
	// cols×rows: PATCH /v1/terminals/{id} {"resume":true}.
	Resume(ctx context.Context, id string, cols, rows int) (client.Session, error)
	// Move moves a session's chat to account; a stopped one starts there
	// at cols×rows. A move that costs something is refused with Reason
	// "confirm" (*client.Refusal) unless confirm is set.
	Move(ctx context.Context, id string, account int, confirm bool, cols, rows int) (client.Session, error)
	// Forget removes a stopped session's record.
	Forget(ctx context.Context, id string) error
	// Stop stops a live session.
	Stop(ctx context.Context, id string) error
	// Watch attaches to a session watching, for the preview.
	Watch(ctx context.Context, id string) (termStream, error)
	// Attach is phase 2's attach to a session, the command to hand the
	// terminal to; watch attaches without the keyboard.
	Attach(id string, watch bool) (Attachment, error)
	// Defaults is what a new session starts with here. It does no I/O.
	Defaults() Defaults
}

// termStream is a watch attach as the preview reads it: *client.Term's
// Hello, Next and Close, and nothing that types, resizes or takes the
// keyboard.
type termStream interface {
	Hello() client.Hello
	Next() (client.Frame, error)
	Close() error
}

// Attachment is an attach to hand the terminal to. Said is the one line
// the attach ended with, read after Run returns.
//
// It keeps Attached's two rules. Run leaves no read of the reader SetStdin
// gave it pending when it returns: the TUI reads that input again at once,
// and a read left behind would take the next key typed to the TUI into the
// session just left. And SetStderr is always given os.Stderr, which over
// SSH is the daemon's stderr, not the person's channel: what the person
// should read goes to the SetStdout writer.
type Attachment interface {
	tea.ExecCommand
	Said() string
}

// Defaults is what a new session starts with here: the folder (Cwd), the
// host the daemon runs on and its store. OwnEnv says a session starts with
// this terminal's environment rather than the daemon's, and RemoteControl
// that Remote Control may be asked for, which only the control socket
// takes. Inside is the id of the held session this TUI runs in, "" when
// none: the Sessions tab never attaches to it, which would feed it its own
// output.
type Defaults struct {
	Cwd, Host, Store      string
	OwnEnv, RemoteControl bool
	Inside                string
}

// NewSession is a session to start: on Account, or the rotation's choice
// when it is 0, in Cwd, named Label, on the conversation Resume when set,
// in a git worktree of Claude Code's when Worktree is set, with Remote
// Control when asked, at Cols×Rows.
type NewSession struct {
	Account                 int
	Cwd, Label, Resume      string
	Worktree, RemoteControl bool
	Cols, Rows              int
}

// Conversation is one conversation an account's home holds, as the
// listing writes sessions.Session: the account and its label, the
// provider, the conversation's id, its name, the folder it ran in, when it
// was last written, and whether it is in the shared home.
type Conversation struct {
	Account  int       `json:"account,omitempty"`
	Label    string    `json:"label,omitempty"`
	Provider string    `json:"provider"`
	ID       string    `json:"id"`
	Name     string    `json:"name,omitempty"`
	Dir      string    `json:"dir,omitempty"`
	At       time.Time `json:"at"`
	Shared   bool      `json:"shared,omitempty"`
}

// ServiceBackend is how the Services tab reads the daemon and acts on it.
// Every call that takes a context must end once it does.
type ServiceBackend interface {
	// Service is the daemon as the store's files say it stands.
	Service(ctx context.Context) (Service, error)
	// Act runs `rota serve <act>`, act being "start", "stop", "install" or
	// "uninstall", and answers the last line it said. Only where
	// Service.Local.
	Act(ctx context.Context, act string) (said string, err error)
	// Edit is $EDITOR on server.toml, to hand the terminal to; nil where
	// there is no terminal to hand. Making it may look on disk for the
	// editor, so a tab calls it inside a command, never in Update, and
	// checks for nil before it wraps it in execTail, as the login's hand
	// does.
	Edit() *exec.Cmd
	// Invite asks for an invite that lasts ttl.
	Invite(ctx context.Context, ttl time.Duration) (Invite, error)
	// TestSink sends a test event to sink, or to every sink when it is "".
	TestSink(ctx context.Context, sink string) ([]SinkOutcome, error)
}

// Service is the daemon: whether it runs, its pid, version and start;
// where its store, control socket, log, config and service unit are, and
// whether the unit is installed; its web and SSH addresses, and SSHKey,
// the SSH host key's SHA256 fingerprint; how many sessions are live and
// stopped; its sinks; and the audit tail, nil where it is not Local. Local
// says the TUI runs on the daemon's machine, as its owner; otherwise Host
// names that machine. Err is why the state could not be read in full.
type Service struct {
	Running bool
	PID     int
	Version string
	Started time.Time

	Store, Ctl, Log, Config, Unit string
	Installed                     bool

	HTTP, SSH, SSHKey string

	Live, Stopped int

	Sinks []Sink
	Audit []AuditLine

	Local     bool
	Host, Err string
}

// Sink is one place events go: its name, type, target and state, its last
// error and last test, how many events it sent and dropped, and when it
// last sent and last failed.
type Sink struct {
	Name, Type, Target, State, LastError, LastTest string
	Sent, Dropped                                  int
	LastSent, LastErrorAt                          time.Time
}

// SinkOutcome is how one sink took a test: whether it answered, and
// whether that answer was a success, or the error.
type SinkOutcome struct {
	Sink         string
	Answered, OK bool
	Error        string
}

// AuditLine is one line of the daemon's audit tail.
type AuditLine struct {
	At   time.Time
	Text string
}

// Invite is a link that lets someone in, until Expires.
type Invite struct {
	URL     string
	Expires time.Time
}

// sessionsMsg is what the Sessions tab's poll read: the daemon's sessions,
// or why they could not be read. The Services tab reads it too, for the
// viewers.
type sessionsMsg struct {
	List []client.Session
	Err  error
}
