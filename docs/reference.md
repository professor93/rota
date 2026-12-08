# rota

Run several AI coding CLIs across several accounts, without ever switching
the account you are logged into.

A *rota* is a roster of people taking turns, and that is what this keeps.
Register each account once, give it a place in the queue, and ask:
`rota run "…"` on the command line, or `POST /v1/run` over HTTP. rota takes
the first account still under its threshold and moves on to the next when it
is spent. Name one instead — `rota run 2 …`, `POST /v1/accounts/2/run` — and
that decision is yours again.

Providers: **claude**, **codex**, **grok**. A fourth, kimi, is built in but
not offered for login until its service completes a sign-in; see Providers.

One library, and the rest are examples of using it:

| Piece | Import path | Depends on |
|---|---|---|
| the SDK: accounts, logins, tokens, running an agent | `rota/lib` | the Go standard library, nothing else |
| an optional account store: files, or your own backend | `rota/store` | `rota/lib` |
| which account to spend, and when to move on | `rota/rotation` | `rota/lib`, `rota/store` |
| the shapes a transport needs: views, uploads, fields | `rota/wire` | `rota/lib` |
| reading an answer: blocks, events, questions | `rota/message` | `rota/lib` |
| what the vendor CLIs are doing: running now, resumable conversations | `rota/sessions` | `rota/lib`, `rota/store` |
| an HTTP server with a playground | `rota/api` | all of the above |
| the command, a module of its own | `./cmd/rota` | all of the above |

The table's short names are this repository's layout; the module paths are
`github.com/professor93/rota` and, for the SDK alone,
`github.com/professor93/rota/lib` — the one line an outside program needs.
The command is the module `github.com/professor93/rota/cmd/rota`, which
requires the other at a released version.

`rota/lib` is a Go library and nothing else. You call it with Go values and
get Go values back — begin a login, finish it, refresh a token, read a
quota, stage a credential, run an agent — and it has no opinion about where
accounts are kept, which one you ought to spend, what a form should show, or
how any of it looks as JSON. Those are decisions an application makes, so
they live in packages an application can take or leave. The command and the
HTTP server are two applications that took them; a third is free to keep
accounts in Postgres, pick by price, and never import a line of the rest.

**The SDK and the server packages have no third-party dependencies.** Their
module, `github.com/professor93/rota`, has no `go.sum`, nothing to audit, and
nothing to update. The `rota` program is a module of its own, so whatever it
comes to need never reaches a program that imports them. It uses
github.com/charmbracelet/x/vt, with ultraviolet and x/ansi from the same
authors, to keep the screen of each held session; Bubble Tea, Lip Gloss and
Bubbles, charm.land's bubbletea, lipgloss and bubbles, with
github.com/charmbracelet/colorprofile, for the TUI, and rsc.io/qr v0.2.0
for an invite's QR code there; golang.org/x/crypto/ssh for its SSH server;
github.com/muesli/cancelreader to stop reading a terminal when an attach
ends; and golang.org/x/sys to drop, on Linux, what was typed at the
terminal before it is given back. Go 1.27 removed the last temptation:
`encoding/json/v2` is standard library now, so the hand-rolled JSON layer
is gone and nothing here reaches for a faster JSON package. It was not
always so: the server began on a router framework, which cost 23 modules
and 100 packages —
including an HTTP/3 stack, a MongoDB driver, protobuf, a YAML parser and a
2018 commit of an abandoned library — to provide path matching the standard
library has done since Go 1.22, plus a map alias. Removing it took the binary
from 21.2 MB to 7.4 MB.

`rota/lib` takes values and returns values: it reads and writes none of *your*
storage — a program that keeps accounts in its own database never links the
store package. Verified by building an application against `rota/lib` alone:
its binary contains no symbol from `rota/store`, `rota/rotation`, `rota/wire`
or `rota/message`.

It does touch the disk, in one place and for one reason: staging a credential
file into the private home a vendor CLI is about to read, and reading that
file back afterwards in case the CLI rotated the token in it — for claude,
the account's own login in Claude Code's credential store inside that home.
That is the act of running an agent, which is what the SDK is for. Where
*accounts* live is still none of its business.

It also reads no environment at all — a test scans the sources so the rule
cannot erode. The child's environment is what the application passes as
Command.BaseEnv; which variables are secret is the application's fact, kept
in `rota/store` (HideFromAgents, HostEnv), where `ROTA_HOME` is declared by
the package that defines it and `ROTA_TOKEN` by the command. lib never
hears either name.

**In this manual.** [How it works](#how-it-works-and-why-nothing-is-faked) ·
[Install](#install) · [The command](#the-command) ·
[The HTTP API](#the-http-api) · [Models and effort](#models-and-effort) ·
[Providers](#providers) · [Quota](#quota) ·
[Token lifetimes](#token-lifetimes) · [Storage](#storage) ·
[Using the library](#using-the-library) · [Performance](#performance) ·
[Layout](#layout)

## How it works, and why nothing is faked

rota is not a proxy. It never speaks a provider's inference API, never
rewrites a request, and never pretends to be someone else's client. It
launches the vendor's real CLI with a credential you own, so the provider
sees its genuine first-party client because it *is* that client.

Only what no CLI exposes is implemented here: logging an account in,
refreshing its token, and reading its quota — plain documented OAuth
endpoints, called with an honest `rota/<version>` user agent, the version
`rota version` prints.

Nothing global changes: a plain `claude` or `codex` in another terminal keeps
whatever account it was already using, and two rota runs can sit on two
different accounts at once.

## Install

The short way is the installer in the repository root — see the top-level
README. What follows builds from source.

Go 1.27 or newer — released 2026-08-19, and the default GOTOOLCHAIN=auto
fetches it on its own. rota uses one thing that arrived in it,
`encoding/json/v2`.

```sh
go build -trimpath -ldflags='-s -w' -o rota ./cmd/rota
ln -sf "$PWD/rota" ~/.local/bin/rota      # or anywhere on your PATH
```

A link rather than a copy, so rebuilding is one command and the next `rota`
you type is the one you just built. `go install ./cmd/rota` works too and puts
it in `$(go env GOPATH)/bin`, but then every rebuild needs installing again.

To test a checkout, name the workspace rather than the root:

```sh
go vet work && go test work
```

The program is a module of its own, and `./...` at the root stops at a
module's edge, so `go test ./...` tests the SDK and the server and leaves the
program out. `work` is every package of both modules `go.work` lists.

### On encoding/json/v2

rota reads and writes JSON with `encoding/json/v2`. In Go 1.27 the original
package is still the original implementation — v1 is only rebuilt on top of
v2 under a GOEXPERIMENT — so this is a real change of parser, not a rename.

It is not a drop-in, and `lib/jsonx.go` is the one place that says how rota
handles the six differences that matter here:

| | encoding/json | v2 |
|---|---|---|
| `omitempty` on a number or bool | omits the zero | keeps it |
| `omitempty` on a `RawMessage` | omits when empty in Go | omits when it *encodes* empty, so a deliberate `{}` disappears |
| a nil slice or map | `null` | `[]`, `{}` |
| a map's keys | written sorted | written in whatever order the map hands them out, which changes from run to run |
| object names | matched case-insensitively | matched exactly |
| duplicate names, invalid UTF-8 | last wins, replaced | rejected |

The first four change what rota writes, so every affected field now says
`omitzero`, which means under both packages exactly what `omitempty` used to
mean here, nil slices are still written as null, and rota asks the package
for a map's keys in sorted order (`jsonv2.Deterministic`), so the same value
is always the same bytes. A struct's fields
keep the order they are declared in. `lib/jsonwire_test.go` pins the
resulting bytes, because they are the on-disk account store, the HTTP replies
and what `rota --json` prints.

The last two change what rota can read, and only for JSON that arrives from
somewhere else — a provider's token endpoint, a vendor CLI's event stream, an
API request body. Those keep the old rules, applied in one named place rather
than assumed at nine call sites: tightening them would have rejected replies
that have always been accepted, and the failure would have been a silently
empty field rather than an error.

Be honest about what this bought: on rota's own benchmarks it is a wash —
argv building, event scanning and account rendering all land within noise of
where they were. The reasons to have done it are that v1 is now the legacy
implementation, that rejecting duplicate object names is a better default
than taking the last one, and that v2 does not escape HTML, which is what
every JSON path here already had to ask for by hand.

## The command

```sh
rota                          # on a terminal: the TUI, every account at a glance
rota "summarize this repo"    # the usual thing: no verb at all
rota 2 "summarize this repo"  # ...on account 2

rota login                    # start a claude login: prints a URL, then waits for the code
rota login codex              # ...for another provider
rota login --long             # a year-long token for an account already here
rota login --key              # an account on a Claude Console API key, pasted, not shown
rota login 2 --token          # paste a `claude setup-token` token as account 2's long-lived one
rota login <login-id> <code>  # finish a login later, or one begun off a terminal or with --json
rota login <login-id>         # finish a delegated login, which takes no code (grok)
rota login 2                  # sign account 2 in again: only account 2's approval finishes it
rota login 2 --web            # ...taking the code from a one-time page, from a phone or another machine
rota list                     # every account, in rotation order, with usage
rota list --short             # the same, reading no usage from any provider
rota list --sessions          # ...and what is running, and what could resume
rota list claude -r           # one provider, forcing a quota refresh
rota run "summarize this repo"     # ask whichever account the rotation picks
rota run 2 "summarize this repo"   # ask account 2 instead
rota run 2 --stateless "2+2?"      # no session, no settings/memory, throwaway claude home (claude, codex)
rota run 2 "explain it" --with deltas  # each fragment as it is written, not just each finished piece
rota run 2 "explain it" --with raw   # the provider's own events too, as JSON
rota run 2 "explain it" --with blocks,ask   # readings beside the answer: fences split, the question read
rota run 2 -m sonnet -e low "hi"   # every everyday run flag has a short: -m -e -s -c -r -t -S
rota run 2 "start here" --input    # keep the run open and type more messages into it
rota send 7f3c1a5d "and the tests?"  # send into that run from another terminal
rota run                      # open the rotation's account in its own CLI
rota run 2                    # open account 2's CLI, as it comes
rota run 2 --share            # the same, watchable from this machine's terminal page
rota run --share=watch --label api   # ...offered to be read and never typed into
rota run 2 --detach --label api   # held by this store's daemon instead, with no terminal open
rota send api "and the tests?"    # type into that held session, once its CLI is ready for it
rota set 2 --order 1          # put account 2 first in the queue (0 = out of it)
rota set 2 --threshold 80     # move on to the next account at 80% usage
rota set 2                    # what account 2 is set to
rota set 2 --cwd ~/src/api --config ~/.rota/api-memory
rota set 2 --sessions own     # its conversations are nobody else's (shared by default)
rota set 2 --long forget      # throw away its long-lived token
rota login 6                  # an account whose CLI keeps its own credentials, through that CLI
rota remove 2 5               # forget accounts, and the homes rota made for them
rota serve 8787 --token=T     # serve the HTTP API and its playground
rota serve --config ./server.toml   # one file instead of the flags below
rota serve --print-config     # what it would serve with, and where each value came from
rota serve passwd alice --role control  # a [[users]] block to paste into that file
rota serve token ci --role watch        # a second bearer token, and its [[tokens]] block
rota serve invite --ttl 10m   # ask a running server for a single-use watcher's link
rota serve start              # this store's daemon, whose held sessions outlive every terminal
rota serve status             # whether it runs, where, and how many sessions it holds
rota serve stop               # stop it; its sessions go on running (--all ends them too)
rota serve install            # run it under systemd or launchd, from login and through a restart
rota serve uninstall          # take it back from them; its sessions go on running
rota version                  # which rota this is
```

Bare `rota`, with no command, opens the TUI when both its input and its
output are a terminal, on Linux and macOS, and the terminal is not a dumb
one; anywhere else — a pipe, a script, CI, Windows — and as `rota --json`,
it prints the short usage and exits 0, as it always has. *[The
TUI](#the-tui)*, after the flags, is the whole of it.

### Every command, and every flag it takes

`--json` works before a command or among its flags and turns that command's
output into one machine-readable document. `rota --help` is the paragraph
version of this; `rota <command> -h` is one command's flags with their
defaults. `ls` and `rm` are accepted for `list` and `remove`; `help` is
`--help`; and `rota version`, or `rota --version`, prints the version.

**`rota login [provider | login-id | account-id] [code]`** — one verb for
every way an account is signed in.

| | |
|---|---|
| `--long` | ask for a year-long token for an account already here — see *A token that outlives the window* |
| `--key` | an account of its own on a Claude Console API key, read with echo off from the terminal, or as one line of standard input — see *An account on an API key* |
| `--label <name>` | with `--key`: what to call the account; otherwise it is `api key ...` and the key's last four characters |
| `--token` | after an account id: a token from `claude setup-token`, read the same way, stored as that account's long-lived token |
| `--yes` | after an account id: go ahead without asking where signing it in would take a keychain item Claude Code sealed; it asks only where one can exist (macOS), and changes nothing elsewhere — see *Sealed* |
| `--provider <name>` | the provider, spelled out where a bare name would read as something else |
| `--web [addr]` | take the code, the key of `--key` or the token of `--token` from a one-time page on `addr` instead of the terminal — see *A one-time page for the code* |

Neither `--key` nor `--token` takes its credential on the command line, where
every process on the machine and the shell's history could read it: written
there, it is refused without being repeated.

An account id signs that account in again, and how depends on who keeps its
credential. For an account whose login rota holds, dead or alive, it starts an
ordinary login on that account's provider: it prints the URL and the account to
approve as, and is finished as any login is: on a terminal it waits for the
code, and otherwise `rota login <login-id> <code>` finishes it (`--json` prints
the login as `POST /v1/login` answers it, with `account` set to the id). Only
that account's approval finishes it. Approved as another account or as one rota
does not hold, it is refused, saying who approved and which account was named.
A reply that names nobody is refused, naming the account, and a login whose
account has been removed meanwhile is refused, saying so. Nothing is written, no
account is added, and the login stays parked; a refusal that can be put right
by approving gives the URL again, and approving as the right account and giving
the new code finishes the same login. An account rota knows by an e-mail and
no uuid takes the approval of that e-mail, and learns its uuid from it. The
same e-mail under a different
account id at the provider is not the account, so approving again would not
help: the refusal shows both ids, `rota login <provider>` makes it an account of
its own, and `rota remove <id>` drops the old one. Nothing but `--yes` may
follow the id here, since there is no vendor CLI to pass anything to. A claude
account's running sessions keep their present login until they end, as after
any login. On macOS, a claude account whose home's keychain item Claude Code
sealed is told what writing its login there takes before anything begins, and
asked (*Sealed*).

Not every account has a sign-in to start, and those are refused with what to
do instead. An account on an API key is given its key with `rota login --key`
(a grok key, with `rota login grok`): the same key again is the same account,
and a different one makes an account of its own. An account rota knows by no
uuid or e-mail cannot be matched to any approval, so `rota login <provider>`
signs in whoever approves as an account of its own, and `rota remove` drops the
old one.

For an account whose CLI keeps its own credentials, the id runs that CLI's own
login, and anything after the id is passed to it (`--region mainland-cn`, say).

**`rota list [provider]`**

| | |
|---|---|
| `-r`, `--refresh` | read the quotas now, rather than using the five-minute cache |
| `-s`, `--short` | what is already known, reading no usage; a home that needs rescuing is rescued all the same (see *Stranded*) |
| `--sessions` | also what the CLIs are running, what could be resumed, and the held sessions, when there are any |
| `--all` | with `--sessions`: every conversation, not five per account |

**`rota run [id] [prompt]`** — with no prompt it opens the CLI itself.

| | |
|---|---|
| `-p`, `--print` | the prompt as a flag; also how a prompt that is nothing but digits is written |
| `-m`, `--model` | the model; the provider's default when empty |
| `-e`, `--effort` | reasoning effort, for providers that have one |
| `-s`, `--stream` | print events as they happen rather than one answer at the end |
| `--input` | keep the run open and read more messages from stdin; implies `--stream` |
| `--with <names>` | readings to add beside the answer: a comma list, or the flag repeated |
| `--cwd <dir>` | where the run starts, when the account names none |
| `-t`, `--timeout` | give up after this long |
| `--permission-mode` | how the agent asks before acting |
| `--sandbox` | sandbox profile, for providers that have one |
| `--system-prompt` | instructions added before the prompt |
| `-r`, `--resume [id]` | continue an earlier conversation; on its own, the most recent |
| `-c`, `--continue` | continue the most recent conversation in this directory |
| `--session <id>` | name a new conversation with this id, so it can be resumed later |
| `--fork` | with `--resume`: branch into a new conversation instead of continuing it |
| `--json-schema` | constrain the answer to this JSON Schema |
| `-S`, `--stateless` | no session saved, no settings, memory or rules read (claude, codex) |
| `-v` | also report, on stderr, which account ran and how to resume |
| `--json` | the whole result: cost, usage, session id, exit status |
| `-i`, `--interactive` | open the CLI as it comes instead of asking it anything |
| `--share[=control\|watch]` | open the CLI here *and* offer this terminal to a rota server on this machine |
| `--detach` | hand the CLI to a session this store's daemon holds instead of to this terminal, and return; the CLI's arguments after `--` or `-i`, and no prompt. The daemon reads those arguments for Remote Control, which `--` alone does not: one that asks for it turns the account's setting on for good first — see *[The daemon](#the-daemon)* and *[Remote Control](#remote-control)* |
| `--attach <session>` | this terminal on a held session, by its name, label, folder or id, as `rota send` finds one: what it shows, and what you type goes to it; `Ctrl-\` then `d` leaves it running. The line it ends with is text, `--json` or not. Linux and macOS |
| `--label <name>` | what to call that shared terminal, or that held session, in the listing |
| `--remote-control[=name]` | open a claude account's Claude Code with its own Remote Control on, turning the account's setting on first; a name is handed over as `--remote-control=name`, and one that starts with `-`, holds a control, format or line-break character (U+202E, a zero-width space or U+2028, say, and a zero-width joiner, so an emoji sequence such as 🏳️‍🌈 is refused too), or is longer than 64 characters is a usage error, *remote_control's name is at most 64 characters, does not start with -, and holds no control, format or line-break character* — see *Remote Control* |
| `--` | everything after it belongs to the vendor CLI, untouched |

`^C`, `SIGTERM` or the terminal closing during a run with a prompt stops the
CLI as well as rota. The CLI is in a process group of its own, so the signal
reaches rota alone: rota asks the CLI and whatever it started to end, kills
what has not after three seconds, and then exits 130. With `--stream` the last
event is an `error` that says `interrupted`. A run started under `nohup`
outlives its terminal, as any command does.

**`rota send <run-or-session> [text]`** — into a run started with
`--input`, or, with no run of that id, into a held session named by its id,
the start of one, or its name (see *Sending into a held session* in *[The
daemon](#the-daemon)*).

| | |
|---|---|
| `--steer` | interrupt first, so the message starts the next turn |
| `--interrupt` | stop the tool the agent is running, and send nothing |
| `--close` | no more messages: the run finishes its turn and exits |
| `--force` | a held session: type even while its CLI waits on its person for a permission or a question, where Enter may approve a tool. A run takes it and has no use for it |

**`rota set <id>`** — with no flags it prints what the account is set to.

| | |
|---|---|
| `--order <place>` | a number, or `first`, `last`, `up`, `down`, `before:<id>`, `after:<id>`, `0`/`out` |
| `--threshold <pct>` | the usage at which the rotation moves on, 1 to 100 |
| `--cwd <dir>` | where this account's runs start |
| `--config <dir>` | its own CLI configuration, and the private home its credentials are staged in; never another account's home, and for claude not changed while Claude Code runs in the present one. A claude account with one runs on a token there, without Remote Control |
| `--sessions <where>` | where a claude account's conversations live: `shared`, `own`, or a directory |
| `--remote-control on\|off` | a claude account's own `.claude.json`, which Claude Code's Remote Control needs — see *Remote Control* |
| `--long forget` | throw away its long-lived token; the only value the flag takes |
| `--clear` | forget `cwd`, `config`, `sessions` and `remote-control`, back to the defaults |

**`rota remove <id>...`** takes no flags. A claude account's daemon is
stopped first, and on macOS its keychain item goes before its home does.

**`rota serve [address]`** — every flag here can be written in `server.toml`
instead; see *One file for the server*.

| | |
|---|---|
| `--config <path>` | the file to read the rest of this from (default `<store dir>/server.toml`) |
| `--print-config` | print what it would serve with, and where each value came from, then exit |
| `--token <secret>` | the bearer token every request must carry; prefer `ROTA_TOKEN` |
| `--root <dir>` | confine cwd, uploads and extra directories here; repeatable |
| `--timeout` | hard cap on one run |
| `--max-concurrent` | how many CLIs may run at once |
| `--refresh-every` | how often to rotate expiring tokens and re-read usage; `0` turns it off |
| `--tls-cert`, `--tls-key` | the certificate pair; together or not at all |
| `--allow-dangerous` | permit permission-bypass and full-access options |
| `--allow-raw-flags` | let callers pass flags straight to the vendor CLI |
| `--quiet` | log warnings and errors only |
| `--log-file <path>` | log to this file instead of stderr; absolute, rotated at 20 MiB — see *A log file instead of the terminal* |

**`rota serve passwd <name>`** and **`rota serve token <name>`** take
`--role control|watch` and print a block to paste. **`rota serve invite`**
takes `--ttl` (ten minutes by default, a day at most) and `--config`, and
asks a server that is already running for the link. None of the three serves
anything; see *The principals*.

**`rota serve watch <id>`** is internal: started by `rota run`, it keeps the
account's login alive while its CLI runs (see *Watched*). It is not meant to be
typed.

**`rota serve claim <pid> <count>`** is internal too, the *claim helper*:
started by an interactive `rota run` of a codex account, it holds the
account's claim until the CLI exits (see *One run at a time, where the CLI
owns the credential*). It is not meant to be typed, and refuses to run
without what the run hands it.

Held sessions run on Linux and macOS:

| | |
|---|---|
| `rota serve start` | start this store's daemon in the background and say its pid and control socket, and its port and SSH server if it opens them; a daemon already running is named and left alone, and the command exits `0` either way — see *[The daemon](#the-daemon)* |
| `--foreground` | be the daemon in this process instead, as a supervisor runs it: it logs to its file and says nothing on stderr |
| `--ctl-only` | serve the control socket alone: no port, no SSH, whatever `server.toml` says. A daemon started by itself, as `rota run --detach` starts one, is always `--ctl-only`; `serve stop`, then `serve start`, to have the file's port and SSH |
| `--config <path>` | the file to read the rest of this from (default `<store dir>/server.toml`) |
| `rota serve stop` | stop the daemon; every session it holds goes on running, for the next daemon to take up. Refused, with or without `--all`, inside a held session |
| `--all` | end every session as well, after asking `stop the rota daemon and end N sessions? [y/N]`; with no daemon running, end the sessions its holders still hold |
| `--yes` | with `--all`, end them without asking; off a terminal `--all` needs it, and without `--all` it is a usage error |
| `rota serve status` | whether a daemon runs, its pid, version, control socket and port, its SSH server's address and host key when it runs one, how many sessions are running and stopped, and how each event sink is doing; `--json` for the same as a document. Exits `0` when a daemon runs and `3` when none does |
| `rota serve status --test SINK` | send a test event to that sink, or `all`, and say what each did; exits `0` only when every sink delivered it — see *[Events](#events)* |
| `rota serve install` | make the daemon a systemd user unit on Linux or a launchd agent on macOS, which starts it at login and keeps its sessions through a restart, and start it; refused while a daemon started by hand runs and no unit of this store's is installed. Run again, it stops any daemon running, as `serve stop` does, then rewrites the unit and restarts it. Refused inside a held session. A supervisor does not pass `ROTA_TOKEN`, so a daemon's TCP port wants `auth.token_file` or `[[users]]` — see *Under a supervisor* in *[The daemon](#the-daemon)* |
| `rota serve uninstall` | stop the daemon the unit runs and take the unit away; every session goes on running. Refused inside a held session, as `serve stop` and `serve install` are |
| `rota serve hold` | internal: one held session's process, started by the daemon with its request on standard input; refuses a terminal |

The whole `[routes]` and `[terminal]` groups — the terminal page among them —
have no flag at all and are set in the file only.

### The TUI

```
 rota   Accounts  Sessions  Ask  Services                           ○ no daemon
pos account         5h               7d               reset     state
1   work@example.…  ▕█████░│░▏  62%  ▕██░░░░│░▏  21%  1h 3m     ok
2   home@example.…  ▕█░░░░░░░▏  12%  ▕█░░░░░░░▏   7%  4h 10m    ok
3   cdx@example.c…  n/a              n/a                        dead: l signs in
────────────────────────────────────────────────────────────────────────────────
work@example.com  claude  id 1
  5h              ▕██████████░░│░░░▏  62%  1h 3m (21:20)
  7d              ▕███░░░░░░░░░│░░░▏  21%  4d 2h (Sat 22:17)
  status          ok
  threshold       75%
  place           1
  credential      login
  login until     2026-11-30 20:17 (20d left)
  checked         2m ago
  folder          not set
  config          not set
  sessions        shared
  remote control  off
 ⏎ run  ⇧↑/K move up  ⇧↓/J move down  +/= max usage +5  ? help  q quit
```

Bare `rota` on a terminal opens a screen over the accounts: their usage
against each one's own threshold, the queue, every setting `rota set`
changes, signing in, and asking. It opens when its standard input and its
standard output are both a terminal, on Linux or macOS, and `TERM` is not
`dumb`. Anywhere else — a pipe, a script, CI, Windows, a dumb terminal —
and as `rota --json`, bare `rota` prints the short usage and exits 0, as it
always has. There is no `tui` command.

**Its API opens no port.** The TUI is answered by rota's own HTTP API,
served inside the same process to this machine's user as the principal
`local`, with the control role (*[Who is asking, and what they may
do](#who-is-asking-and-what-they-may-do)*), so one table decides what it may
do, here and over SSH. The TUI's own API opens no port and no socket, and
starts no daemon: it reads, changes, signs in and runs accounts in this
process, as `rota list`, `rota set`, `rota login` and `rota run` do. Only
the one-time page (`w`), when asked, listens, on the address the person
picks, until it ends. A daemon, when one runs, is asked which held sessions
it has, for the header and for Sessions, holds the session `⏎` opens, and
is what Services shows; only a new session from Sessions starts one, and
says so, or Services' `s` and `i`, which run `rota serve start` and `rota
serve install`. An Ask the TUI starts here, one kept open included, is cut only
after 24 hours, rather than at the API's ten minutes, or an hour for one
kept open; `rota run <id>`, which `⏎` runs, is never cut.

**The screen.** The header names the tabs, the one shown underlined, and on
the right `● daemon  2 live` while this store's daemon runs, with the
sessions it holds that are running, or `○ no daemon`, asked every five
seconds. The footer is the keys that work where you are, and `?` opens the
help, every key that works there and everywhere, until `esc`; `↑/↓` scrolls
a help taller than the screen. What happens is said in a line over the
footer for four seconds, three at most, and names an account by its id and
label, as Sessions and Ask draw it, *#1 work@example.com*. There are four
tabs: `1` is Accounts, `2` Sessions, `3` Ask and `4` Services, and `1-4`
goes to a tab by its place. `]` and `[` go to the next and the previous.
While a field has focus, the digits, `[`, `]`, `q` and `M` are typed into
it; `esc` leaves the field, and `ctrl+c` works from anywhere.

**Quitting.** `q` asks first, *press q again to quit*, naming what quitting
would end as well, *press q again to quit; the run kept open ends too*, and
a second `q` within two seconds quits; from a field it is `ctrl+c`, twice.
Quitting closes a run kept open and a one-time page, and waits for a refresh
under way to be saved; a wait of more than a second is said, *rota: waiting
for what the TUI started to finish, such as a refresh being saved*. Closing
the window, or SIGTERM, ends the TUI as quitting does, and rota then exits
130, as an interrupted command does. A login begun and not finished
stays parked, and the last line says how to finish it: *The login stays
open for 12m: rota login <login-id> <code>*.

| | |
|---|---|
| `q` | quit, asking first; `ctrl+c` from a field |
| `?` | the help; `esc` closes it |
| `M` | the mouse, on or off |
| `1-4` | go to a tab |
| `]`, `[` | the next tab, the previous one |

#### Accounts

One row per account, in the rotation's order: `pos` its place, `-` out of
the rotation; its id; its name, else its e-mail; its provider; a bar for
each of the `5h` and `7d` windows; when the window that decides it resets;
and its `state`. The columns depend on the width alone, so nothing
reflows when a session starts or a listing changes: a narrower terminal
gives up the id and the provider first, then narrows the bars and drops
the reset's clock, then the `7d` bar, as at 60 columns. Below the table is
the selected account: every window with its bar and its reset, its
status with the reason it is dead, threshold, place, credential (`login`,
`login and long token` or `API key`), when its login and its long token
end, when its usage was `checked`, and its folder, config, sessions and
Remote Control.

A bar is the usage against the account's own threshold, whose tick `│` it
carries, none at 100: `▕██████████░░│░░░▏  62%`. The colour is how close
the usage is to that threshold, not to 100: below 0.8 of it green, from
0.8 yellow, and at it or past it red. The percent is rounded down, as the
rotation judges the reading itself. A window that covers one model is drawn
but not held to the threshold. `api key` is an account on a key, which has
no usage to read; `n/a` a provider rota reads none for; and `?` one not
read yet. The reset is when the window that decides the account resets,
`1h 3m (21:20)`, or `4d 2h (Sat 22:17)` from a day on, in this machine's
time zone, and the countdown alone where the clock does not fit. A reading
older than ten minutes, never taken, or that the provider has asked rota to
wait before taking again, is drawn faint.

The state says why the rotation passes the account by, or what will soon
need doing: `dead: l signs in`, `no credit (59m)`, `limited`,
`over its 75%`, `login ends in 2d`, `login ended`, `out of rotation`, or
`ok`. An account that goes over its threshold between one listing and the
next rings the terminal's bell once, and says *#1 work@example.com
crossed its 75% (5h 76%)*; it rings again only after falling back below.

The listing is read as the TUI opens, after each login and every two
minutes, reading usage that is stale as `rota list` does, and from the
cache every 15 seconds; `r` reads every account now, as `rota list -r`
does, at most once a minute each.

| | |
|---|---|
| `↑/k`, `↓/j` | select the account above, below; a click selects one too, with the mouse on |
| `⏎` | run the account's CLI — see *⏎ on an account* |
| `⇧↑/K`, `⇧↓/J` | move it up, down the queue |
| `u` | use it first |
| `x` | out of rotation or back: take it out, or put it back last |
| `+/=`, `-` | max usage +5, -5: its threshold, from 1 to 100 |
| `%` | max usage, typed: `⏎` applies it and `esc` cancels; *a threshold is a whole percentage from 1 to 100* |
| `n` | add an account — see *Adding an account, and signing one in again* |
| `l` | sign the selected account in again |
| `e` | edit it |
| `d` | remove it |
| `r` | read usage now |

While a change of an account's threshold is on its way, the presses after
it are added up into the one write that follows it, so a key held down does
not send a write for every press. A change the API refuses is said in its
words.

**`e`** is a form of every `rota set` flag, in rows: `order`, `threshold`,
`folder`, `config`, a claude account's `sessions` and `remote control`, an
account with a long-lived token's `forget long token`, and `clear`. `tab`
and `⇧tab` move between the rows, the hint under each saying what it takes;
`space` switches a switch; `⏎` saves what was changed in one write, as
`rota set` does, *saved #1 work@example.com*; and `esc` cancels. On the
`clear` row `⏎` asks first, then sets back what `rota set --clear` does. A
value shaped like a key is never taken as a directory or sent. An account
removed elsewhere while its form is open is said, *#2 work@example.com is
gone (removed elsewhere)*, and `⏎` closes the form.

**`d`** asks *Remove claude account 1 (work@example.com)? Its home and
staged credentials go with it.*, naming the sessions running on it as
they stand. `y` removes it, as `rota remove` does, and `n/esc` keeps it.
The same `y` and `n/esc` answer every question the TUI asks.

A watch principal is offered none of the keys that change or run anything,
and the API refuses them anyway.

#### ⏎ on an account

With no daemon running, `⏎` hands this terminal to `rota run <id>`, as if
it were typed here: rota adds nothing to it. The TUI comes back when the
CLI ends, reads what is stale, and says why a run that failed did, in the
last line it wrote, *rota run 2 exited 1: …*. A dead account is not run,
*#3 cdx@example.com is dead: l signs it in again*.

While this store's daemon runs, `⏎` opens a held session on the account
instead, as `rota run <id> --detach` would, in this folder, with this
environment less its secrets and at the TUI's size, then attaches this
terminal to it, as `rota run --attach` does (*[Attaching from a
terminal](#attaching-from-a-terminal)*): the chord, the card the first time,
and the redial. `Ctrl-\` then `d` leaves the session running and comes back
to the TUI, *left session api; it keeps running*, and a session that ends
says so, *session api ended (exit 0)*. Opening takes a moment, *opening a
session on #2 home@example.com…*, and quitting meanwhile names it, *the
session being opened on #2 home@example.com*, and stops the session as soon
as it is made, so
nobody is left one they never saw. A refusal is the daemon's sentence: one
for an account another session runs names that session. A daemon that has
stopped since the header looked is no daemon, and the CLI runs here. A TUI
run inside a held session never attaches to it: `n` and `p` pass it over.
A second `⏎`, on any account, waits until the first has given the terminal
back, *rota run 2 is starting; ⏎ waits until it is back*.

#### Adding an account, and signing one in again

`n` adds an account in a short flow over the tabs, with no other terminal.
It asks *Which provider?*, then, for claude, *What kind of login?*, each
kind saying what it gives up:

| | |
|---|---|
| short | *A login rota refreshes; usage readings and Remote Control need it.* |
| long | *A year, inference only: no usage readings or Remote Control. Two approvals: the login that makes the account, then the year-long token.* |
| API key | *A Claude Console key, paid per token: no usage readings or Remote Control; it starts out of the rotation.* |

A provider whose login takes a key, and whose own CLI can sign it in, asks
*How does it sign in?*: an API key pasted here, or the CLI signing the
account in itself, in a folder rota gives it.

`l` signs the selected account in again. A claude login offers short,
which only this account's approval finishes; long, whose token goes on
whichever account approves it, and says so when that was another, *the
long token went on #13 b@example.com, which approved it*; and setup token,
a token `claude setup-token` printed, pasted for this account. An account
on a key is asked for its key again. Any other account's login is begun at
once, bound to it, as `rota login <id>` begins one. An account whose CLI
keeps its own credentials gets that CLI: `⏎` hands it the terminal,
`rota login <id>`; over SSH the step says where to run that command, and
`c` copies it.

Once begun, the login's kind picks the step that finishes it. The code step
says *Open this and approve access as a@x, which is claude account 12; no
other account's approval will finish it:*, with the link, and counts down
the login's 15 minutes. Its field starts without focus, so that its keys
work:

| | |
|---|---|
| `o` | open the link in a browser on this machine: `open` on macOS, `xdg-open` on Linux with a display; not offered where there is none, nor over SSH |
| `c` | copy the link to the clipboard of the terminal you are at, through the terminal (OSC 52), which works over SSH; the TUI can say only that it was sent |
| `w` | the one-time page — see below |
| `⏎` | type the code: then `⏎` sends it and `esc` leaves the field |

A paste fills the field, trimmed, and sends it. A value that is no code —
a key or a token pasted by mistake — is drawn as stars and not sent, *that
is not a code: it looks like a key or a token, or holds characters no code
has; nothing was sent*. A code the provider turns down is said under the
field in its words, and the next one is tried on the same login. A key or a
token is pasted into a field that draws only stars, with `tab` to the next
field where a new key takes a label; a device login shows its link and its
code large and waits, *Waiting for the approval (14m left)*, with `o` and
`c` as above.

`esc` puts the flow aside, still waiting, and the footer says so,
`login 29f6f8 · 14m left · n returns`: `n` or `l` brings it back, since
there is one flow at a time. `x` abandons it, *the login 29f6f8 stays parked
until it runs out, in 14m*, and quitting leaves it parked, as said above. A
login that ends in an account selects that account, reads its usage and
says so, *Added #4 new@example.com*. One that cannot end any more ends the
flow in its words, *the login 29f6f8 has expired; n begins another*: `n`
begins another and `esc` closes it.

**`w`, the one-time page.** From a code, key or token step, `w` serves the
page of `rota login --web` for this login (*[A one-time page for the
code](#a-one-time-page-for-the-code)*). It lists this machine's addresses,
`127.0.0.1` selected, each saying who can reach it; `↑/k` and `↓/j` choose,
`⏎` serves the page and shows its link, with the certificate's SHA-256
fingerprint off the loopback, or on it the `ssh -L` that reaches it from
another machine, and `c` copies the link. Five wrong tries, ten minutes
or the login's own end take the TUI back to the field, saying which, and
`esc` closes the page and goes back. A value the page took finishes the
login there, and one the provider can no longer take, or a store whose
`pending-for.json` cannot be read, ends the flow with why. While
it is up, quitting names it, and
a paste into the TUI is not taken, *the page takes it: paste it there, or
esc closes the page and goes back*. Over SSH the page is served on the
daemon's machine.

#### Sessions

```
Live · 2 · 1 need you                         refactor
>  refactor   needs you   #12 work@example.…  needs you: waiting for permission
   audit      running     #3 cdx@example.com  Refactoring the parser
Stopped · 2                                   #12 work@example.com · claude
   fix-tests  interrupted #12 work@example.…  folder /home/me/api
   old        ended 0     #3 cdx@example.com  worktree /home/me/api/.claude/worktrees/refactor · c copies it
Conversations · 2                             conversation c0ffee11
   docs pass  claude      #13 home@example.…  started 19:14 (1h 3m)
   notes      claude      shared              keyboard local · 1 watching
                                              size 120×40
```

Sessions lists every held session this store's daemon holds, running and
stopped, and the conversations that could be resumed, in an order a status
change never moves: the live ones first, the newest started first; then the
stopped ones, the newest stopped first; then the conversations, the newest
written first, each account's ten most recent, as `rota list --sessions`
reads them, less any a listed session is on. Each group has a line, `Live ·
2 · 1 need you`, `Stopped · 2` and `Conversations · 2`, counting what needs
you. A session that needs you or goes quiet keeps its row; one that ends
goes to Stopped, and the selection follows the session, not the place. A row
is the session's name — its name, else its label, else its folder's, else
the start of its id — its state, the account it runs on, `#12 work@…`, or
`shared` for a conversation in the shared home, and how long ago it started,
stopped or was written. The state is `running`, `needs you`, `quiet`, `not
answering`, `made by` and the rota that made a holder this one cannot attach
to, `ended` with its exit, `interrupted`, `broken` or `resuming`, and for a
conversation its CLI. An account at or over its threshold is marked `over`
beside it.

From 100 columns the list is 44 wide, and from 80, 38, with the selected
row's details beside it and its preview under them; below 80 the details go
under the list, and there is no preview. The details are the session's
state, saying *waiting for permission* or *waiting for an answer* while the
CLI waits, the title its CLI set, its account with its provider and the
credential it runs on, `#12 work@example.com · claude · login` (`login`,
`long token` or `API key`), its folder, its worktree when its conversation
is in another folder, `worktree /home/me/api/.claude/worktrees/refactor · c
copies it`, the start of its conversation's id, when it started or how long
ago it stopped, who holds its keyboard and how many watch, `keyboard local
· 1 watching`, and its size. A stopped one says how it stopped, and
`r resumes it`, or why it cannot be resumed: *a shell has no conversation
to resume*, *its conversation is not known*, *its record cannot be read*,
for another CLI *codex resumes with its own CLI's arguments: rota run 3 --
resume <id>*, and otherwise *its conversation runs or lives elsewhere*. A
live claude session whose conversation is not known yet says *m cannot move
it: its conversation is not known*. A conversation says where it was
written, and `r resumes it, m moves it to another account`.

The sessions are read every two seconds while Sessions is shown, every five
while Services is, whose viewers come from the same reading, and every
fifteen otherwise; the conversations as Sessions is first shown, every
minute while it is, and after each start, resume, move, stop and forget.
With no daemon running Sessions says *No rota daemon is running for this
store. n starts a session, and the daemon with it.*, and still lists the
conversations, which are the accounts'. A reading that fails is said once,
until one succeeds.

| | |
|---|---|
| `↑/k`, `↓/j` | select the row above, below; a click selects one too, and the wheel moves, with the mouse on |
| `⏎` | attach to a live session, or watch it as a watch principal; resume an interrupted one that can be resumed, or a claude conversation. On an ended session that can be resumed it says *r resumes api*, and on any other stopped one why it cannot be resumed. The footer names what it does on the row: `attach`, `watch`, `resume`, `r resumes` or `why not` |
| `w` | watch a live session: attached, and typing nothing |
| `n` | a new session — see *n* below |
| `r` | resume a stopped session that can be resumed, or a claude conversation |
| `m` | move its chat to another account — see *m* below |
| `s` | stop a live session, asking first |
| `x` | forget a stopped session, asking first |
| `c` | copy the folder its conversation is in: its worktree's, else its own |
| `/` | filter by name, label, account, folder or conversation, in any case; `esc` clears the filter and leaves it, `⏎` keeps it and leaves it |

**Attaching** is the attach of *⏎ on an account*, `rota run --attach`'s:
`Ctrl-\` then `d` leaves the session running and comes back to the list,
and the line the attach ended with is said, *left session api; it keeps
running*. The TUI never attaches to the session it runs in, *you are inside
api; attaching to it would feed it its own output*.

**`r`** resumes a stopped session under its own id, on its conversation, at
this terminal's size, *resuming api…*, then attaches to it, *resumed api*
(*[Resuming, moving and forgetting](#resuming-moving-and-forgetting)*).
Meanwhile its row reads `resuming` and offers nothing. A conversation is
resumed as a new session on the account whose home holds it; one in the
shared home on the first claude account, in the rotation's order, that
keeps its conversations there. An account that cannot take it now is not
passed over for another: *#12 work@example.com cannot take it now (over its
75%); m moves it to another account*. A refusal is said in the daemon's
words, *api was not resumed: …*, and a session that ends within ten
seconds of starting is said, *api ended right after it started (exit 1);
its conversation may not be in this account's home*.

**`s`** asks *Stop api? Its CLI is sent a hangup. A worktree it used is left
as it is.*, and **`x`** asks *Forget fix-tests? Its record goes; the
conversation stays in the account's home, and rota run 12 --resume <id>
still resumes it.* Neither touches a worktree, or anything but the CLI and
the session's record. A session being resumed is not forgotten: *api is
being resumed; it was not forgotten*. **`c`** copies the folder through the
terminal, as the login's `c` does, *copied
/home/me/api/.claude/worktrees/refactor*, and copies no path holding a
control character or a bidirectional control, which a shell it is pasted
into would act on: *the folder's path holds characters a terminal acts on;
it was not copied*.

**Starting a daemon.** Nothing in Sessions starts a daemon but a new session:
`n`, and `r` or `m` on a conversation; in Services, `s` and `i` run `rota
serve start` and `rota serve install`. With none running, one is started on
its control socket alone, as `rota run --detach` starts one, and said, *started
the rota daemon for /home/me/.rota (control socket only; rota serve stop
ends it)*; it runs on after the TUI, a session that then failed to start
included.

**The preview.** The selected live session is drawn under its details as it
is now, at its own size, its bottom rows, or as far up as keeps the cursor
in view, cut to the pane; the preview never resizes it and never types. It
opens once the selection has rested for a quarter of a second, only while
Sessions is shown, one session at a time, and closes when the selection
moves, the tab changes or this TUI attaches to the session, opening again
on the way back. It is a watch attach, so the session counts it as a
watching viewer, and the page reads `1 watching` while a TUI previews it.
Over SSH it opens after a second's rest, and since the person on SSH is
named, a sink with `viewer.*` hears `viewer.joined` as a preview opens and
`viewer.left` ten seconds after it moves on; locally this machine's own
user is never said. A preview whose link goes says *the preview lost its
link; it tries again*, and does so two seconds later; one the daemon
refuses says *the preview:* and why; one whose session ends says *api
ended, exit 0* until the next reading lists it stopped. A session larger
than a screen rota keeps says *too large to preview: 1000×1000; ⏎
attaches*, and one whose screen could not be kept *the preview cannot draw
this session; ⏎ attaches*. Only colours pass through: a row holding
anything else is drawn as plain text, and under `NO_COLOR` every row is.

**`n`** is a short form, *New session*, for a held session as `rota run
--detach` starts one, attached to as soon as it starts, at this terminal's
size:

| | |
|---|---|
| account | `auto (now #12 work@example.com)`, the rotation's choice, or an account; `←/→` chooses. A dead account is greyed with why, `dead: …`, and a codex, grok or kimi account a live held session runs on with `busy: held by session audit`; neither can be chosen |
| folder | the chosen account's folder, or for `auto` the folder of the account the rotation would spend next, else the folder `rota` was started in; it follows the account until something is typed over it, and empty it is the daemon's own. Under it, *It starts with this terminal's environment.*, less its secrets, as `rota run --detach` passes it |
| name | the session's label, none by default |
| worktree | for a claude account chosen by its id, a git worktree of Claude Code's (`--worktree`): *Claude Code makes a git worktree for the session; files git ignores, such as .env, are not in it.* Otherwise *a worktree is Claude Code's: choose a claude account* |
| remote control | for `auto` or a claude account, this machine only: Claude Code's Remote Control, which turns that account's remote control setting on first, as `rota run --remote-control` does (*[Remote Control](#remote-control)*) |

`tab` and `⇧tab` move between the fields and `⏎` goes to the next, `space`
switches a switch, `⏎` on `start` starts it, *starting…*, and `esc` cancels.
A refusal is said beside `start` in the daemon's words, with every field
kept, and so is an account removed meanwhile, *#12 work@example.com is gone
(removed elsewhere)*, or one that cannot be chosen any more; a start cut by
its minute says *it may have started, and the list shows it if it did*.
There is no arguments field: `rota run --detach` takes those.

**`m`** moves a claude chat to another claude account, in a picker, *Move
api to another account*: every account of its provider but its own, with
its `5h` and `7d` bars and its state, one that needs a login greyed, `needs
a login`, and not to be chosen. `↑/k` and `↓/j` choose, `⏎` moves it there
(`move here`), and `esc` cancels; while the move is out the picker says
*moving api to #13 home@example.com…*, and `esc` closes it, *close; the move
goes on*. A session is moved by the daemon, which asks first when the move
costs something (*[Moving a chat](#moving-a-chat)*): the picker then asks in
the daemon's own words, *Move api?* and the sentence, and `y` moves it. A
conversation is moved by resuming it as a new session on the account chosen,
attached to at once, unless `esc` closed the picker while it was moving:
then the session runs on unattached, selected, and the move ends *moved api
to #13 home@example.com; it runs there, and ⏎ in Sessions attaches to it*;
since the TUI cannot tell two accounts' organizations apart, it says the
cost itself, above the list, *rota cannot tell whether
#13 is in the same organization: Claude Code keeps Claude's earlier thinking
to the organization it was written in with Sonnet 5.5, Haiku 5.5 and Fable
5.2, not with Opus 5.5, so with those models that thinking is not used
there, and Claude Code says the next responses may be slower and use more
tokens.*, and `⏎` moves it only once that is drawn whole. A move ends *moved
api to #13 home@example.com*, or *api was not moved: …* in the daemon's
words; one the TUI stopped waiting for, after 100 seconds, or a minute for
a conversation, *the move of api is still running on the server; it shows
in the list when done*. A session that goes while the picker is open is
said, *session api is gone (forgotten, or moved elsewhere)*, and `⏎` closes
it; one that changes under a confirm closes it, *api changed; m asks
again*. Only a claude session or conversation moves, *only Claude Code
sessions move in this version*.

**An account over its limit.** When an account that a live session `m` can
move runs on goes from under its threshold to at or over it between two
listings, Sessions offers the move once, *#12 work@example.com is over its
75%: m moves api to another account*, naming every such session, and again
each time it crosses back over. The account is marked `over` in the rows
from the first listing on, whatever runs on it.

A watch principal is offered none of `n`, `r`, `m`, `s` and `x`, and `⏎` and
`w` only watch. With no daemon to be reached, as in a TUI that has none to
ask, the tab says *no rota daemon can be reached from here*, and on Windows
*held sessions and the rota daemon run on linux and macOS*.

#### Ask

Ask sends one request, to the account the rotation picks or to one you
choose, and streams the answer above the prompt. `enter` puts you in the
prompt and asks what is written there; `alt+enter`, or `shift+enter` where
the terminal tells it apart, starts a new line; and `esc` leaves the
prompt, or stops an answer still coming. `tab` and `shift+tab` move between
the prompt, the account and the readings, where `←` and `→` choose. The
account is `auto (now #1 work@example.com)` until another is chosen; the
readings are those of `--with`, `space` asking for one, and come as JSON
under the answer. Each answer ends with a line,
`#1 · 4.2s · $0.0371 · exit 0`: the account, how long it took, what it
cost and how it ended. `pgup` and `pgdown` page through it, as the wheel
does with the mouse on.

`ctrl+s` keeps the run open, as `--input` does: the answer comes, the run
waits, `enter` sends the next message into it, and `ctrl+x` closes it.
Nothing stays open unasked, and quitting closes it, saying *the run kept
open ends too*. A run starts in the account's folder when it has one, else
where `rota` was started; over SSH, in the home of the daemon's user, or
its first root when `[runs] roots` confines its runs. An Ask goes through
the server the TUI runs in, the local one included, so on a claude account
whose Remote Control is off it carries the guard, `--settings` and all, as
a server's runs do (*[Remote Control](#remote-control)*); a foreground
`rota run` does not. A watch principal is told *asking runs an account,
which the watch role may not do*.

#### Services

```
Daemon
  ● running · pid 4123 · rota 1.4.0-beta.11 · since 18:14 (2h 3m)
  store           /home/me/.rota
  control socket  /home/me/.rota/terminals/ctl.sock
  log             /home/me/.rota/daemon.log
  config          /home/me/.rota/server.toml
  unit            /home/me/.config/systemd/user/rota.service (installed)
  sessions        2 running, 1 stopped
Addresses
  web             http://box:8787
  ssh             box:2222 · SHA256:Xq3o0Yd1Jz8PcVwL2mN5bR7tK9sF4hG6aE1uI0yT3wQ
Viewers
  refactor: local (control), has the keyboard
  refactor: w (watch)
Sinks
  telegram  telegram  ok       sent 12 · last 20:01
  webhook   webhook   failing  sent 3 · last 19:17
            last error the hook answered 502 Bad Gateway (20:05)
Audit
  19:37 terminal started id=7f3a9c21 name=refactor by=local
  19:57 keyboard taken id=7f3a9c21 by=ana
  20:12 invite made by=local ttl=10m
```

Services is this store's daemon in one place, read from the store's own
files — `daemon.pid`, the sessions' records, `sinks.json` and the unit file —
every five seconds while it is shown and every thirty otherwise, so it
needs no route of its own. **Daemon** says whether it runs, `● running`
with its pid, its version and since when, or `○ not running · s starts
it`; where its store, control socket, log and `server.toml` are; its unit,
`(installed)`, `not installed · i installs it` or `none on this system`;
and how many sessions run and how many are stopped. **Addresses** are its
web page, or *none ([server] listen in server.toml opens a port)*, and its
SSH server with the host key's fingerprint, or *off ([ssh] enabled in
server.toml turns it on)*. **Viewers** is who is attached to each live
session, by name and role, and who has the keyboard, from Sessions'
reading, or *nobody is attached*. **Sinks** is each event sink with its
type, its state, how many it has sent and when it last did, and its last
error with when, or *none: [[events.sink]] in server.toml adds one*.
**Audit** is the daemon's audit tail: the 20 newest lines of the last 64
KiB of its log whose message starts with `terminal `, `keyboard `,
`invite `, `signed ` or `remote control`, each as `HH:MM message
key=value…`, cleaned, with anything shaped like an Anthropic, OpenAI or xAI
key taken out; the older ones are not shown. On a short terminal the
files go first, then the viewers become a count, then the lines that
wrap.

| | |
|---|---|
| `↑/k`, `↓/j` | the previous sink, the next; a click selects one too, and the wheel moves, with the mouse on |
| `s` | start the daemon, or stop it, asking first: *Stop the rota daemon? Its sessions go on running; the next start takes them up.* |
| `i` | install the service unit, or uninstall it, asking first: *Remove the rota service unit? The daemon stops; its sessions go on.* |
| `e` | edit `server.toml` |
| `v` | an invite — see below |
| `t` | send the selected sink a test event |

**`s` and `i`** run `rota serve start`, `stop`, `install` or `uninstall`,
as they are, as a child of the TUI with no standard input, and say the last
line it printed, else *rota serve stop is done*, or *rota serve stop
failed: …*; `stop --all` is never offered. Quitting while one runs names it,
*rota serve stop is running*. **`e`** hands the terminal to `$VISUAL`, else
`$EDITOR`, else `vi`, split on spaces, with the store's `server.toml` as one
more argument, and afterwards says *server.toml is read when the daemon
starts: s stops it, and s again starts it*; rota never writes the file
itself. A daemon started with `--config` elsewhere reads another file.
**`t`** waits up to 15 seconds for the sink's answer in `sinks.json`, as
`rota serve status --test` does, and says how it went: *telegram: the test
was delivered*, *webhook: the test failed: …*, or *webhook: no answer within
15s*. Leaving the tab, or the TUI, ends that wait, and nothing is said of
the test then, though the daemon may still send it.

**`v`, an invite.** `v` asks the daemon for an invite link lasting ten
minutes, and shows it, *An invite to this rota*, with how long it has left,
*expires in 9m · c copies it*; `c` copies the link through the terminal,
*the invite link was sent to your terminal's clipboard*, and `esc` closes
it. Only the code comes from the daemon's answer, since the API builds its
own link from the request's `Host`, which on a socket is made up. The link
starts with `[events] link` when it is set; otherwise it is the daemon's web
address, with this machine's name in place of an address on every interface,
and `https` when `[tls]` is set. Behind a proxy, set `[events] link`. `v` is
not offered while the daemon serves no web page, *the rota daemon serves no
web page; [server] listen in server.toml gives it one*. Beside the link, or
under it where it does not fit beside, is the link as a QR code for a phone:
white on black from 16 colours, so a light terminal reads it too, and plain
below that; at a smaller error-correction level when the usual one fits
nowhere; and on a terminal too small for either, *a larger terminal shows a
QR code*. A terminal that draws block characters wide,
`RUNEWIDTH_EASTASIAN=1`, gets the link alone: *this terminal draws block
characters wide, so no QR code*. Once it has expired the code goes, and the
link reads *expired; v asks for a new one*. The link is a secret, so it is
shown only there, never in the tab.

A watch principal is offered none of `s`, `i`, `e`, `v` and `t`.

#### The mouse, colour and size

The mouse is off, so that the terminal selects text: the login's link, say.
`M` turns it on, *mouse on; M turns it off to select text*: a click selects
an account, and the wheel scrolls. The choice is not kept.

The colours come from one theme, for a light or a dark background, in 24
bits, 256 colours or the terminal's own 16. `NO_COLOR`, set and not empty,
draws none at all, and then nothing is told by colour alone: the selected
row is reversed, the tab shown underlined, a stale reading faint, and an
account over its threshold says so in its state. The bars are drawn with
block characters, which need a UTF-8 terminal; one that draws ambiguous
characters wide, `RUNEWIDTH_EASTASIAN=1`, gets `[######--|---]`, so the
table keeps its width.

The screen needs 60 columns and 14 rows. A smaller one says *rota needs a
terminal of at least 60×14; this one is 50×12*, and the toasts, and forgets
nothing: grown back, the flow, what was typed in it and its countdown are
there.

#### The TUI over SSH

A bare `ssh` to the daemon's SSH server, on a terminal, opens the same TUI
(*[Over SSH](#over-ssh)*), answered by the API inside the daemon as the
person the key signs in, so it may do what that person's role allows and no
more. The header names them, `me · control`. A terminal whose `TERM` is
`dumb` cannot draw it, and gets what no terminal gets, the list and the
commands. A watch key is offered nothing that changes or runs anything,
Accounts' `⏎` among them, and nothing it types reaches a session. `⏎` opens
a held session for the person, as `ssh host new` does, and attaches it on
the channel with the SSH server's chord, the way back saying `attach
<session>`. The Remote Control row of `e` is read-only there by choice,
saying the `rota set <id> --remote-control` to run on the machine itself,
and `clear` leaves Remote Control as it is. There is no `o`, since no
browser of yours is on that machine; `c` copies to your own terminal. The
colours come from `TERM`, the one variable the server takes, so `NO_COLOR`
counts only on your own machine, and an Ask runs under the daemon's own
limits. A login begun and not finished ends with where to finish it, *The
login stays open for 12m: rota login <login-id> <code>; run it on desk*.

Over SSH, Sessions starts a session with the daemon's environment, in the
home of the daemon's user, or where the server picks when `[runs] roots`
confines its runs, and offers no Remote Control; its form says so, *It
starts with the environment of the rota daemon on box, not your shell's.*
Its attach takes one of the SSH server's places, as `attach` does, and its
preview waits a second. Services shows the daemon, its addresses, its
viewers and its sinks, and in place of `s`, `i`, `e` and the audit tail
says where they are to be run, *on box: rota serve
start|stop|install|uninstall; $EDITOR /home/me/.rota/server.toml* and *the
audit log is on box at /home/me/.rota/daemon.log*: stopping the daemon from
inside it would cut the connection asking. `v` and `t` go by the person's
role.

### The rotation

Every account holds a place in a queue and a threshold. A request that names
no account takes the first account in the queue that is neither spent nor
dead; when it passes its threshold the next one takes over.

```sh
rota set 3 --order 1              # account 3 goes first
rota set 2 --order 2              # then account 2
rota set 5 --order 0              # account 5 sits it out — still runnable by id
rota set 3 --threshold 80         # stop spending 3 at 80% and move to 2
rota set 3 --order 1 --threshold 80   # or both, in one write
```

The order is a plain number starting at 1, so inserting an account between
two others is one command rather than a re-shuffle. **0 is not a position**:
it keeps an account out of the queue entirely, which is how a spare, a
personal account or a broken one stays registered without ever being picked.
The default threshold is 100 — spend an account fully before moving on —
which is deliberate: spreading work evenly across accounts arrives at all of
them being half-spent at once, and the reason to hold several is to have one
that is still whole.

Usage is read from the cached quota, refreshed if older than five minutes
or once a window it reported has reset, unless the provider has asked rota
to wait (see *Quota*), and only for the accounts the queue actually looks
at: an account spent until five is picked again at five, not when the cache
runs out. A provider that publishes no usage endpoint reports nothing, so it
is treated as unspent rather than dropped — otherwise an unmetered account
could never be picked.
`rota list` marks the account a bare `rota run` would use.

A request that names its model — `rota run --model fable "..."`, or
`"model"` in `POST /v1/run` or in the first frame of `/v1/session` — is
judged by that model's own window too, when the account has one: the
per-model weekly limit that is the only weekly one a Team seat has, say, or
any limit of one model the usage endpoint reports as a per-model row. An
account that has used that window up to its threshold is passed by for that
request, and for no other; the first word of the window's name, the
provider's label for it, a leading "Claude" set aside, must be a word of the
model asked for, in any case, so `fable` and `claude-fable-5` both count
Fable's. A request that names no model, an interactive session and a
terminal are chosen for as before, since nobody knows which model they will
use, and an account with no such window is chosen for as before whatever the
request names. When those windows leave nothing, the refusal names the
window: `… or has used its Fable window up to its threshold; ask for another
model, …`.

Such a request also passes by an account whose own list of models — the one
its run is checked against, for codex the plan's own — does not list it, as
an id or an alias, while another account in the queue lists it: a codex
account, for `--model fable`. A CLI that takes ids beyond its list, as grok
does, lists only its list. When no account lists the model, the account is
chosen as before, and its run says whether it takes the model.

Accounts added before rotation existed are numbered by id the first time they
are loaded, once; after that, an account left at 0 is a decision and nothing
renumbers it.

The verb is optional for the one thing you do most: `rota "..."` is
`rota run "..."`, and `rota 2 "..."` names the account. Only an argument that
could not be a command is read that way — one with a space in it, or one after
`-p` — so a mistyped `rota lst` stays an error rather than becoming a question
you are charged for.

**`rota run [id] "<prompt>"`** asks one account and prints the answer. rota
speaks its own vocabulary — `--model`, `--effort`, `--stream`, `--resume` —
and builds the right headless command for whichever CLI the account belongs
to, because knowing that Claude Code wants `-p`, Codex wants its `exec`
subcommand and Grok Build wants a prompt file is rota's job, not yours. It is
never interactive: a CLI that would otherwise stop to ask about the directory
or a permission is given the flags that make it answer instead.

In text mode the answer is the only thing printed — nothing to filter out of
a pipe. `-v` adds which account ran and how to resume, on stderr; `--json`
replaces the output with the full result: cost, usage, session id and exit
status.

```sh
rota run "what does this package do?"    # the rotation chooses
rota run 1 "and the tests?" --resume 30040947-e103-4d58-8b0d-46417297cb1b
rota run 1 "..." -v                      # which account, and how to resume
rota --json run 1 "..." | jq -r .cost_usd
```

The prompt is positional, so nothing needs a flag. A leading bare number is
read as the account id, which is the one ambiguity: to ask a question that is
nothing but digits, write it as `rota run -p 42`.

Conversations carry on: every answer has a session id, `--resume` continues
from it, `--continue` picks up the most recent one in this directory, and
`--fork` branches off instead of adding to it. The two CLIs spell forking
differently; rota does not make you care.

Two escape hatches remain for when rota's vocabulary is not what you want:

```sh
rota run 1                        # no prompt: open the CLI itself, as it comes
rota run 1 -i                     # the same, said explicitly
rota run 1 -- --any --vendor-flag # hand it these arguments, untouched
rota run 1 --share                # the same, and watchable from this machine's page
```

The id is a number rather than a name so that it can never be mistaken for
one of a CLI's own flags, which is not true of any short alias.

`--share` is the same handover with rota left standing above it, so that the
terminal can also be watched from a rota server on this machine — see
*Sharing the terminal you are sitting at*.

`run` never calls a usage endpoint — it only refreshes the token when one is
about to expire — so a scripted run stays fast and cannot exhaust the
per-account quota budget. The answer goes to stdout and nothing else does;
with `-i` or `--`, stdout belongs to the CLI. Either way the CLI's exit
status becomes rota's.

Login is one command and never opens a browser. `rota login` prints a URL and
a short id; open the URL yourself and approve. When its input, the output the
URL goes to and the error output its prompt goes to are all a terminal, on
Linux and macOS, the same command then waits for the code from the page, read
as it is typed, since it is good once and for nothing without what stays on
this machine. (A provider whose login is a pasted key would have it read with
the echo off, and one whose login is a device approval would be asked by
itself until it is approved or refused; no provider rota ships logs in either
way.) The prompt says how much of its 15 minutes the login has left. A code
that is not accepted, and an approval by the wrong account, are said and asked
for again on the same login; where approving again cannot help, because the
account was removed meanwhile or its e-mail approved under another of the
provider's ids, the wait stops with that error. An empty line asks again. `^D`
ends the wait and not the login, exiting 1, and `^C` does the same with 130:
the login stays open, and the line that finishes it later is printed. A login
another rota finishes meanwhile, following that line in a second shell, ends
the wait as a success and says so; one that is gone with no account signed in
by it, its file damaged or the store removed, says that and exits 1; one that
runs out says so and exits 1. A delegated login is still the vendor CLI's to
finish, and grok's, which can also be finished without a key, is not waited
for either. In a pipe, a script or CI, with the output in a file, and always
with `--json`, a login is two steps: pass the code back with
`rota login <login-id> <code>`.

One command, because the difference between the two it used to be — whether
rota holds the credential or the vendor CLI keeps its own — is rota's business
rather than yours. rota knows which an account needs, so the argument decides:
a provider name starts a new account, a login id finishes one, and an account
id signs that account in again, by a login only it can approve or, when its CLI
keeps its own credentials, by that CLI's login. Opening the URL yourself is also
what makes a *second* account possible: a
normal browser window reuses the session already signed in, so use a private
window for the next one, and for `rota login <account-id>` a window signed in as
the account it names. Several logins can be open at once, across providers
as well as within one; a rejected code costs one retry, not a whole login, and
so does approving as the wrong account.

#### A one-time page for the code

`rota login --web [addr]` takes what finishes a login from a page instead of
the terminal: the code, an API key with `--key`, or a `claude setup-token`
token with `<account-id> --token`, pasted on a phone or another computer, or in
a browser where a paste is easier than at a prompt. It works with every login
that takes a code or a key: a new one, one on a provider, `--long` and
`<account-id>`, and `rota login <login-id> --web` serves a page for one already
parked. Where the page listens is settled first, as below, and the login is
then begun and printed as always, followed by the page's link:

```
Open the one-time page: http://127.0.0.1:8788/<secret>
It ends after one login, five wrong tries, 10 minutes or ^C.
From another machine: ssh -L 8788:127.0.0.1:8788 you@host, then open the link there.
```

The link's path holds 256 random bits, and every other path answers 404. The
page shows the sign-in link and a field for the code, or a password field for a
key or a token. What is pasted travels only in the form's body; it is never
printed, logged or echoed, and the page sets no cache. A refusal is shown on the
page with the value taken out, and the next value is tried on the same login;
one that approving again cannot put right ends the page with it, as the terminal
wait ends. A value already being checked is given its answer, for up to 60
seconds, whatever else ends the page meanwhile: a code the provider has taken
finishes the login, and a key the API refuses is never stored.
The page closes, and its port with it, after the login it finishes,
after five rejected values, at the earlier of 10 minutes and the login's own
end, or on `^C`. A login another rota finishes meanwhile ends it as it ends the
terminal wait.

`addr` is `host:port`, `host` or `:port`, where the host is an IP address or
`localhost`, never a name. With no port the page takes 8788, so that an
`ssh -L` can be set up first, or the kernel's port when 8788 is busy. The word
after `--web` is the address only when it reads as one: it holds a colon,
parses as an IP address, or is `localhost`. So `rota login --web 12` is account
12, a port alone is written `--web :8788`, and `--web=ADDR` always names one.
With no address, at a terminal rota lists this machine's addresses, `127.0.0.1`
first and `0.0.0.0` last, each saying who can reach it, with any reachable
beyond this machine's own networks marked `— warning`, and asks; Enter takes the
first. Over a sealed keychain item (*Sealed*), `rota login <id> --web` asks its
`[y/N]` before the menu, so a no asks nothing more, and each question takes
its own line, typed as asked or ahead. Off a terminal it takes `127.0.0.1` and
says so. The address is listened on once before anything begins, so one that is
not this machine's, or a port that is busy, ends the command with no login
begun. Off loopback the page is HTTPS only, with a certificate made for this
run, and rota prints its SHA-256 fingerprint to compare with what the browser
shows; plain HTTP is never served there.

The command ends with the page. A value that finishes the login prints what a
login prints and exits 0. Five wrong tries, or the page's 10 minutes, exit 1
with the line that finishes the login later, since it stays parked; a key or a
token says nothing was stored. A store whose `pending-for.json` cannot be read
is no wrong try: the first value ends the page, exit 1, saying what to remove.
A login that runs out says it expired, and `^C` exits 130 with the login left
open. `--web` takes no `--json` and no code after
a login id: both are a usage error. An account whose CLI keeps its own
credentials has no page, and neither has a login that takes nothing pasted.
What no paste could satisfy is refused before a page is served, in the words a
paste would get: `--key` on a provider that takes no key or with a `--label`
longer than 64 characters or more than one line, and `--token` on an account on
an API key or a provider that takes no setup token.

## The HTTP API

```sh
rota serve --token=$(openssl rand -hex 32)      # 127.0.0.1:8787
rota serve 8787 --token=T --root /srv/work      # a bare port means 0.0.0.0
ROTA_TOKEN=T rota serve                          # keeps it out of the process table
rota serve --config /etc/rota/server.toml        # or write it all down once
```

The token is mandatory and is checked in constant time. Ten bad tokens from
one address within an hour block that address for an hour. It is one
principal among several — see *[Who is asking, and what they may
do](#who-is-asking-and-what-they-may-do)* for the people and the other
tokens a file may name, each with a role. Prefer `ROTA_TOKEN` to
`--token`: a command line is in the process table, where
every process on the machine can read it — including the agents this server
starts, which have a shell. The server warns once at startup when it sees
the flag.

A running server keeps itself current: every two minutes it rotates any
access token close to expiring and re-reads the usage whose cached value has
aged past five minutes, and a few seconds after a usage window resets it
reads that account again rather than waiting for the next sweep. While the
provider has asked rota to wait, neither reads before the wait is over, and
a window that reset during it is read the moment it is. A request should
never be the thing that discovers its credential expired, and the rotation
decides from stored numbers — a stale one sends work to an account that is
already spent. Nothing there is fatal: a provider that cannot be reached
leaves its account exactly as it was, and the next sweep tries again.
`--refresh-every 0` turns it off, and the command line still refreshes what
it is about to use. Once a server begins to stop, its sweeps start nothing
more, while it waits for the runs in flight. Before it exits it waits, up to 45
seconds, for every refresh still under way to be answered, saved and written
into its home — its sweep's, and those requests started, WebSocket ones
included — and its log says so while it waits.

### One file for the server

Everything above can be written down once instead of typed every time.
`rota serve` reads `server.toml` from the store directory — `$ROTA_HOME/
server.toml`, or `~/.rota/server.toml` — and `--config PATH` reads another.
The default file is allowed not to exist, and then nothing has changed; a
file somebody names has to be there, because naming one that is not is a
typo nobody would otherwise be told about.

The file may hold the bearer token, so on unix rota refuses to start if
group or others can read or write it, and says the command that fixes it.
Windows has neither those bits nor that convention, so there is no such
check there:

```
/home/me/.rota/server.toml is readable or writable by other users (mode
0644); it is its owner's alone, so fix it with: chmod 600
/home/me/.rota/server.toml
```

`auth.token_file` is held to the same rule. Both, and the certificate pair
`tls.cert` and `tls.key`, are read once as the server or the daemon starts,
before it says it is serving, and each must be a plain file; a link to one
is followed. A FIFO or a device at the path is refused at once rather than
waited on, *auth.token_file: /home/me/.rota/token is not a plain file* or
*tls: /etc/rota/cert.pem is not a plain file*, and so is a file larger than
it has any reason to be: 4 MiB for `server.toml`, 64 KiB for the token
file and 1 MiB for each half of the pair, *auth.token_file:
/home/me/.rota/token holds more than 65536 bytes*. A token file holds the
token alone; space around it is trimmed.

**A flag beats the environment, the environment beats the file, and the file
beats the default.** A flag counts only when it was actually typed: its own
default is just another way of spelling the default. `ROTA_TOKEN` beats a
token written in the file.

`docs/server.toml` in this repository is the whole schema with every key at
its default and a line of comment each; a test loads it and insists it comes
out equal to the defaults, so it cannot drift. In short:

```toml
[server]
listen   = "127.0.0.1:8787" # host:port, or a bare port for every interface
quiet    = false            # log warnings and errors only
log_file = ""               # an absolute path to log to instead of stderr

[tls]
cert = ""                   # cert and key go together or not at all
key  = ""

[auth]
token       = ""            # the bearer token, if you keep it here
token_file  = ""            # or a file holding it, same permission rule
token_env   = "ROTA_TOKEN"  # or the name of the variable that holds it
session_ttl = "12h"         # how long a sign-in on the page lasts
local_user  = ""            # the [[users]] entry this machine's own terminal types as

[routes]
api        = true           # everything under /v1 except the sockets and health
playground = true           # GET / and GET /playground
websocket  = true           # the /ws routes
health     = true           # GET /v1/health, open and depending on nothing
terminal   = false          # /v1/terminals, GET /terminal; off until asked for

[terminal]                  # nothing here means anything unless routes.terminal
shell            = false    # also allow a plain login shell, not only CLIs
remote_control   = false    # take a new terminal's remote_control from the port
max_sessions     = 8
scrollback_bytes = 2097152  # output kept per terminal, for whoever attaches
idle_timeout     = "12h"    # a terminal nobody is attached to ends after this
keep_stopped     = "168h"   # how long a stopped held session stays listed
record           = false    # keep each terminal's output under <store>/terminals/
record_max_bytes = 52428800 # how much of one terminal is kept; input never is
share            = true     # take terminals offered by `rota run --share` here

[ssh]                       # the SSH server; see Over SSH
enabled  = false            # nothing listens unless this is true
listen   = "127.0.0.1:2222" # host:port, or a bare port for every interface
host_key = ""               # empty is <store>/ssh_host_ed25519_key, made 0600

[runs]
timeout         = "10m"     # hard cap on one run
max_concurrent  = 8         # how many CLIs may run at once
input_timeout   = "1h"      # hard cap on a run that stays open
input_grace     = "1m"      # how long an open run survives unread
replay          = 1000      # events kept for a reader that reattaches
refresh_every   = "2m"      # "0s" turns the background sweep off
roots           = []        # confine cwd, uploads and extra directories here
allow_dangerous = false
allow_raw_flags = false

[store]
dir = ""                    # empty is $ROTA_HOME or ~/.rota

[events]                    # and a [[events.sink]] for each place the daemon sends them
link = ""                   # the address a phone opens this server at, for a message's link

# and any number of people and tokens; see The principals
[[users]]
name     = "alice"
role     = "control"
password = "pbkdf2-sha256$600000$<salt>$<hash>"
ssh_keys = ["ssh-ed25519 AAAA... alice@laptop"]  # to sign in over SSH as well
```

Much of that has no flag at all and never will: the whole of `[routes]`,
`[terminal]`, `[ssh]` and `[events]`, all of `[auth]` but the token itself,
`store.dir`, and the three keys a run that stays open is governed by —
`input_timeout`, `input_grace` and `replay`, which were configurable from
the library alone until this file existed. A command line is for what
changes between one server and the next run of it; who may sign in, and
whether this server holds terminals or answers SSH, is not that.

`[routes]` switches whole groups on and off. A group that is off is not
registered, so its paths answer `404` exactly as a path this server never
had would: nothing tells a stranger that a door is there but shut. What each
group needs is a table rather than a chain of conditions, so a group added
later is a row in it:

| group | needs | because |
|---|---|---|
| `api` | — | |
| `playground` | `api` | the page has nothing to call without it |
| `websocket` | `api` | a socket is the same run by another door |
| `health` | — | a probe that goes off with the page is not a probe |
| `terminal` | `api`, `websocket` | a terminal is started over the one and carried on the other |

`terminal` is the one group that is off in the defaults, and the one with a
rule about the address: with it on and a listen address that is not the
loopback, `tls.cert` and `tls.key` are required, because a control sign-in on
that port runs commands on this machine. See *A terminal on the server*.

Asking for one of the middle two without `api` is refused by name. With
`websocket = false` the playground is told so by `/v1/schema` and stops
offering a run that stays open, rather than opening a socket at nothing.

`rota serve --print-config` prints the whole schema as TOML and exits
without serving, each line saying where its value came from — `# default`,
`# file`, `# env ROTA_TOKEN`, `# flag --timeout`, `# argument`. No secret is
printed, only whether there is one: every field the schema marks `secret` —
the token, a user's password, a token entry's digest, a webhook's `url` —
comes out as `"(set)"`, so the output can be pasted where the file itself
could not. With nothing secret set it is a file rota reads straight back;
with something set it says at the top that it is a report and not a file to
load.

rota has no database, and this file configures none. What persists is the
store directory: the accounts, the homes rota stages for them and, now, this
file.

Every route this server can register is here, with the role it takes. `open`
means no credential at all — the page, the assets, the health probe and the
three doors a sign-in goes through, which cannot be asked to prove who they
are first. Everything else is `watch` (reading) or `control` (changing);
see *Who is asking, and what they may do*.

| Method | Path | Role | |
|---|---|---|---|
| `GET` | `/v1/health` | open | never rate-limited: `{"ok":true}` and nothing else. Its own group, so it survives switching the page off |
| `GET` | `/` | open | what this is and its version. With the rest of the `playground` group |
| `GET` | `/playground` | open | the playground, a page over the API |
| `GET` | `/terminal` | open | the terminal page. With the `terminal` group, not this one: a server may serve either page without the other |
| `GET` | `/assets/term/{file}` | open | the terminal page's own scripts and styles; with the `terminal` group |
| `GET` | `/assets/{file}` | open | what both pages are made of in common — `page.css` and `page.js`; present wherever either page is |
| `GET` | `/assets/xterm/{file}` | open | the vendored terminal emulator, with the `terminal` group |
| `GET` | `/invite/{code}` | open | spends a single-use link and lands on a page — the terminal where there is one, the playground otherwise |
| `GET` | `/v1/session` | open | who this request is: `{name, role, via, expires}`, or `401` |
| `POST` | `/v1/session` | open | `{"name":"…","password":"…"}` → the same, and the session cookie |
| `DELETE` | `/v1/session` | open | end this session |
| `GET` | `/v1/schema` | watch | every provider, its models, efforts, defaults and fields; and what the pages offer by it, among them `terminal`, `shell` and `remote_control`, each true where the file turned it on |
| `GET` | `/v1/accounts` | watch | accounts in rotation order, with usage, status, order, threshold, `long_until`, `login_until`, `no_credit_until`, `remote_control` and when limits were read, and `usage_wait_until` while the provider has asked rota to wait; `default` names the one a bare run would use. `?refresh=stale` reads first what is stale, as `rota list` does: a reading older than five minutes or taken before a reset it reports, and none younger. `?refresh=1` reads every account again, each at most once a minute |
| `GET` | `/v1/accounts/{id}/schema` | watch | the models *that* account may actually use |
| `POST` | `/v1/run` | control | run a prompt on whichever account the rotation picks |
| `POST` | `/v1/accounts/{id}/run` | control | run a prompt on that account |
| `GET` | `/v1/runs` | watch | the runs staying open right now, and the ones that have just ended |
| `GET` | `/v1/runs/{id}` | watch | one of them: its account, state, how many messages are waiting, whether anyone is reading |
| `GET` | `/v1/runs/{id}/events` | watch | attach to its stream, `?since=N` replaying what was missed |
| `POST` | `/v1/runs/{id}/messages` | control | `{"text":"…","steer":false}` — one more message into it |
| `POST` | `/v1/runs/{id}/interrupt` | control | stop the tool it is running |
| `POST` | `/v1/runs/{id}/close` | control | no more messages: it finishes its turn and exits |
| `GET` | `/v1/ws` | control | a WebSocket that starts a run on whichever account the rotation picks and carries it both ways |
| `GET` | `/v1/accounts/{id}/ws` | control | the same, on that account |
| `GET` | `/v1/runs/{id}/ws` | watch | attach a WebSocket to a run already going, `?since=N` replaying what was missed |
| `GET` | `/v1/events` | watch | the server's events as a stream (`text/event-stream`), each an `id:`, an `event:` and one `data:` line of JSON, with `: ping` every 25 seconds: after `Last-Event-ID`, else after `?since=N` (`0` is all of the last 1024 kept), else from now, and `?on=account.*,session.ended` for only those. Asked for events older than it keeps, it says `event: gap` first. It ends when the server begins to stop, and a page sign-in's stream when the sign-in ends. `503` past 64 streams at once from the network, or past 16 for one sign-in (a page session, else a token or a user); the control socket's own, which the daemon's sinks read, are not counted — see *[Events](#events)* |
| `POST` | `/v1/events` | control | publish a test event: `{"type":"test","sink":"…"}` → `202 {"id":N}`, for that sink or, with no `sink`, for every one; `429` for a second one for the same sink within a second; `rota serve status --test` is what waits for each sink's outcome |
| `GET` | `/v1/terminals` | watch | the terminals running right now, and the ones that have just ended; a held session, in a process of its own under the rota daemon, adds `"held":true`, `state` (`live`, `ended`, `interrupted`, `broken`, or `resuming` while one is started again or moved), `attachable`, `reachable`, `pid` (its holder), `name`, `title`, `conversation`, `conversation_cwd`, `resumable` (a stopped claude session on a known conversation), `ended_at` once it has stopped, `made_by` for a holder this rota cannot attach to (`unknown` when its record does not say), `status` (`running`, `needs_you`, `quiet` or `stopped`), and `waiting_for` (what the CLI's own registry says it waits on its person for, `""` while it waits for nothing and once it has stopped), which only a session the daemon holds carries: one described from its record alone has none. The daemon also lists the held sessions its store's records describe: the stopped ones, for `keep_stopped`, and the running ones it is not linked to |
| `GET` | `/v1/terminals/{id}` | watch | one of them: what it runs, who is watching, who holds the keyboard, and the same held fields, for a stopped held session too |
| `POST` | `/v1/terminals` | control | `{"account":1,"args":[],"cwd":"…","cols":120,"rows":40,"label":"…"}` — start one, with `"resume":"<conversation id>"` on a Claude Code conversation (*[Resuming, moving and forgetting](#resuming-moving-and-forgetting)*); `503` when the server is stopping as it starts, and a held session started by then goes on running for the next daemon to take up. Over the control socket alone, `"env":["NAME=value",…]` is the environment a held session starts from in place of the daemon's, which its holder keeps the variables that describe another terminal out of, and `"remote_control":true`, or the session's name, starts an account's CLI with Claude Code's Remote Control on for whichever account is chosen, turning its setting on first and refusing what could not work, by the same rule and in the same words as `rota run --remote-control`. So are a claude account's `args` that ask for Remote Control themselves, in the spellings *[Remote Control](#remote-control)* lists, which are handed over as they are once the account is readied. An empty `env` is `400`, since it would start the session with no `PATH`. Where `terminal.remote_control` is true, a control principal on the port may send `remote_control` too, readied the same way, and the audit log's `terminal remote control` names who did; the rest stay the socket's. From a token or a page's user each is otherwise `403`: *env is taken only over the control socket*, *remote_control is taken only over the control socket*, or *--remote-control and the remote-control subcommand are taken only over the control socket, as remote_control is*, and a `--settings` rota cannot read is *--settings that rota cannot read is taken only over the control socket, since it could turn Remote Control on*. Another provider's `args` and a shell's are not read for it. A claude account whose remote control setting is off is launched behind Claude Code's own `disableRemoteControl`, in a file readable by this user alone that `--settings` names at both ends of the arguments, with the session's own one in a flag's position folded in and one that is another flag's value left as it is; over the socket one rota cannot read is `400` *--settings that rota cannot read leaves no way to keep Remote Control off in this session, so it is not started; name a settings file rota can read, or give the settings inline* |
| `DELETE` | `/v1/terminals/{id}` | control | end one: a hangup, then a kill three seconds later, or five for a held session, whose holder kills its own CLI at three and records how it ended; a running held session the daemon is not linked to is hung up by signal, once however often it is asked, and only while its pid is still the holder its record names: `409` when it is not, or when its record names no process this rota can check. A stopped held session being resumed or moved is stopped by stopping that, `200 {"ok":true}` |
| `PATCH` | `/v1/terminals/{id}` | control | a held session changed, on the rota daemon: `{"resume":true,"cols":120,"rows":40}` starts a stopped claude one again under its own id on its conversation, `{"account":13}` moves its chat to another claude account, live or stopped, asking first with `409` `reason` `confirm` when that costs something and made with `"confirm":true`, and `{"forget":true}` forgets a stopped one; `env` over the control socket alone, as `POST`'s. The answer is the description, `{"ok":true}` for a forget, or the error with a `reason`: `not_found`, `running`, `moving`, `conversation`, `provider`, `confirm`, `not_held` or `foreign` — see *[Resuming, moving and forgetting](#resuming-moving-and-forgetting)* |
| `GET` | `/v1/terminals/{id}/ws` | watch | attach to one, `?since=N` in bytes and `?mode=watch` to look without taking the keyboard; what may be sent *back* in is decided per frame. A held session the daemon is not linked to answers `409`, saying why, and so does an attach over the control socket that would close a loop of held sessions attached into each other (*[Attaching from a terminal](#attaching-from-a-terminal)*) |
| `POST` | `/v1/terminals/{id}/messages` | control | `{"text":"…","force":false}` — type a message into a held session the way a person would, once it is ready for one: the text, then Enter. It is typing, so the keyboard must be free or held by the sender's own person, and until it is typed nobody else types into the session but one Esc or Ctrl-C. `200 {"ok":true}` once typed; `409` with `reason` `waiting` (the CLI waits on its person, where Enter may approve something; `"force":true` types anyway), `keyboard` (with `holder`), `ended`, `moving` (a session being resumed or moved, which is typed into once it has), or `not_held` (a terminal that is not a held session, or one the daemon is not linked to); `504` with `reason` `timeout` when it never became ready in 30 seconds |
| `PATCH` | `/v1/accounts/{id}` | control | `{"order":1,"threshold":80,"cwd":"/srv/api","config_dir":"/srv/homes/api","sessions":"own","remote_control":true,"long":"forget"}` — its place in the rotation, when to move on, where it belongs, where its conversations live (`shared`, `own`, or a directory — confined exactly as `config_dir` is), whether a claude account keeps its own `.claude.json` for Claude Code's Remote Control, and `"long":"forget"` to throw away its long-lived token. A `remote_control` that changes the setting, on or off, is taken over the control socket alone, since it decides whose claude.ai identity the account's Remote Control acts as: from anybody else the whole request is `403` *remote_control is taken only over the control socket*, and nothing is changed. One that is what the setting already is changes nothing and is taken from anybody, so a client may send back what it read |
| `DELETE` | `/v1/accounts/{id}` | control | forget it, and delete the home rota made for it, staged credentials included; a `config_dir` somebody chose holds their memory and skills and stays, but for the account's login in it. A claude account's daemon is stopped first, and its macOS keychain item removed before its home |
| `POST` | `/v1/login` | control | `{"provider":"claude","long":false}` → `{id, provider, url, kind, createdAt}`, with `long`, `delegated` and `account` when they are set, and never the login's state: the PKCE verifier stays with the parked login. `"long":true` asks for a long-lived token instead. `{"account":1}` begins a login for account 1 that only its approval finishes, as `rota login 1` does for an account whose login rota holds; it takes no `long` or `provider`, an unknown account is `404`, and an API key, or an account its own CLI signs in, is `400`, since rota has no sign-in to start for either; the second adds `"reason":"delegated"`, for a client to send the person to that CLI. Check `account` in the reply: it is there only when the login is bound, and a misspelled field, or a server from before `account` was read here, begins an unbound login instead. `{"key":"sk-ant-…","label":"…"}` makes an account on an API key at once → `{id, status, credential, order, label}`, with `warning` when the key could not be checked; `{"account":1,"token":"sk-ant-oat…"}` stores a `claude setup-token` token as that account's long-lived one → `{"long_until":"...","status":"long"}`, and an API key sent as `token` is refused with `400` by its prefix, without being sent anywhere, as is a refresh token (`sk-ant-ort…`), a claude.ai session cookie (`sk-ant-sid…`) or an Admin API key (`sk-ant-admin…`) sent as either. Neither comes back or is logged |
| `POST` | `/v1/login/{id}` | control | `{"code":"..."}` → the account, or `{"status":"pending"}`; a long login answers `{"long_until":"...","status":"long"}`; either carries `"warning"` with what the store said as it finished, such as a home kept from the new login for its sealed keychain item (*Sealed*); a login begun for an account, by `{"account":1}` or `rota login <account-id>`, is refused unless that account approved it, and stays parked. A refusal no approval can put right, the account removed meanwhile or its e-mail approved under another of the provider's ids, is `400` with `"reason":"unfinishable"`. A code the provider does not accept is `400` in the provider's words, and the login stays parked for the right code. If the store's record of which logins were begun for an account (`pending-for.json`, beside the parked logins) cannot be read, this and `{"account":N}` answer `409` with what to remove, and nothing is finished until it is |
| `POST` | `/v1/auth` | control | what `POST /v1/login` was called before the API and the command agreed on one word; kept working for anything already calling it |
| `POST` | `/v1/auth/{id}` | control | likewise for `POST /v1/login/{id}` |
| `POST` | `/v1/invites` | control | `{"ttl":"10m"}` → `{"url","expires"}` — a single-use link that signs somebody in as a watcher |

The `/v1/terminals`, `/assets/xterm/` and `/assets/term/` rows exist only
where `routes.terminal` is on, and the pages and `/assets/` only where a
page is served; a group that is off answers `404`, as above.

```sh
curl -H "authorization: Bearer $T" -X POST localhost:8787/v1/accounts/1/run \
  -d '{"prompt":"summarize this repo","model":"sonnet","effort":"low"}'

curl -H "authorization: Bearer $T" -X POST localhost:8787/v1/run \
  -d '{"prompt":"summarize this repo"}'          # the rotation chooses
```

Both replies carry `"account"`, so a caller that left the choice to the
rotation still learns which account answered — including a streamed one,
whose terminal `done` event names it too. An empty rotation answers `409`
rather than `404`: the accounts exist, none of them is available. A model
belongs to one provider, so pinning one to a request that has not chosen a
provider yet is refused if the rotation lands somewhere else — leave `model`
out, or name the account.

`{"stream": true}` switches the reply to Server-Sent Events; ask for
`Accept: application/x-ndjson` to get one JSON object per line instead.
Closing the connection stops the CLI and everything it started: on Linux and
macOS it is asked with SIGTERM and killed three seconds later if it has not
gone, because Claude Code rotates its refresh token and a process killed in the
middle of saving one loses the login. What travels
down it is rota's vocabulary, not the vendor's — see below.

Files can travel with the request — either `"files": [{"path":"a.txt",
"content":"<base64>"}]` or a multipart body whose `request` part is that same
JSON. They land in a directory private to the request, which is added to the
session and deleted afterwards.

### A log file instead of the terminal

A server logs to stderr. `log_file` in `[server]`, or `--log-file PATH`,
sends every line it writes there instead — the start-up line and its
warnings, each request it logs, the http server's own errors — so it can run
with nothing on the terminal. Like `quiet`, it is the file's key and a flag,
and no environment variable. `quiet` still decides how much is written. The
lines are the ones stderr would have shown, except that the server's own
plain lines — the start-up line, the warnings, `routes:` and `shutting
down` — begin with an RFC 3339 time in the file, as slog's lines carry
`time=`, so a restart in a log that is appended to can be dated. Without a
log file, stderr is exactly what it always was.

The one exception is a server that fails to start or stops on its own: the
reason goes into the file and to stderr as well, so a failure is never
silent. Anything refused before the file is open — the configuration, the
file itself — is said on stderr alone, there being no log yet to put it in.

The path must be absolute and its directory must already exist. It is
opened for appending, so a restart adds to it, and made with mode 0600.
Every time it is opened — at the start, and again after each rotation — a
link at the path is refused rather than followed and a FIFO there is
refused at once rather than waited on (both on unix), and what was opened
must be a plain file; on unix it must also be its owner's alone, a file
group or others can read or write being refused the way `server.toml` is.
Windows has no such bits, so the mode is not checked there.

```
server.log_file: /var/log/rota/rota.log is readable or writable by other
users (mode 0644); it is its owner's alone, so fix it with: chmod 600
/var/log/rota/rota.log
```

When a write would take the file past 20 MiB it is moved to `rota.log.1`,
the older ones move up by one, the fifth goes, and a new file is started:
four old files are kept, the newest as `.1`, so a server whose rotations
succeed fills a hundred mebibytes at most. The log is moved first and the
older files only after it: if it cannot be moved, nothing older is touched,
writing goes on into the same file, which keeps growing, and the next try
waits for another 20 MiB. A `rota.log.0` or `rota.log.folding` that a crash
left in the middle of a rotation joins the chain as the newest old files
when the log is opened, and before the next rotation, rather than written
over; one that cannot be moved, such as another user's in a shared
directory, is left where it is and costs no older file. If the new file
cannot be opened after a rotation, the log goes to stderr until it can: the
file is tried again after a minute, or once another 20 MiB has gone to
stderr, whichever is first, and each switch, either way, is said once on
stderr. A server that then stops with an error says it there once, not
twice.

One log file belongs to one server. Two servers given the same path each
rotate it on their own count, and one may move the file out from under the
other.

Nothing new is logged for having a file, and none of the lines holds a
token or a password.

### The daemon

```sh
rota serve start              # in the background, for the store ROTA_HOME names
rota serve start --ctl-only   # ...on its control socket alone
rota serve status             # exits 0 with a daemon, 3 without
rota serve stop               # the daemon goes; its sessions stay
rota serve stop --all --yes   # the sessions go too
rota serve install            # systemd or launchd runs it from now on
rota serve uninstall          # ...and no longer
```

A store can have one daemon: a server that holds its sessions in processes
of their own, which outlive it, and that this machine's commands reach over
its control socket. What a held session is, and what becomes of it, is
*[Held sessions and the daemon](#held-sessions-and-the-daemon)*; this is
the daemon itself. `rota serve` in the foreground is unchanged by it, and
the two differ like this:

| | `rota serve` (foreground) | the daemon |
|---|---|---|
| Started by | a person, as always | `rota serve start` — by a person, or `--ctl-only` by `rota run --detach` and the TUI's Sessions when none runs — or a supervisor running `rota serve start --foreground` |
| Runs | with its flags and defaults, unchanged | `rota serve start --foreground`, with the file's settings and no flags but `--ctl-only` and `--config` |
| Sessions | terminals in its own process; stopping it ends them | held sessions, one holder process each, which outlive it |
| TCP | `127.0.0.1:8787` by default, with a token | only where `server.toml` sets `[server] listen`, and never with `--ctl-only` |
| control socket | no | always, `ctl.sock` |
| SSH | with `[ssh] enabled` and `[routes] terminal` | with `[ssh] enabled`, and never with `--ctl-only` (*[Over SSH](#over-ssh)*) |
| Token | `--token`, `ROTA_TOKEN` or the file, and it will not start without one | `ROTA_TOKEN` or the file's, or else 32 random bytes held in memory and never written |
| Logs | stderr, or `log_file` | `<store>/daemon.log`, or `log_file`; never stderr |
| Events | streamed over `GET /v1/events`, and sent nowhere | streamed, and sent to every `[[events.sink]]` — see *[Events](#events)* |

**Starting.** `rota serve start` runs `rota serve start --foreground` in a
session of its own, in `/`, with its standard streams on `/dev/null` and
`ROTA_HOME` set to the store's absolute path, and `CLAUDE_CONFIG_DIR` and
`ROTA_CLAUDE_HOME` made absolute when they name a directory relatively, so a
store or a Claude Code directory named relatively is still the one meant.
The daemon outlives the terminal it was started at, and keeps none of the
variables that describe it, the ones a held session never inherits.
Started inside a CLI rota launched, by hand or by `rota run --detach`, it
keeps nothing that CLI carries for its account either: `ROTA_ACCOUNT_ID`,
`ROTA_ACCOUNT`, `ROTA_PROVIDER`, the account's `CODEX_HOME`, `GROK_HOME` or
`KIMI_CODE_HOME`, and the token or key it was handed. Its
`CLAUDE_CONFIG_DIR` is the person's own, by the rule `install` uses, so a
shell it holds does not run as that account. It reads the configuration
first, as the daemon will, so a configuration the daemon would refuse is
refused at the terminal; a certificate or token file it names is opened by
the daemon alone, and one it cannot open is in the log lines a failed start
quotes. Then it waits up to ten seconds for the daemon to answer on its
control socket and says

```
rota daemon started for /home/me/.rota (pid 4242); control socket /home/me/.rota/terminals/ctl.sock; http on 127.0.0.1:8787
```

the last part only with a port, and `; ssh on 127.0.0.1:2222` after it
only with an SSH server. A daemon that stops before it answers is
said with the last five lines it wrote to its log, and the exit is `1`. A
daemon already running is `rota daemon already running for <store> (pid N)`
and exit `0`, whether it was found before anything started or won the store
from this start's own daemon, which then stops, saying in the log that
*another rota daemon serves* the store: two starts at once make one daemon,
and both exit `0`. When the file this start reads says `[ssh] enabled` and
the daemon running, answering on its control socket, serves no SSH, a
second line says why: *it does not run the SSH server [ssh] turns on: a
daemon started with --ctl-only, as rota run --detach starts one, never
does; rota serve stop, then rota serve start, runs it*. A start that is
itself `--ctl-only`, or a file without `[ssh] enabled`, never adds it.
Once started, a daemon takes up every session still running on its store,
as one restarted would.

A daemon serves the store it is started for, which is the one `serve stop`
and `serve status` look at, so a `server.toml` whose `[store] dir` names
another store is refused; start it with `ROTA_HOME` set to that one instead.
A daemon runs in `/`, so a path its file names relatively would be one
under `/`: in daemon mode a relative `runs.roots`, `tls.cert`, `tls.key`,
`auth.token_file` or `store.dir` is refused by its key, *runs.roots: "work"
is relative; a daemon runs in /, so every path in its file must be absolute
in daemon mode* (`log_file` is refused relative everywhere). The warnings it
logs for a port name those keys, `runs.roots` and `runs.allow_dangerous`,
where foreground serve names its flags.

The holders it starts are `rota serve hold` from the path rota was started
by — links kept as typed, found on `PATH` as the shell found it — resolved
once at start. A rota replaced in place at that resolved path starts new
holders from the new binary. An upgrade that removes it, as a versioned
install does when it moves its link on, is followed: the path rota was
started by is resolved again, and new holders come from where it leads now.

**While it runs** it logs to `<store>/daemon.log`, or to `[server] log_file`,
rotated as *[A log file instead of the
terminal](#a-log-file-instead-of-the-terminal)* says, with every line
carrying its `pid`. A port it opens is bound, and its certificate read,
before it says it has started, and the warnings foreground serve prints for
a port go into the log. `daemon.pid` names it, and the port it serves on,
for `serve status` to read. A hangup does not stop it.

**Stopping.** Run from inside a held session — by the agent in one, or by
anything it started — `rota serve stop` is refused, with or without `--all`:
*rota serve stop is refused inside held session <id>; run it from outside
the session*. It tells by the same rule the control socket lets such a caller
only watch by, and is the same guard against accidents, not a wall.
Elsewhere it sends the daemon SIGTERM — only while its pid
is still the process `daemon.pid` names — and waits up to a minute for it to
let go of the store. That is moments, as a rule; the minute is for a refresh
under way, which is finished first, so that the provider's answer is saved
and in its home before the daemon goes. It closes its SSH server first,
ending each connection to it, and within ten seconds it closes its port and
its control socket, giving what they are serving all but the last second to
finish; then its event sinks have until the ten seconds are up to send what
they have, `daemon.stopped` last (*[Events](#events)*); then it ends every
WebSocket either of them handed over, each told `1001` *the server is
stopping*, lets go of every session, still running, waits up to 45 seconds
for any refresh still under way, and lets go of the store last. The goodbyes
have what is left of the ten seconds, and a second at least, so a drain that
ran out makes the stop a second longer. It says `rota daemon stopped; N
sessions keep running`. With no daemon it says `no rota daemon is running
for <store>` and exits `0`.

`rota serve stop --all` ends the sessions as well. At a terminal it asks
first; anything but `y` or `yes` stops nothing and exits `1`, and off a
terminal it is a usage error without `--yes`. Each running session is asked
to end over the control socket — a hangup, and a kill five seconds later for
a holder still there — and waited for until its lock is free, which its
holder lets go of only once its CLI has gone; then the daemon is stopped:
`rota daemon stopped; N sessions ended`. With no daemon running, each
holder still running is hung up directly, by the same rule, and killed if
its lock is still held five seconds later. A session that would not end is
named, with why, and the exit is `1`.

**Status.** `rota serve status` reads `daemon.pid` for the daemon and asks
it for its sessions, or with no daemon reads their records. A daemon that
holds the store and does not answer within five seconds is said as that,
and is an error, never *no daemon*. It says

```
rota daemon running for /home/me/.rota (pid 4242, rota 1.4.0, since 2026-11-07T15:00:00+05:00)
control socket /home/me/.rota/terminals/ctl.sock
sessions: 2 running, 1 stopped
```

with `http on <address>` before the last line when it opens a port, and
after it `ssh on <address>, host key <fingerprint>` when it serves SSH, the
fingerprint the one a client is shown (*[Over SSH](#over-ssh)*); after the
sessions line, one for each event sink the daemon sends to, as *[What a sink
says it did](#what-a-sink-says-it-did)* shows; the time is in this machine's
zone. With no daemon it says `no rota daemon is running for <store>`, and
the sessions line after it only when the store
has a record of a running or a stopped one. With `--json`:

```json
{
  "running": true,
  "pid": 4242,
  "version": "1.4.0",
  "started": "2026-11-07T10:00:00Z",
  "store": "/home/me/.rota",
  "ctl": "/home/me/.rota/terminals/ctl.sock",
  "http": null,
  "sessions": {"live": 2, "stopped": 1}
}
```

`http` is the address of its port, or `null`; with no daemon, `running` is
`false`, `pid` is `0`, `version` is empty and `started` is `null`. A daemon
that serves SSH adds `"ssh": {"addr": "127.0.0.1:2222", "host_key":
"SHA256:…"}`; one that does not has no `ssh` key at all, so the document
is the same as before for every file without `[ssh] enabled`. A daemon that
sends events adds `sinks`. `--test` sends a test event to a sink, or `all`,
and says what each did (*[Events](#events)*).

In what `serve start`, `stop`, `status`, `install` and `uninstall` print, a
tab, an escape or any other control character in a store, socket, log or
unit path, an address, a version or a session's id is drawn as a space, as
it is in an account's name, and so is one in the log lines a failed start
quotes and in what a supervisor answered, whose own lines stay lines.
`--json` keeps every value as it is.

**Under a supervisor.** `rota serve install` hands the daemon to the
system's own supervisor, so that it starts at login and its sessions go on
through a restart. On Linux it writes a systemd user unit to
`$XDG_CONFIG_HOME/systemd/user/`, or `~/.config/systemd/user/`, and runs
`systemctl --user daemon-reload` and `systemctl --user enable --now` on it;
on macOS it writes a launchd agent to `~/Library/LaunchAgents/` and runs
`launchctl bootstrap gui/<uid>` on it, after `launchctl bootout` of any
agent still loaded under its label. It says

```
rota daemon installed for /home/me/.rota: /home/me/.config/systemd/user/rota.service
```

The store `~/.rota` has the unit `rota.service` and the label
`com.github.professor93.rota`; any other store has both with
`-<the first 8 hex of the sha256 of its absolute path>` added, so each store
has a unit of its own. The unit runs `rota serve start --foreground` from the
path rota was started by, links kept as typed, so a package manager's link
that an upgrade moves on — Homebrew's `/opt/homebrew/bin/rota` — is followed
at the next start. It is given `ROTA_HOME`, the store's absolute path,
`PATH` as it is where `install` runs, and the person's own Claude Code
directory as `CLAUDE_CONFIG_DIR`, by absolute path, only when a variable
names one, by the rule every rota finds the person's by: `ROTA_CLAUDE_HOME`
where it is set — inside a CLI rota launched, whose `CLAUDE_CONFIG_DIR` is
the account's — none inside one an older rota launched (`ROTA_ACCOUNT_ID`
with no `ROTA_CLAUDE_HOME`), and `CLAUDE_CONFIG_DIR` elsewhere. So are the
proxy and CA variables `HTTPS_PROXY`, `https_proxy`, `HTTP_PROXY`,
`http_proxy`, `ALL_PROXY`, `all_proxy`, `NO_PROXY`, `no_proxy`,
`SSL_CERT_FILE`, `SSL_CERT_DIR` and `NODE_EXTRA_CA_CERTS`, each only when
`install` finds it set, an empty one too, exactly as it had it, so the daemon's
own refreshes, usage readings and model lists reach the API as the shell that
installed it did. A CLI the daemon holds, on a login or on an API key, is
launched as any CLI is, with the proxy and certificate variables a launch
drops taken out: only `NO_PROXY` and `no_proxy` reach it, and its proxy is
the one in Claude Code's own settings, `env` in its `settings.json`. With
any of them the file is written readable by its owner alone, since a proxy
URL can hold a password, and `install` says one more line naming them, never
their values; the daemon's environment still shows them to your own user, in
`launchctl print` or `/proc`. With none set the unit is as it was. Nothing
else of that environment is. A supervisor does not pass `ROTA_TOKEN`, so a
daemon that opens a TCP port wants `auth.token_file` or `[[users]]` in
`server.toml`; the control socket needs no token. The systemd unit has
`KillMode=process` and the launchd agent `AbandonProcessGroup`, so stopping
either stops the daemon and never its sessions, and each restarts a daemon
that fails, five seconds later under systemd. A daemon that finds another
already serving the store has not failed: it says so in its log and exits
`0`, so neither starts it again while that one runs. The agent's
`ProcessType` is `Interactive` because with none, launchd's default, the
daemon and every session it holds were measured at priority 20 under a
ceiling of 20, where `Interactive` runs them at 31 under 63, as a daemon
started by hand does. On Linux, where the user does not linger, it adds *run
"loginctl enable-linger <user>" so the daemon starts at boot and outlives
your login*: without it, systemd starts a user's units at login and stops
them at logout.

`install` reads `server.toml` as the daemon will, so a file the daemon
would refuse is refused before anything is written. While a daemon runs
and no unit of this store's is installed, it refuses: *a rota daemon is
running for <store> (pid N), started by hand; rota serve stop it, then
install*. With the unit installed, it first stops any daemon running for
the store — the unit's, or one started by hand meanwhile — as `rota serve
stop` does, its sessions going on, so the daemon the unit starts never
finds the store taken. Then it rewrites the unit and restarts it —
`systemctl --user restart` after `daemon-reload` and `enable`, or the same
bootout and bootstrap — and says `rota daemon reinstalled for <store> and
restarted: <path>`; that is how a new `PATH` or binary is taken up. A
supervisor that will not load the unit is said with its own words, each
command it failed named, and the file, written by then, is named too:
*<path> is written, but …; rota serve uninstall takes it away*. When a
daemon was stopped first, the error adds *The rota daemon that was running
is stopped, and its sessions keep running; rota serve start starts one
again*.

`rota serve uninstall` runs `systemctl --user disable --now` on the unit,
deletes it and reloads, or runs `launchctl bootout` and deletes the agent.
Every session goes on running, for the next daemon to take up: it says
`rota daemon uninstalled for <store>; N sessions keep running`. With no
unit installed it says `no rota daemon is installed for <store>`, asks the
supervisor nothing, and exits `0`. A `launchctl bootout` that answers the
agent is not loaded — exit status 3, *No such process*, as after a bootout
by hand — is what uninstall asks for, and not an error.

From `sudo -u`, `su` or a cron job, `systemctl --user` has no
`XDG_RUNTIME_DIR` that reaches a manager — none, the invoker's, or one
with no manager in it — and so no user bus. An `XDG_RUNTIME_DIR` with a
manager's socket at `systemd/private` in it is left as it is, whoever's it
is: root given yours, as `sudo -E` gives it, reaches your manager.
Otherwise, when `/run/user/<uid>` is your own directory and
`systemd/private` in it your own socket, `install` and `uninstall` give
systemctl `XDG_RUNTIME_DIR=/run/user/<uid>`, through which it reaches your
user manager, `user@<uid>.service`, with no bus. A command that fails is
then named with it: *XDG_RUNTIME_DIR=/run/user/<uid> systemctl --user
disable --now <unit>: …*. `install` from there writes that environment's
`PATH` into the unit, as it always writes the one it runs in — `sudo`'s
`secure_path` where it sets one, or cron's, often `/usr/bin:/bin` — so a
CLI in `~/.local/bin` may not be found; give it yours:
`PATH=$HOME/.local/bin:$PATH rota serve install`, or install from a login of
your own.

A supervisor that still cannot be asked — no manager listening there, say
— may leave the daemon running under the unit, and systemd, once it
reloads a unit whose file is gone, has no `KillMode=process` left for it:
the daemon stopping then ends every session in the unit, as was measured.
So when the supervisor fails, uninstall first stops the daemon as `rota
serve stop` does, while the unit is still loaded as it was written, and
waits for its process to exit — it lets go of the store before it has
finished serving what is in flight, for up to 10 seconds, and uninstall
waits 12. Only then does it delete the file and, on Linux, the link
`enable` made in `default.target.wants`, and it asks for no reload;
systemd forgets the stopped unit at its next one. It exits `1`, naming
what the supervisor said and what became of the daemon: *<path> is
removed, but systemctl --user disable --now <unit>: …; the rota daemon
(pid N) was stopped as rota serve stop stops one, and N sessions keep
running*, or *the rota daemon (pid N) is no longer running* for one that
went on its own before it was signalled. A file that cannot be deleted is
named in the error, which still says what became of the daemon and ends
*; <path> is kept*. A daemon that cannot be stopped, or whose process has
not exited within those 12 seconds, keeps the file and the link where
they are, and uninstall says so: *…; the rota daemon (pid N) is still
running and could not be stopped (…), so <path> is kept: with it gone,
systemd would end the unit's sessions when the daemon stops; run rota
serve uninstall again …* — *a rota daemon*, with no pid, when
`daemon.pid` names no process this rota can check, and on macOS *launchd
still has the agent loaded*.

On Linux the file goes, after the supervisor failed, only while the
unit's own daemon was running, or when nothing could start one again.
With none of the unit's running — none at all, one that went on its own
before it was signalled, or one started by hand, as `rota run --detach`
starts one, which uninstall stops all the same — there may be one to
come: 5 seconds after a daemon fails, systemd starts the unit again from
what it loaded, and whether it is waiting to, only systemd can say, over
its bus; stopping a daemon started by hand cancels nothing. A daemon it
starts then, under a unit whose file is gone, ends the unit's sessions
when it stops after the next reload. Which daemon is the unit's is read
from `/proc/<pid>/cgroup`, and one whose cgroup cannot be read is taken
for one started by hand. One started by hand from inside the unit's
cgroup — from a session the unit's daemon held, which stays there after
that daemon has gone — is taken for the unit's own: nothing outside
systemd tells the two apart. Nothing could start one again when no user
manager of yours runs: `/proc` can be read and shows itself, no process
of yours in it is `systemd --user`, and `/sys/fs/cgroup` has no
`user@<uid>.service`. Then the error is as above, and no reload is asked
for, since nobody would hear it. Otherwise the file and the link are
kept, and uninstall says so in one line: *systemctl --user disable --now
<unit>: …; no rota daemon is running, but systemd may be about to start
one again, as it does 5 seconds after one fails, which only systemd can
tell, so <path> is kept: with it gone, systemd would end the unit's
sessions when the daemon stops; run rota serve uninstall again …* — *the
rota daemon (pid N) is no longer running* for one that went on its own,
and *the rota daemon (pid N) was stopped as rota serve stop stops one,
and N sessions keep running* for one started by hand. On macOS the file
goes: launchd reads a plist only to load the agent, and one it starts
again goes on as it was loaded, `AbandonProcessGroup` and all.

A kept unit's line ends with what to do. Where systemctl could not
connect to the bus: *run rota serve uninstall again from an ssh or
console login of yours, or from sudo -u, su or cron while your user
manager listens at /run/user/<uid>/systemd/private*. After any other
failure: *run rota serve uninstall again once systemctl --user can stop
the unit*. On macOS: *run rota serve uninstall again from a login in the
Mac's GUI session*.

Like `rota serve stop`, `install` and `uninstall` are refused inside a held
session, since either may stop the daemon: *rota serve install is refused
inside held session <id>; run it from outside the session*, and the same
for `uninstall`. On Windows both are refused, as every held-session command
is.

**Detaching a CLI.** `rota run [id] --detach` hands the account's CLI to a
session the daemon holds rather than to the terminal it was typed at, and
returns. The session starts in that folder, at the size of the terminal on
standard input — 120×40 when it is not one — and from the command's own
environment rather than the daemon's, less the variables that describe
another terminal and the marks of a Claude Code or Codex session it was
typed in (the claude ones listed under *[Providers](#providers)*, and
`CODEX_THREAD_ID`, `CODEX_SESSION_ID` and `CODEX_TOOL_CALL_ID`), and with a
Claude Code directory it names relatively named absolutely, as for the
daemon. The daemon chooses the account when none is named, as
for any session it holds. The CLI's own arguments go after `--` or `-i`; a
prompt, or `-p`/`--print` among those arguments, is a usage error, since a
held session has nobody to answer, and so is `--share`. `--label` names the
session. With no daemon running, one is started on its control socket
alone, whatever `server.toml` says about a port, and said:

```
rota: started the rota daemon for /home/me/.rota (control socket only; rota serve stop ends it)
rota: claude/me@example.com via claude — held as session api (0123456789abcdef); rota send api "..." types into it, rota list --sessions lists it
```

all on stderr. When `server.toml` names event sinks, the first line ends
`; events to telegram, webhook`: a daemon started this way sends them as
any daemon does (*[Events](#events)*). A session whose name has a control
character in it is shown with a space for each, as an account's name is,
and `rota send` is shown its id instead, since the name as shown matches
nothing. A daemon another start got to first, between this one's look and
its start, is named instead of the first line — *rota: a rota daemon is
already running for /home/me/.rota (pid 4242)* — since it may serve a port
as well. `--json` prints the session instead of the line about it, as the
daemon describes it: the document `GET /v1/terminals` lists, with the
account an object and `ended` a bool (*[A terminal on the
server](#a-terminal-on-the-server)*). `--remote-control` with an account named
readies it here, as a run that opens the CLI does; with none named the
daemon readies whichever it chooses. A daemon that holds the store and
does not answer within five seconds is an error, and no second daemon is
started beside it.

An account a held session is running is busy as it would be under any run,
and `rota run <id>` on it says which session has it, at the end of its
error: *— held by session api (0123456789abcdef)*.

**Sending into a held session.** `rota send <session> "text"` types the text
into a held session, and Enter 100 ms later, the way a person would: as a
paste where the CLI has bracketed paste on. The session is named by its id,
the start of one four characters or longer, or the label, the name or the
folder of a running one — an id it begins before a name, and two of either
an error that names their ids. So the word `--detach` said, the folder for
a session nobody labelled, goes on finding it once its CLI names the
conversation; the title the CLI sets finds nothing. A run started with
`--input` of that id is tried first, as it always was; a target with a path
in it is never a run's. White space at either end of the word, or of a name,
is not read, for a run or a session: `" api"` finds api, and three
characters of an id and a space are three, too few to begin one. It waits
until the CLI is ready for a message — idle, by Claude Code's own record of
the session, or 1.5 seconds without output where there is none — for up to
30 seconds, and while it waits nobody else types into the session but one
Esc or Ctrl-C. It prints nothing once the text is in, or `{"ok":true}` with
`--json`. Every refusal exits 1:

```
rota: session api is waiting for a permission or a question, and Enter there may approve a tool; --force sends anyway
rota: alice holds the keyboard of api
rota: session api did not become ready within 30s; nothing was typed
rota: session api has ended
rota: no run or session api; rota list --sessions shows what is running
```

With `--json` a refusal is `{"error":"…","reason":"…"}`, the reason the
daemon's — `waiting`, `keyboard` (with `holder`), `timeout`, `ended` or
`not_held` — so a script can tell a send to force or retry from one to give
up on; anything else that fails is `{"error":"…"}`. `--force` counts a CLI
waiting on its person as ready, and types into it. `--interrupt`, `--steer`
and `--close` are a usage error for a held session: *those are for a run
started with --input*. Only reaching the session needs the daemon. With
none running, the store's records are matched by the same rule: a send
that names a running held session says so — *session api is running, but
no rota daemon serves /home/me/.rota to type into it; rota serve start
starts one* — and one that names a stopped one says it has ended.

### Who is asking, and what they may do

Every request is made by a **principal**: a name to put in the log, a role
that decides what it may ask for, and how it arrived. A request is resolved
to one in that order — a bearer token first, then the session cookie — and a
request with neither is `401` in the words it has always been.

There are two roles and there is no third. `watch` may read everything and
change nothing; `control` may do anything this server does, which includes
running a coding agent on this machine with a shell. A role between them
would have to be decided route by route, which is what the table below is
instead of.

| | `watch` | `control` |
|---|---|---|
| every `GET` under `/v1` — accounts, usage, the runs, a run's event stream | yes | yes |
| attach to a run over a WebSocket, read-only | yes | yes |
| the page | yes, read-only | yes |
| start a run, over HTTP or a socket | no | yes |
| message, steer, interrupt, close a run | no | yes |
| `PATCH` and `DELETE` an account, sign one in | no | yes |
| make an invite | no | yes |
| list the terminals, and attach to one | yes, read-only | yes |
| start or kill a terminal, and hold its keyboard | no | yes |

That is one table in the code as well — route to role, consulted by the
middleware, checked against the routes actually registered by a test — which
is why the terminals are rows in it rather than checks scattered through
handlers, and why the frames a terminal's socket takes are a second table
beside it. A route nobody wrote a row for takes `control`.

A principal whose role does not cover what it asked for gets `403` and the
sentence *this sign-in may only watch; nothing here can be changed from it*,
or *this caller may only watch; nothing here can be changed from it* for
`local` on the control socket, which signed in to nothing. It is not
`401`, because there is nothing to try again with, and it is not counted
as a guess: somebody who proved who they are and clicked the wrong thing
must not cost their address its access.

#### The principals

The token `rota serve` is started with — `--token`, `ROTA_TOKEN`,
`[auth] token`, `token_file`, `token_env` — is the principal `token`, with
the role `control`. Nothing about it has changed. The daemon's control
socket has one more, `local`, which no request names; see
*[The control socket](#the-control-socket)*.

Beside it the file may name people and more tokens:

```toml
[[users]]
name     = "inoyat"
role     = "control"
password = "pbkdf2-sha256$600000$<salt, base64>$<hash, base64>"
ssh_keys = ["ssh-ed25519 AAAA... inoyat@laptop"]   # optional: see Over SSH

[[tokens]]
name   = "ci-watch"
role   = "watch"
sha256 = "<hex of sha256(the token)>"
```

Names are unique within each table and non-empty, and no user or token of
a daemon is called `local`, which is the control socket's own; a role is
one of the two words; a password must parse, with at least 100 000
iterations, a salt of at least 16 bytes and a 32-byte hash; a digest is 64
hexadecimal characters.
Every refusal names the entry — `[[users]] "inoyat": password: …` — because
whoever reads it is looking at a file with several of them in it.

A user may list `ssh_keys` as well, the public keys they sign in with over
SSH (*[Over SSH](#over-ssh)*). One with keys may leave the password out,
and then signs in over SSH alone: on the page that name is answered as an
unknown one is, with the same sentence, the same derivation and the same
count against the address. A user with neither is refused as before,
``[[users]] "inoyat": password is empty; make one with `rota serve passwd
inoyat` ``. Each key is one line as `authorized_keys` writes it, with nothing
before its type, and one key is one person's: *`[[users]] "bob": ssh_keys
#1 is also "inoyat"'s; one key is one person`*. A public key is not a
secret, so `--print-config` prints it as written.

**rota never writes this file.** A program that edits a file somebody else
also edits has to merge, and a merge of the file that decides who may reach
a server is a class of bug nobody needs. Three commands print instead:

```sh
rota serve passwd inoyat --role control   # asks twice, echoes nothing, prints [[users]]
rota serve token ci-watch --role watch    # prints the token once, and [[tokens]]
rota serve invite --ttl 10m               # asks a running server for a watcher's link
```

`serve passwd` turns the terminal's echo off with one `ioctl` — `TCGETS` on
Linux, `TIOCGETA` on the BSDs and macOS, in two small build-tagged files,
because the standard library is the whole dependency list. Where it cannot,
it says so before asking rather than silently showing what is typed. With
standard input redirected it reads one line, which is how a script uses it.

`serve token` prints the token once and nowhere else: the file holds only
its SHA-256, so a `server.toml` somebody reads gives them nothing to send. A
lost token is replaced, not recovered.

#### Signing in on the page

| Method | Path | |
|---|---|---|
| `GET` | `/v1/session` | the current principal `{name, role, via, expires}`, or `401`. The page asks this first |
| `POST` | `/v1/session` | `{"name":"…","password":"…"}` → the same, and the cookie |
| `DELETE` | `/v1/session` | ends the session and clears the cookie |

The cookie is `rota_session`: `HttpOnly`, `SameSite=Strict`, `Path=/`, and
`Secure` exactly when the request that earned it arrived over TLS — marking
it `Secure` on a plain `http` server would mean the browser never sent it
back. Its value is 32 random bytes and never appears in a response body.

Sessions live in memory and **die with the server**. That is a decision, not
a gap: rota has no database, the alternative is a file of live credentials
on disk, and a server that restarts has usually just been upgraded or
reconfigured. Expiry is absolute, `auth.session_ttl` from the moment of
signing in, and expired rows are dropped as they are passed rather than by a
sweeper nobody is paying for.

A sign-in that fails answers one sentence — *that name and password do not go
together* — whether the name is unknown or the password is wrong, and costs
the same PBKDF2 derivation either way: an unknown name is checked against a
decoy at the same cost, so the time an answer takes cannot be read as "that
name exists". Failures go through the same per-address block as bad tokens:
ten within an hour and that address gets `429` for an hour, the right
password included, because the alternative is an unlimited password oracle.

**Cross-site.** A request that changes something and is authorized by a
cookie must carry an `Origin` — or, failing that, a `Referer` — whose host is
this server's own, or it is `403` with *a request from another site cannot
use this session*. `SameSite=Strict` already stops the cases browsers agree
on; this is the second lock, and it costs nothing because a browser puts
`Origin` on every request that is not a plain navigation. A WebSocket
upgrade authorized by a cookie is held to the same rule: any page on the
internet may open one, and the browser would attach the cookie. Requests
authorized by a bearer token are exempt — nothing attaches one to a request
but the code that meant to make it — and so is everything on the control
socket, which no page can open.

#### Invite links

| Method | Path | |
|---|---|---|
| `POST` | `/v1/invites` | (`control`) `{"ttl":"10m"}` → `{"url","expires"}`; ten minutes by default, a day at most |
| `GET` | `/invite/{code}` | unauthenticated; spends the code, signs the visitor in as a watcher, redirects to `/terminal` where that group is on and to `/playground` otherwise |

A code is 32 random bytes and one use: spending it is taking it out of the
table, so two browsers racing the same link cannot both get in. The session
it makes is `watch`, named `invite-` and six characters of the spent code —
enough to tell one visit from another in the log, and not enough to be the
code. A link that has been used, has expired, or was invented answers `404`
as a plain page and counts as a guess, because guessing one is the only way
in that needs no password. The code itself is never logged.

`rota serve invite` is a client, not a server: it reads the same
configuration the server did to find the address, the TLS settings and a
control token, calls `POST /v1/invites` on whatever is listening there, and
prints the URL. With no control token configured it says so and stops.

#### Health

`GET /v1/health` answers `{"ok":true}` to anybody, with no rate limit, and
says nothing else — not even a version, because whoever can reach it has
proved nothing. It is its own route group so that a server with its page
switched off, which takes `GET /` with it, still has something a watchdog
can read.

#### The control socket

The rota daemon — a server holding a store's held sessions — also listens on
a unix socket, `<store>/terminals/ctl.sock`. It is the daemon's API for this
machine's own user: what a command on this machine talks to.

**Who reaches it.** The socket is `0600` in a directory that is `0700` — a
terminals directory somebody opened to others is closed again before the
socket is made, and one the daemon cannot close is refused — and a
connection from any user but the daemon's, as the kernel names it, is
closed before it is served. That is its whole authorization. Nothing on a
request is read to find out who is asking — no token, no cookie, no
`Origin`, and no header ever names anybody — and a wrong token there is not
a guess. The `Origin` rule is not applied there at all, whoever the
principal is: it protects a cookie from a page, and no page can open a unix
socket. Every request is the principal `local`, `"via":"local"`, and the
role table decides what it may do, as for anyone. The other way round, a
command asks the kernel who listens there before it sends a thing, and
refuses a socket another user listens on: *<path> is listened on by user N,
not by this one (M), so nothing was sent to it*.

**What it serves.** Every route that takes a principal — the API, the
WebSockets, and the terminals with their `send` — whatever `[routes]` says:
routes choose what a port opens, and this is not a port. A new terminal's
`env` and `remote_control`, a claude account's `args` of a terminal or a
run that ask for Remote Control themselves, and a change to an account's
`remote_control` setting are taken here alone, except that
`terminal.remote_control` lets a control principal on the port send a new
terminal's `remote_control` too, readied in the same way, and resume or move
a session started so. Beside those it
answers `GET /v1/health`, and `GET /v1/session` with
`{"name":"local","role":…,"via":"local"}`, so a client can ask whether it
may change anything before it tries. There is no page, asset or invite
landing, and no signing in or out: nothing that reaches a unix socket is a
browser. An invite made over the socket links to the `Host` the client
sent, which on a socket is whatever it wrote, so put the port's address in
its place before handing the link on.

**Inside a held session it only watches.** A caller is `local` with
`control`, unless it is running inside a held session — the agent in it, or
anything that agent started. Then it is `local` with `watch`: it may list,
describe and attach, every change is `403` *this caller may only watch;
nothing here can be changed from it*, its typing is refused in the same
words, and it never holds a keyboard. An attach it makes to the session it
runs in, or one that would close a loop, to a session that shows the one
it runs in already, is `409` (*[Attaching from a
terminal](#attaching-from-a-terminal)*). The daemon tells by what the
caller cannot say for itself: the kernel gives the pid at the other end of
the socket, and that process is inside a held session when it is the holder or
the CLI of any session whose lock is held, descends from one, up to 64
parents and pid 1, or is in a session one of them leads (`getsid`). So a
command the agent runs is inside, though Claude Code starts each in a
session of its own. The walk up the parents ends at one the caller cannot
read, which under a `/proc` mounted with `hidepid` is another user's, such
as root's `sshd` above an ssh login: holders and CLIs are the caller's own.
With no session held nothing is walked. A caller the daemon cannot place
is given `watch` as well. The watch-only rule is a guard against accidents,
not a wall: a process that leaves both its parent and its session, as a
daemon does by forking twice, escapes it.

**At the keyboard** `local` is a person, as a user signed in on the page is
(*[Roles, and the keyboard](#roles-and-the-keyboard)*): two clients of the
socket are one person on two devices, and with `[auth] local_user` — or a
single `[[users]]` entry that may control — it is that user's device. That
is why no user or token of a daemon may be called `local`: either would
read as the socket wherever a name is shown. A daemon's file with one is
refused by `serve start`, `install` and the daemon itself with
*`[[users]] "local"`: the name "local" is reserved for the control socket's
own principal; choose another*, and `rota serve passwd local` and `rota
serve token local` are refused in the same words. Foreground `rota serve`
has no control socket, and serves such a file as it always did.

**Only the daemon listens there.** The socket is opened by the process
holding the store's daemon claim, and by no other. Holding it, the daemon
removes whatever a daemon that crashed left at the path before it listens; a
server without the claim is refused and leaves the file alone, since it may
be a live daemon's. A path longer than a hundred bytes is refused by name,
since a unix socket's address cannot hold it. A held session's socket,
`<store>/terminals/<id>/sock`, is the longest, so `serve start`, `serve
install` and the daemon itself refuse a store with no room for it, though
`ctl.sock` would fit: *a held session's socket, <path>, is N bytes, longer
than the 100 a unix socket can have; a shorter ROTA_HOME fixes it*. Stopping
the daemon removes the socket — before it lets go of the claim, and only
while the file at the path is still that socket, so a daemon that took the
store over is never left without its own. It runs on Linux and macOS, as the
daemon does.

#### What is written down

One line each for a sign-in, a sign-out, an invite made, an invite used and
a refusal by role, with the name, the role and the address. Never a
password, a token, an invite code or a cookie value.

### One field per thing

A request field names what a caller wants, not the flag some vendor spells
it with. Where two CLIs mean the same thing, rota offers one field and each
argv builder does its own translating — the way `effort` has always sat
behind `--effort` and `--reasoning-effort`:

| field | what each CLI is actually given |
|---|---|
| `json_schema` | `--json-schema` inline for claude and grok; codex is handed a file and `--output-schema` |
| `system_prompt` | claude's `--system-prompt`, or under limits a file and `--system-prompt-file` (*[Safety](#safety)*); grok's `--system-prompt-override` |
| `fork_session` | `--fork-session`, or codex's `exec fork` subcommand |
| `ephemeral` | `--ephemeral`, or claude's `--no-session-persistence` |
| `continue` | `-c`, `--continue`, or codex's `resume --last` |
| `resume` | `--resume <id>`, codex's `resume <id>`, kimi's `-S <id>` |

A session id may also live in a sibling account of the same provider: the
transcript is copied into the target's home before the launch, so a
conversation continues where the quota ran out — on the next account.
Credentials never move with it. When the target's home holds it already and
another account's copy is newer and goes on from it, what was said there is
added to the target's own file, so a chat taken to another account and back
loses nothing; a copy that forked from the target's, taken on separately on
two accounts, leaves the target's as it is, and rota says where the rest was
said. What comes with a claude transcript is in *[Moving a
chat](#moving-a-chat)*.

A claude conversation that moves to an account in another organization can
lose its earlier thinking on the way. This is read from Claude Code
2.1.322's own code, not measured. Claude Code notes the organization a
conversation was written in, and the models its catalog marks as keeping
thinking to that organization — Sonnet 5.5, Haiku 5.5 and Fable 5.2 there,
not Opus 5.5 or anything older — cannot use thinking written in another.
When it sees the change, it says so: *"Claude's earlier thinking was written
while you were signed in to another organization, so Claude can't use it
now. It isn't deleted: resume this session signed in to that organization
to use it again. Claude's next responses may be slower and use more tokens
because it has to reread this session and generate new thinking."* It takes
the current organization from `oauthAccount.organizationUuid` in the home's
`.claude.json`, which is the account's own only while Remote Control is on
and otherwise names whoever last signed in to your own Claude Code; on a
token in the environment it reads `CLAUDE_CODE_ORGANIZATION_UUID` instead,
which rota does not pass on; and it shows the notice only while a switch it
reads from Anthropic is on. So a conversation can change organization
without that notice. By the same reading, a move between accounts of one
organization changes nothing.

A resume moves when the rotation picks the account — `rota run --resume <id>` or
`POST /v1/run` — or when it names another account than the one that wrote
it. To keep one where it was written, name that account: `rota run 2 "..."
--resume <id>`, or `POST /v1/accounts/2/run`. The account is the one `-v`
names after a run, in the very command it suggests, and the one a reply's
`account` carries. rota does not yet remember which account wrote a
conversation, nor keep a run's resume there by itself; a held session's
does (*[Moving a chat](#moving-a-chat)*).

`resume: "last"` means the most recent session on every provider — it used
to be codex's word and a literal session id to everyone else. On the command
line a bare `--resume` says the same thing; `--resume <id>` still names one.

Fields that are genuinely peculiar to one CLI keep that CLI's name and are
refused elsewhere, by name, rather than dropped silently. Two that look
alike stay apart on purpose: grok's `always_approve` overrides the
permission mode and is gated as dangerous, while codex's `approve_for_me`
answers inside its sandbox and is not. One name would mean one gate.

### One vocabulary for four CLIs

The four CLIs describe the same handful of happenings in four unrelated
event vocabularies. A client reading a rota stream learns one:

| | |
|---|---|
| `init` | first, before the CLI starts: which account, provider, model, effort and directory |
| `text` | the agent said something; with `blocks` when asked for — see below |
| `thinking` | it thought something |
| `text` / `thinking` with `delta` | one fragment of a piece still being written; only when partial messages were asked for — see below |
| `tool` / `tool_result` | it used a tool, with `tool`, `tool_id` and the tool's own `input` — the file a Read opened, the command a Bash ran — and what came back |
| `blocked` | a tool it wanted was refused, with `tool` and `reason` |
| `usage` | a limit or token reading went by; a token reading carries `usage` with `input_tokens`, `output_tokens`, `cache_read_input_tokens`, `cache_creation_input_tokens` |
| `input` | what became of a message sent into an open run: `state` is `accepted`, `answered` or `failed`, with its `id`, and `reason` when it failed |
| `interrupted` | an interrupt the CLI acknowledged, with its `id` |
| `idle` | every message sent so far has been answered; the run is waiting for more |
| `ping` | a heartbeat on a run that stays open, so a proxy and a client both go on believing it is there. It carries no `seq` — it is not something the run did — and appears on no other run |
| `done` / `error` | how the run ended, with the exit status, and the totals: `num_turns`, `cost_usd` and the provider's own `usage` |
| `other` | something rota recognises but has nothing general to say about |

Every event carries a `seq`, so a gap is visible. Nothing is dropped: an
event type rota has never seen still arrives, as `other`. Set
`include_events` (`--with raw` on the command line) to get the provider's own
event alongside rota's, in `raw`.

Token readings come when a provider gives them: codex at the end of each
turn, and claude at the end of each message when partial messages were asked
for — its `message_delta` is the one reading a claude run gives while it is
still going. Each is that message's own count, not a running total; the total
is on `done`. claude's limit reading (`rate_limit_event`) is a `usage` event
with no numbers.

`init` exists because the CLI's own opening event knows nothing about the
account, and a caller should not have to wait for a run to end to learn
which model it is paying for. The finished reply carries `model` and
`effort` for the same reason: an empty request field means the provider's
default, and only rota can say what that resolved to.

### Watching a run happen

`--stream` prints events as they arrive instead of one answer at the end, in
whichever form was asked for.

```sh
rota run 1 "..." --stream           # the prose, as it is written
rota --json run 1 "..." --stream    # one JSON object per line
```

Text mode prints what the agent said and nothing else. JSON mode is
newline-delimited: exactly one complete object per line, never a pretty-printed
document, so `while read line` and `jq -c` both work on it unchanged. They are
the same events `POST /v1/run` sends, so a caller can move between the two
transports without changing what reads them.

```json
{"type":"init","seq":1,"account":1,"provider":"claude","model":"claude-opus-5-5","effort":"high"}
{"type":"text","seq":4,"account":1,"provider":"claude","session_id":"91ebe527…","text":"ndjson works"}
{"type":"done","exit_code":0,"is_error":false,"account":1,"session_id":"91ebe527…","duration_ms":3436,"num_turns":1,"cost_usd":0.0159,"usage":{"input_tokens":10,"output_tokens":53,…}}
```

`--with raw` (`include_events` over HTTP) attaches the provider's own line to
each event, in `raw`, and in a buffered reply keeps every line the CLI
printed in `events` — for claude, whose buffered run prints one document,
that is the one document; the stream is where every line is. It is machine
output by nature, so it implies `--json`.

```sh
rota run 1 "..." --stream --with raw   # every event, with the provider's line in raw
rota run 1 "..." --with raw            # one document, with the whole event stream in events
```

rota speaks first, before the CLI has done anything, so a reader knows which
account is paying and which model and effort were resolved. Every event after
that carries its place in the stream, which is a reader's only way to notice a
gap. The last one says how it ended, whether that was an answer or a failure.

A `text` or `thinking` event arrives when that piece is complete — a
one-turn answer is one `text` event, near the end — so it is also the sign
that the piece has ended. `--with deltas` (`include_partial_messages` over HTTP)
asks for the fragments too, as the model writes them. In text mode they are
printed as they come, and the whole piece is not printed again. In JSON mode
each fragment is its own event, marked `"delta":true`, and the whole piece
still follows unmarked, so a reader that ignores deltas sees what it always
saw, and one that shows them skips the whole it has already shown in parts.
The first delta is when a piece started; the unmarked event is when it ended.

```sh
rota run 1 "..." --with deltas          # the prose, fragment by fragment; implies --stream
rota --json run 1 "..." --with deltas   # each fragment an event of its own
```

```json
{"type":"text","seq":4,"account":1,"provider":"claude","session_id":"91ebe527…","text":"ndjson ","delta":true}
{"type":"text","seq":5,"account":1,"provider":"claude","session_id":"91ebe527…","text":"works","delta":true}
{"type":"text","seq":6,"account":1,"provider":"claude","session_id":"91ebe527…","text":"ndjson works"}
```

Fragments belong to a stream, so `include_partial_messages` without `stream`
is refused before anything is spent, rather than the reply quietly becoming a
stream the caller did not ask for. The framing the CLI sends around fragments
— a message opening, a block starting or ending, a signature — is no event at
all: it says nothing a client could show that the whole piece does not.
claude and grok stream fragments; codex and kimi do not have the flag.

Without `--stream`, `--json` is still one indented document, as it always was.

### Talking to a running run

`--input` keeps the run open after its first answer: the CLI keeps its
standard input, and rota reads more messages from its own — one per line —
while the answers stream out. It is the same process and the same
conversation, so there is no resume and nothing to carry across. It implies
`--stream`, and not `--json`: text mode prints the answers and nothing else,
as it always does.

```sh
rota run 1 "start here" --input          # the prose, and more lines to send
rota --json run 1 "start here" --input   # the same, as events
echo "just this" | rota run 1 --input    # the first line is the prompt
```

A line beginning with `/` is a command rather than a message:

| | |
|---|---|
| `/interrupt` | stop the tool the agent is running |
| `/steer <text>` | interrupt, then send, so the message starts the next turn |
| `/close` | no more messages: the run finishes its turn and exits |

The end of stdin means `/close`. A line that starts with `{` is taken as
claude's own input vocabulary and written down the pipe as it is, for a
caller that would rather compose it than have rota compose it.

A run started this way prints an id on stderr, and carries it as `run_id` on
its opening event. `rota send` reaches it from another terminal, or from a
script, over a unix socket in `<store>/runs/<id>.sock`:

```sh
rota send 7f3c1a5d "also check the tests"      # one more message
rota send 7f3c1a5d "do this instead" --steer   # interrupt first
rota send 7f3c1a5d --interrupt                 # stop what it is doing
rota send 7f3c1a5d --close                     # let it finish
```

It prints `accepted <id>`, `interrupted <id>` or `closed`, and with `--json`
the reply as it came. With no run of that id, `rota send` types into a held
session of that id or name instead — see *Sending into a held session*. The
answer itself comes out where the run is printing, not where the send was
typed. A run whose socket could not be opened — a directory that will not
take one, a path too long for the platform's limit — says so when it starts
and goes on running; only sending into it from elsewhere is lost.

Three event types say what became of each message, so a client never has to
guess: `input` with `state` `accepted`, `answered` or `failed`;
`interrupted`, carrying the interrupt's own id; and `idle`, when everything
sent has been answered.

```json
{"type":"init","seq":1,"account":1,"provider":"claude","run_id":"7f3c1a5d2e4b9c10"}
{"type":"input","seq":5,"account":1,"provider":"claude","id":"a41f9c0d","state":"accepted"}
{"type":"text","seq":8,"account":1,"provider":"claude","text":"…"}
{"type":"input","seq":9,"account":1,"provider":"claude","id":"a41f9c0d","state":"answered"}
{"type":"idle","seq":10,"account":1,"provider":"claude"}
```

`accepted` and `answered` are two facts, not one said twice. A message sent
mid-turn is folded in at the agent's next tool boundary and never echoed
back, so the only thing the CLI says about it is `queued_turn_count` on each
result: how many messages it has taken but not yet made turns of. At a result
carrying zero, everything accepted before it has been answered; at a result
carrying N, the last N are still waiting. That count is what `answered` is
derived from, and it has one honest limit: a message written in the same
instant claude prints a result can be reported answered one turn early. It is
never lost, and never reported answered twice.

Only Claude Code has a streaming input today. Every other CLI refuses
`--input` by name, before the run costs anything.

The same run is reachable over HTTP. `{"input": true}` on `POST /v1/run` or
`POST /v1/accounts/{id}/run` starts it and streams it, in SSE or NDJSON as
usual. It needs `"stream": true`, and is refused by name without it. The
opening event carries `run_id`, and that id is how everything below reaches
the run while it runs:

| | |
|---|---|
| `POST /v1/runs/{id}/messages` | `{"text":"…","steer":false}` → `202 {"id":"a41f9c0d","state":"accepted"}` |
| `POST /v1/runs/{id}/interrupt` | → `202 {"id":"6b2e…"}`, the id the acknowledgement will carry |
| `POST /v1/runs/{id}/close` | → `200 {"ok":true}`, and again the same if said twice |
| `GET /v1/runs/{id}/events?since=N` | the stream again, from the event after N |
| `GET /v1/runs/{id}` | `{"id","account","provider","session_id","state","pending","attached","since","events"}` |
| `GET /v1/runs` | `{"runs":[…]}`, the same shape: what is open now, and what has just ended |

`state` is `running`, `idle` — everything sent has been answered — or `ended`.
An id nobody knows is `404`; a run that has ended is `409`, whether the
request was a message or an interrupt; more than a hundred messages waiting
for an answer is `409` too, and a message with no text, or one over 64 KB, is
`400`.

```sh
curl -N -H "authorization: Bearer $T" -H "accept: application/x-ndjson" \
  -X POST localhost:8787/v1/run -d '{"prompt":"start here","stream":true,"input":true}'

curl -H "authorization: Bearer $T" -X POST localhost:8787/v1/runs/7f3c1a5d/messages \
  -d '{"text":"also check the tests"}'
```

The connection is not the run. When a reader drops, the run keeps going for
`InputGrace` (one minute by default) and is then interrupted and closed, so
an agent is never left spending for nobody; a negative grace ends it with its
reader. Reattaching cancels that: `GET /v1/runs/{id}/events`
replays every kept event after `since` and then goes on live, and a browser's
own reconnect works the same way — SSE frames carry `id: <seq>`, and the
`Last-Event-ID` header is read as `since`. A run keeps its last `Replay`
events (1000 by default) and stays addressable for five minutes after it ends,
so a reader that comes back late gets the tail and the `done` rather than a
404. One reader at a time: a new one replaces the old, which is closed.

An idle stream gets `ping` every fifteen seconds — the comment line `: ping`
on SSE, `{"type":"ping"}` on NDJSON, with no `seq`, since it is not something
the run did. `InputTimeout` (one hour) is the hard cap on the whole run,
separate from `--timeout` because a conversation is expected to sit idle
between messages where a one-shot run is not.

The run slot is held for the life of the run, not the life of the request:
one open run is one of the `--max-concurrent` agents this server will run at
once, from the moment it starts to the moment it ends.

#### Over a WebSocket

The endpoints above are one run reached through many requests. A WebSocket is
the same run over one connection, carrying both directions: every event out,
and messages, interrupts and the close back in. Nothing about a run is
different for having been started this way — the endpoints reach it too, and a
client may use whichever suits it.

| | |
|---|---|
| `GET /v1/ws` | start a run on whichever account the rotation picks |
| `GET /v1/accounts/{id}/ws` | start one on that account |
| `GET /v1/runs/{id}/ws?since=N` | attach to a run already going, from the event after N |

On the two that start a run, the **first frame** is the request — the same
body `POST /v1/run` takes, with `"type":"start"` — and `input` and `stream`
are true whatever it says, because that is what a socket is. It is checked
exactly as the body is: an unknown field, a model that account may not use, a
CLI with no streaming input are all refused by name before anything is spent.
A refusal is one frame and then a close:

```json
{"error":"unknown field \"prompts\"","type":"error"}
```

Everything else out is an event, one frame each, carrying the same JSON the
NDJSON stream carries and no newline after it: the run's own events from
`init` to the terminal `done` or `error`, which is the last frame before the
close. Attaching replays what was missed from `since` and then goes on live,
as `/events` does; a socket replaces whatever was reading the run, HTTP or
otherwise.

What goes in, after the start, is one of four:

| | |
|---|---|
| `{"type":"message","text":"…","steer":false,"ref":"c1"}` | one more message, or a steer: interrupt first, so it starts the next turn |
| `{"type":"interrupt","ref":"c2"}` | stop the tool it is running |
| `{"type":"close","ref":"c3"}` | no more messages: it finishes its turn and exits |
| `{"type":"raw","line":{…},"ref":"c4"}` | one line in the CLI's own input vocabulary, written down the pipe as it is |

Each is answered with an ack, carrying the `ref` it was sent under — `ref` is
the client's own name for a frame, echoed back, and may be left out. A
message and an interrupt are acked with the id their events will carry; a
close and a raw line have none.

```json
{"type":"ack","ref":"c1","id":"a41f9c0d","state":"accepted"}
{"type":"ack","ref":"c2","error":"run 7f3c1a5d has ended"}
```

An ack is a convenience, not the answer: `input`, `interrupted` and `idle`
still arrive as events, so a client that ignores acks entirely loses nothing.

**The token.** A browser cannot put a header on a WebSocket, so the bearer
token may travel as a subprotocol instead: `Sec-WebSocket-Protocol: rota,
bearer.<token>`, of which the server echoes only `rota` back. An
`Authorization: Bearer` header works too, for a client that can set one. It
may not travel in the query string, and one sent there is ignored: a URL is
written to every access log on the way, and a token in a log is a token given
away. Either way it is checked before the upgrade — a wrong or missing token
is an ordinary `401`, with no connection taken over, and counts towards the
same brute-force block every other endpoint is behind.

**The close codes.** `1000` the run ended or the client said goodbye, `1001`
the server let this socket go — a peer that answered none of three heartbeats,
or a shutdown — `1002` the framing itself was wrong, `1007` a text frame that
was not UTF-8, `1008` a frame this server will not act on, including a start
it refused and anything that is not one JSON object, `1009` a message past the
1 MB cap, `1011` a start that failed for a reason that was this server's own.

The heartbeat is the protocol's own: a ping every fifteen seconds, and a peer
that has answered nothing for three of them is dropped and the run left with
nobody reading it — which starts the same grace period a dropped HTTP reader
does, so reconnecting to `/v1/runs/{id}/ws?since=<last seq>` picks it up where
it stopped. Messages are capped at 1 MB, fragmented frames are reassembled,
and a ping from the client is answered with its own payload.

```js
const ws = new WebSocket("ws://localhost:8787/v1/accounts/1/ws", ["rota", "bearer." + token]);
ws.onopen = () => ws.send(JSON.stringify({ type: "start", prompt: "start here" }));
ws.onmessage = e => console.log(JSON.parse(e.data));
// later
ws.send(JSON.stringify({ type: "message", text: "also check the tests", ref: "c1" }));
```

### Reading the answer

The reply is the answer as the CLI gave it. rota adds nothing to it and
reads nothing out of it unless asked: someone used to `claude -p` sees what
`claude -p` says. A reading is asked for by name, with `--with` on the
command line — a comma list, the flag repeated, or both — and with `"with"`
over HTTP; a name nobody knows is refused by name before anything is spent.
A reading that only exists as JSON implies `--json`; `deltas` implies
`--stream`; `hooks`, `subagents` and `suggestions` change only what the CLI
prints, so text mode stays text mode.

```sh
rota run 1 "..." --with blocks,ask          # both readings
rota run 1 "..." --with ask --with blocks   # the same
```

```json
{"prompt": "...", "with": ["blocks", "ask"]}
```

- **`blocks`** splits the answer at fences into prose and code, each with
  its language, so a client showing the two differently does not need a
  markdown parser. On the reply, and on every whole `text` event of a
  stream; never on a fragment.
- **`ask`** is there when the run ended by asking something: the question,
  and the options when they were written as a list — with `multiple` when
  that list was a task list. On the reply only.
- **`raw`**: the provider's own line on each streamed event, or every line
  it printed in a buffered reply, in `events`. The same as `include_events`.
- **`deltas`**: each fragment as the model writes it, marked `delta`, before
  the whole piece — see "Watching a run happen". The same as
  `include_partial_messages`; implies a stream.
- **`code`**: the fenced code alone, as `{lang, text}` in order.
- **`files`**: the paths the agent's tools named, `read` and `written`, in
  first-seen order. Read, Glob and Grep read; Edit, MultiEdit, Write and
  NotebookEdit write. What a Bash command touched is not seen.
- **`timing`**: `at` on every streamed event, milliseconds since `init`,
  and `timing` with `first_text_ms`, `first_tool_ms`, `total_ms`.
- **`quota`**: the account's usage windows after the run — one usage call,
  claude only; the store's reading is refreshed by it. While the provider has
  asked rota to wait, nothing is asked: the stored reading comes back, and a
  line on stderr (the server's log) says why.
- **`tools`**: a tally of tool calls by name, and `blocked` for the refused.
- **`stats`**: `events`, `by_type`, `fragments`, `bytes` read, `truncated`.
- **`argv`**: the command line rota ran, and `env_set` and `env_dropped`,
  the names of the variables set for it and kept from it — never values.
- **`plain`**: the answer with markdown flattened, for a place that will
  not render it.
- **`links`**: the URLs in the answer, in order, once each; not from code.
- **`account`**: `account_label`, `order` and `threshold`.
- **`hooks`**, **`subagents`**, **`suggestions`**: ask claude for its hook
  lifecycle, for what delegated subagents say (their events carry
  `subagent`, the call that delegated), and for a predicted follow-up. The
  same as `include_hook_events`, `forward_subagent_text` and
  `prompt_suggestions`.
- **`stderr`**: on a failed run with no answer, stderr copied into `result`,
  for a client that reads one field. The one reading that touches `result`.

On a stream, the readings that need the whole run — files, timing, tools,
stats, quota, account — ride on `done`. Files, tools, stats and timing are
made from the events the CLI prints, and a buffered claude run prints one
document with none in it; asking for them makes rota ask the CLI to stream
while the reply stays one document. The original text is always there
beside a reading, never replaced by it, except by `stderr` on request.

`ask` is inference over prose, and worth taking as a hint rather than a
contract. In an interactive session these arrive as real structures: a
permission prompt, a question with radio buttons, a text box. None of it
survives the headless interface — the tool that asks structured questions is
not even offered there — so the model asks in sentences like anyone else.
Options therefore come from a markdown list only: an inline "use foo, or
bar?" is reported as a question with no options, because splitting a
sentence on "or" invents choices nobody offered.

For the same reason a headless CLI never asks permission. It refuses and
tells the model, which is what `blocked` reports.

### What is running, and what could resume

The playground's **Running** section shows all of this in a page, and
`rota list --sessions` adds two sections: the vendor CLIs and editors open
right now, and the conversations `--resume` could pick up. Five per account by
default; `--all` for the rest. Over HTTP it is `GET /v1/accounts?sessions=1`,
with `&recent=0` for all of them. A third, **Held sessions**, follows them
whenever the store has a record of one — see below.

```
Running instances:
  ●  claude     #1 you@example.com  ~/src/api                    2m, session af7fda4d
  ●  GoLand     -                   ~/src/api                    pid 40803

Sessions:
  #3 you@example.com  codex   01a048be  -                        ~/src/api
  shared              claude  497f1383  rota run account resolution  ~/src/api
  ~/.claude holds 2648 conversations across 146 projects, shared by every
  account with no --config of its own.
```

On a terminal narrower than a section its rows stay one line each and are
cut to fit: the name and directory first (a directory keeps its end, the name
its start), each kept eight columns wide until the account has given way as
far, then the account, then the CLI or editor, and the session id last. A pipe
or a file gets every cell whole but a conversation's name, which is never more
than 44 columns anywhere. Either way a name or directory is measured in the
columns it takes on screen, two a character for Chinese, Japanese, Korean and
most emoji, so its row lines up, and a tab, a newline or any other control
character in one is shown as a space.

A claude conversation is shown by its own name, the one its resume picker
uses: Claude Code writes a title for a conversation as it learns what it is
about, rewriting it on every turn, and the newest one is what is shown. One
it never titled is shown by the prompt it opened with, first line only, and
a conversation that is neither titled nor asked anything shows a dash.
`--json` carries the whole name as `name`, untruncated. The name is read
from the two ends of the transcript and never from the middle — the last
quarter megabyte for the title, the first 64KB for the opening prompt —
because these files reach tens of megabytes and a listing reads one per row:
a title older than that window is a name not found rather than a listing
that reads a gigabyte. Only the conversations actually shown are opened, so
the count in the last line costs nothing. codex and grok record no such name
and show a dash.

Three things are being read, and they know different amounts:

- **What rota started** is the only source that knows *which account*. rota
  writes it down in `running.json` when a run begins. A run that hands the
  terminal over is replaced through `execve` and keeps its process id, so that
  entry goes on describing the CLI that took rota's place; a run that is killed
  never removes its own entry, so reading the file is what prunes the dead.
- **Editors** write a lock file naming the workspace they have open. rota reads
  the workspace, the process and the editor's name from it — never the
  authentication token those files also carry.
- **Everything else running** comes from the process list. A working directory
  takes `/proc` on Linux and, on macOS, one `lsof` for every process at once;
  where it cannot be read the instance is still listed, with a note saying
  what is missing.

Attribution is exact for codex, grok and kimi, which are always launched with
a private home of their own. A claude account without a `--config` runs in a
mirror of the person's `~/.claude` — its own directory, the same files — so
every such account still reads the same conversations: those are marked
`shared` and counted once, because they belong to no single account and
listing them per account would say the same work happened twice.

The shared home cuts the other way too: claude injects the identity stored
there into every session's context, so a model asked "what is my account
email" answers with the shared home's login, whatever token the run carries.
Billing always follows the token — verify with usage, not by asking the
model. `--stateless`, or an account with `--config`, gives the run a home of
its own and a truthful (empty) identity.

Each CLI files its conversations differently, and rota reads three of the four
layouts. Claude Code keeps one file per conversation under a folder named for
the project with the separators mangled; codex files them by date, under a
`rollout-` name; grok nests a folder per conversation inside a folder named for
the project, percent-encoded. None of those names is trusted for the directory
— every one of the three records the working directory inside the conversation
itself, and that is what is shown.

kimi keeps its conversations somewhere rota has not been able to confirm, so a
kimi account is reported as unlisted rather than as none. Inventing a layout
would mean showing the wrong conversations, which is worse than showing none
and saying so.

**Held sessions** — the ones `rota run --detach` hands to the store's daemon
— are listed from their records, which outlive the daemon and every holder,
so neither needs to be running. The section is there only when there is a
record, newest first: `●` for a session that is running and `○` for one that
has stopped, then its name, the account, the CLI, `running` or how it
stopped (`ended`, or `interrupted` when its holder went without its CLI
ending), its folder, and the start of its id, which `rota send` takes. A
running one's CLI is listed here alone, and left out of `Running
instances`, in text and in `--json`:

```
Held sessions:
  ● api  #2 you@example.com  claude  running      /home/me/src/api  0123abcd
  ○ old  #3 me@example.com   codex   interrupted  /home/me/src/old  4567ef01
```

A record that cannot be read is left out with one line under the rows, as
`Sessions:` says a directory it could not read — *note: 1 held session is
not listed, since its record cannot be read: 89abcdef01234567* — and
`--json` adds that line to `notes`. `GET /v1/terminals` lists it as
`broken`.

On a terminal narrower than a row, a held session's row is fitted the way
the sessions' are: it stays one line, and the name, which keeps its start,
and the folder, which keeps its end, are each cut to eight columns before
the account gives way as far; then the account, the CLI and how the session
is. The start of its id, which `rota send` takes, is never cut. A name or a
folder in Chinese, Japanese, Korean or emoji is measured in the columns it
takes, so its row lines up, and a pipe or a file gets every cell whole but
the name, which is never more than 44 columns anywhere.

A tab, a newline, an escape or any other control character in a name, a
label or a folder is shown as a space, here and in every line `rota run
--detach` and `rota send` say about a held session. `--json` carries them as
`"held"`, only when there are any, each as `GET /v1/terminals` describes a
session from its record, which is the shape `rota run --detach --json`
prints, with `exit` and `ended_at` once it has stopped and `resumable` for
a stopped claude session on a conversation that is known; its fields keep a
name as it was given.

### Where an account belongs

An account can be tied to one project, so several accounts can serve
several projects without being told which on every request:

```sh
rota set 2 --cwd ~/src/api --config ~/.rota/api-memory
```

`--cwd` is where its runs start when the request names no directory of its
own. `--config` is the account's own CLI configuration — its memory files,
skills and settings — and the private home its credentials are staged in.
Unset, codex, grok and kimi still get a private home of rota's own, and
Claude Code reads the person's own `~/.claude` through a mirror of it — the
same files, a daemon of its own — which is right until an account is meant
for one project. `--sessions shared|own|<dir>` says where a claude account's
conversations live within all this, and `--remote-control on|off` whether it
keeps a `.claude.json` of its own for Claude Code's Remote Control; see [One
Claude world, one daemon per account](#one-claude-world-one-daemon-per-account).

The two must not be the same directory: the config directory is where a
credential file is written, and a working directory is a repository someone
will commit. Both must be absolute — a relative path means a different place
depending on where the process was started. Nor may the config directory be
one of rota's own: another account's home is where that account's credential
is staged, and the store is where every refresh token is kept, so both `rota
set` and `PATCH` refuse them, links followed. A server given `--root` still
wins; an account cannot be pointed somewhere the server was told to stay
out of, and a `config_dir` outside every root is refused when it is set. A
`sessions` directory is judged by both rules and for the same reason: rota
creates folders there and links to them, so a caller who could name one
anywhere could have rota writing where the server was told not to.

### A terminal on the server

A terminal is an account's CLI running on a pseudo-terminal that lives in the
server: the interactive `claude` you would get from `rota run 1`, started
once, kept when the browser tab closes, and attachable by anyone the roles
allow. Several people may watch the same one; exactly one of them at a time
holds the keyboard.

It is not a general remote shell. What it runs is an account's CLI, launched
exactly as the handover launches it — the token refreshed or the long-lived
one used, the credential staged, the account's own Claude world mirrored —
with `TERM=xterm-256color` and `COLORTERM=truecolor` added and the request's
`args` appended verbatim. For a claude account whose remote control setting
is off, those `args` go behind Claude Code's own guard against Remote
Control, `{"disableRemoteControl":true}` in a private file named by
`--settings` at both their ends, as *[Remote Control](#remote-control)*
says. A plain login shell is available, and only if the file says so.

It runs on **Linux and macOS**. A pseudo-terminal is a Unix device; a server
asked for one anywhere else refuses to start, naming the platform, rather
than failing at the first terminal somebody opens.

**It is off.** Not "off in the sample file" — off in the defaults, which is
the one route group that is. Turning it on takes one line:

```toml
[routes]
terminal = true   # needs api and websocket
```

The `[terminal]` section then governs it: the login shell, whether a
control principal, a token or a sign-in, may start one with Remote
Control, how many terminals may run at once, how much scrollback is
kept, how long an unattended one lives, whether output is recorded, and
whether terminals offered from this machine are taken. Every key and its
default is in *[One file for the server](#one-file-for-the-server)*, and
in `docs/server.toml`; the ones that need more than a line of comment
are explained below.

**And it needs TLS off the loopback.** With `routes.terminal` on and a listen
address that is not `127.0.0.1` or `localhost`, `tls.cert` and `tls.key` are
required and the server refuses to start without them. The reason is the
sentence worth saying plainly: *a control sign-in on this port runs commands
on this machine, as the user the server runs as.* Everything else rota serves
answers questions about accounts and runs; this one is a shell prompt. A
sign-in that travels in clear text is a sign-in given away.

#### Roles, and the keyboard

The two roles mean here what they mean everywhere: **watch** may look at
anything and change nothing, **control** may do anything this server does. A
watcher may attach to a terminal and is sent every byte it prints — and its
own bytes never reach the CLI. That is enforced in the one function that
writes to the terminal, by the identity of the connection and the role behind
it, not by what the page chose to draw.

Among the people who may type, one holds the keyboard:

- A control principal attaching takes it if nobody has it. `?mode=watch` asks
  to look without taking it, which is how you read over somebody's shoulder.
- `{"type":"claim"}` takes it if it is free. If somebody has it, they get
  `claim_request` and may answer `grant` or `deny`.
- A claim nobody has answered for ten seconds may be repeated with
  `{"type":"claim","force":true}`, which takes it. Forcing earlier is refused
  with how long is left; forcing without having asked is refused too.
- `{"type":"release"}` frees it.
- When the holder's socket drops the keyboard stays theirs for five seconds,
  so a reconnect by the same person gets it back rather than finding somebody
  else typing. After that it is free.
- Every change is broadcast as `{"holder":"alice"|null,"type":"keyboard"}`.

Anything a non-holder sends inward — bytes, or a resize — is answered with
`{"message":"you are not holding the keyboard","type":"error"}` and changes
nothing at all.

A **held session** keeps those rules and adds five, which a terminal the
server runs itself does not have:

- **The keyboard follows the person.** One person attached from several
  devices types on whichever of them without asking: typing (or `claim`) on
  a connection whose person holds the keyboard elsewhere moves it there, and
  everyone is told. A person is a user signed in on the page or over SSH,
  by name; the
  control socket's principal, `local`, is the one `[[users]]` entry that may
  control when there is exactly one, the entry `[auth] local_user` names
  when there are more, and a person of its own when neither says. A bearer
  token or an invite is never a person, so its connections keep the claim
  flow. A connection that lost the keyboard to somebody else does not get it
  back by attaching again.
- **Only a fit resizes.** Attaching never resizes, and neither does typing.
  A `resize` without `"fit":true` is ignored, and said once per connection
  as `this session's size changes only when a viewer asks to fit it`; one
  with it is taken from whoever holds the keyboard, as ever, at most
  1000×1000, with a 0 meaning 80 columns or 24 rows, and everyone is told
  the new size once the session has taken it. A fit the holder has no room
  for, with 64 frames already waiting for its screen, is dropped and not
  answered — no `error` and no `resized` — and the session keeps its size:
  go by the last `resized` or `hello`, never by the size you asked for.
- **A viewer's terminal never answers twice.** What a connection sends first
  has its own terminal's answers taken out — to the colour, cursor and
  device queries it sees replayed, which the holder answered when the CLI
  asked — so a watcher's terminal answering is not a watcher typing, and a
  frame that held nothing else does nothing at all.
- **A send is not typed over.** While a `send` waits to be typed, it holds
  the session for its person: anybody else's typing is refused, said to
  each connection at most once every 2 seconds as `a send from <name> is
  waiting to be typed into this session; type once it is in`, so no
  half-typed line goes in ahead of it and is submitted by its Enter. While a
  send waits, only its sender's person may type, and nobody under a token's
  send; anyone at the keyboard may still press Esc or Ctrl-C once, a single
  key in a frame of its own, which stops the turn and leaves the send to be
  typed. A send whose asker went
  away still holds it until its holder answers, for at most 35 seconds.
- **Falling behind repaints.** A viewer that cannot keep up with the output
  is not closed with `1013`; see *Falling behind* below.

#### The routes

| | |
|---|---|
| `GET /v1/terminals` | every terminal, running and recently ended (watch) |
| `GET /v1/terminals/{id}` | one of them (watch) |
| `GET /v1/terminals/{id}/ws?since=N&mode=…` | attach (watch) |
| `POST /v1/terminals` | start one (control) |
| `DELETE /v1/terminals/{id}` | end one: a hangup, then a kill three seconds later, or five for a held session (control) |
| `POST /v1/terminals/{id}/messages` | type a message into a held session once it is ready, then Enter (control) |

```bash
curl -X POST localhost:8787/v1/terminals -H "Authorization: Bearer $ROTA_TOKEN" \
  -d '{"account":1,"args":["--resume","af7fda4d"],"cols":120,"rows":40,"label":"fintech"}'
```

`account` left out lets the rotation choose, as a run does. `kind:"shell"`
runs `$SHELL -l` (or `/bin/sh`) with the server's environment instead, and is
refused with a plain sentence unless `terminal.shell` is true. `cwd` is
resolved and confined by the same rule, and refused in the same words, as a
run's working directory.

`remote_control`, `true` or the name to give the session, starts an account's
CLI with Claude Code's Remote Control on. The name is handed to Claude Code in
the flag's own word, `--remote-control=<name>`, and from anybody, the control
socket included, a name that starts with `-`, holds a control, format or
line-break character (U+202E, a zero-width space or U+2028, say, and a
zero-width joiner, so an emoji sequence such as 🏳️‍🌈 is refused too), or is
longer than 64 characters is `400` *remote_control's name is at most 64
characters, does not start with -, and holds no control, format or line-break
character*. It is taken over the control socket, and from a control principal
on the port only where `terminal.remote_control` is true: it is off by
default, because it turns the account's remote control setting on first, which
decides whose claude.ai identity the account's Remote Control acts as. On, it
is readied exactly as over the socket, refused in the same words for what
could not work, and the audit log says who did it, `terminal remote control`
with the account and `by`, a line written for every terminal started with
`remote_control`, over the control socket too (`by=local`), and for every
resume or move that starts a session with Remote Control again, from the port
or the socket. A session started so is resumed and moved from the port as well
while `terminal.remote_control` is true (*[Resuming, moving and
forgetting](#resuming-moving-and-forgetting)*): rota's own flag among its
saved arguments, `--remote-control` or `--remote-control=<name>` in one word
and last, the only Remote Control there, is taken as its `remote_control`,
readied on the account it starts on and audited with the same line. Off, it is
`403` *remote_control is taken only over the control socket*, and such a
session is resumed or moved only from this machine. Either way `env`,
arguments that ask for Remote Control themselves, a `--settings` rota cannot
read and `--managed-settings` stay the socket's alone, and so does a change to
the account's setting with `PATCH /v1/accounts/{id}`.

The answer is the description, which is also what `GET` returns and what the
page's information panel is built from:

```json
{"account":{"id":1,"label":"you@example.com","provider":"claude"},"cols":120,"cwd":"/srv/work",
 "ended":false,"holder":"alice","id":"9a4c1e77b2d05f31","kind":"account","label":"fintech",
 "offset":20418,"recording":false,"rows":40,"started":"2026-09-21T10:11:12+05:00",
 "token_until":"2027-03-04T00:00:00Z","viewers":[{"name":"alice","role":"control","since":"2026-09-21T10:11:14+05:00"}]}
```

`token_until` is when the login inside will lapse — for a claude terminal on
the account's own stored login, when that login itself ends, if its end is
known, since Claude Code refreshes the token inside; for one on a
token, the long-lived token's date or the access token's expiry — so
somebody looking at a terminal that has been open all day can see it coming.
`offset` is how many bytes it has printed altogether, which is what `since`
is measured in.

A held session — one the rota daemon runs in a holder process of its own,
which outlives the daemon — adds `"held": true`; `state`, which is `live`,
`ended`, `interrupted` for a holder that went without recording an exit, or
`resuming` while it is started again or moved;
`attachable`; `pid`, the holder's; `title`, the one the CLI set, without
its spinner, which changes as the CLI works; `conversation`, the CLI's own
session id when it reports one; `status`, which is `running`, `needs_you`
while the CLI waits on a permission or a question, `quiet` after 30 seconds
with no output, or `stopped`; `waiting_for`, what the CLI's own registry
says it waits on its person for, a permission or a question, and `""` while
it waits for nothing and once it has stopped, carried only by a session the
daemon holds, never by one described from its record alone; and `name`, the
first there is of the label, the CLI's own name for the conversation, and
the folder — what its record calls it too, so `rota list --sessions` and
`rota send` use the same name, and the title never changes it. A held
session is never ended for being idle. `reachable` is whether the daemon's
link to its holder is up; `conversation_cwd` is the folder the conversation
is in, which for a worktree is not `cwd`; `resumable` is a stopped claude
session, ended or interrupted, whose conversation is known, as *Resuming,
moving and forgetting* says; and `ended_at` is when a stopped one stopped. A
held claude reports its conversation in its own `sessions/<pid>.json`, which
the holder believes only when its `procStart` is the CLI's own start in the
form Claude Code writes it on that system — the tick it started at on Linux,
its start in UTC on macOS — and its `pidDomain`, if it names one, is this
machine's pid space; any other file teaches the session nothing.

A daemon that starts takes up every holder still running on its store, as
if it had started it, and a viewer's offsets go on meaning the same bytes:
a restart looks like a brief reconnect. Each session's directory is judged
on its own, so one broken record hides nothing. A holder whose link fails is
listed `live` with `"reachable": false` and tried again at every sweep — its
lock, not a silent socket, says whether it is still there. A holder made by
a rota this one cannot attach to — or one whose record this rota cannot
read, while its lock says it is running — is listed `live` with
`"attachable": false` and `made_by`, the version that made it as far as its
record says, counts under `max_sessions`, and is never stopped but when
asked to: by a `DELETE`, or by `rota serve stop --all`. A held session
that has stopped is still listed once the five minutes an ended terminal
stays are over: from its record, for
`[terminal] keep_stopped` after it stopped — `ended` with its exit,
`interrupted` (exit `-1`) for a holder that went without recording one, a
reboot or a kill, or `broken` for a record that cannot be read. Nothing
restarts by itself. A session's `ended_at` is exact whenever its holder
recorded the ending, which it does however its CLI ends, and that recorded
ending always wins. An interrupted session's age, and its `ended_at`, are
measured from the moment the daemon saw its holder go, which is written into
its record, or with no daemon there from the last time its holder touched
it, which it does every minute: within a minute of when the holder went.
`ended_at` reads the same before and after the daemon stops keeping it. Once
`keep_stopped` has passed, the session's directory under
`<store>/terminals/` is deleted, and nothing else: never a worktree, and
never a directory whose lock is held. `max_sessions` counts every running
holder on the store, these ones included.

#### Resuming, moving and forgetting

A held claude session that has stopped can be started again under its own
id, its chat can be moved to another claude account, and a stopped one can
be forgotten, all by one route, the rota daemon's alone:

```json
{"resume": true, "cols": 120, "rows": 40, "env": ["PATH=…"]}
{"account": 13, "confirm": true, "cols": 120, "rows": 40, "env": ["PATH=…"]}
{"forget": true}
```

`PATCH /v1/terminals/{id}`, control, reads its body strictly: exactly one of
`resume`, `account` and `forget`, else `400` *a change to a terminal is one
of resume, account or forget*; `confirm` beside anything but `account` is
*confirm goes with account*, anything beside `forget` *forget takes nothing
else*, and a key it does not know is `400` too. `cols` and `rows` are the
size a stopped session starts again at, 120×40 when left out or 0, bounded
as a new terminal's; a live session that moves keeps its own. `env` is taken
as `POST`'s is, over the control socket alone and never empty. A resume or
a move answers `200` with the description, the same `id`; a forget answers
`200 {"ok":true}`. Every other answer is the error and, for a program to act
on, a `reason`:

| | |
|---|---|
| `404` | `no terminal <id>`; for a move, `no account 13`. `reason` `not_found` when the session was forgotten between the ask and the start: *session api was forgotten while the resume was asked for* |
| `400` | the body; a move to the account it is on, *session api is on account 13 already*; a folder that is gone, *the folder session api's conversation was in, /home/me/wt, is gone; rota run 12 --resume <id> resumes it from another*; and what a launch refuses in the arguments rebuilt for the account it lands on, as for `POST` (*[Remote Control](#remote-control)*), over the control socket: *--managed-settings is not one JSON object, so the session is not started*, and on an account whose remote control setting is off, *--managed-settings turns disableRemoteControl off above the guard that keeps Remote Control off in this session, so it is not started; turn the account's remote control setting on for a session with Remote Control* and *--settings that rota cannot read leaves no way to keep Remote Control off in this session, so it is not started; name a settings file rota can read, or give the settings inline* |
| `403` | `env` over TCP; arguments that ask for Remote Control, over TCP: *session api was started with Remote Control, which is taken up again only from this machine: the TUI, or rota run --attach*, except, where `terminal.remote_control` is true, rota's own `--remote-control` or `--remote-control=<name>`, one word, last and the only Remote Control in them, which is taken as the request's `remote_control`, readied and audited as on `POST`; and, as for `POST`, arguments over TCP that hold `--managed-settings`, *--managed-settings is taken only over the control socket: it is the policy tier, which ranks above everything else a session is given*, or a `--settings` rota cannot read, *--settings that rota cannot read is taken only over the control socket, since it could turn Remote Control on* |
| `409 running` | resume or forget of a session that is running, *session api is running; only a stopped session is resumed or forgotten*, or that started again meanwhile, *session api started again while the resume was asked for; stop it first* |
| `409 moving` | a resume, a move or a forget of a session already being resumed or moved, *session api is being resumed or moved already; wait for that to finish*, of a new one still starting, *session api is starting; wait for that to finish*, or of one being forgotten, *session api is being forgotten*; a live move of a session that ended or is being stopped as it was asked for, *session api ended while the move was asked for; ask again* and *session api is being stopped, so it is not moved*, or asked as the daemon stops, *this server is stopping; session api goes on running as it was, for the next rota daemon*; one that moved or changed conversation meanwhile, *session api moved to account 13 while the move was asked for; ask again* and *session api is on another conversation now; ask again*; and one a stop ended, *a stop by alice ended the resume; the session is stopped* |
| `409 conversation` | a shell, *a shell has no conversation to resume*; another CLI, *only a Claude Code session resumes: rota knows its conversation from Claude Code's own registry*; a conversation rota never learned, *rota never learned which conversation session api was in; rota run 12 --resume <id> resumes one by its id*; one that is no session id, *session api's conversation, "…", is not a Claude Code session id, so rota does not hand it to --resume*; one started `--cloud`, `--remote` or `--teleport`, *session api was started with --cloud, --remote or --teleport, so its conversation is not on this machine to resume*; and a conversation another live or starting session is on, *session docs is on conversation c0ffee11; attach to it, or m moves it*, or one whose CLI is still shutting down after it ended, *session docs is ending on conversation c0ffee11; try again in a moment* |
| `409 provider` | a move to another kind of account, *session api is a claude session and account 3 is a codex account; no CLI can read another's conversation* |
| `409 confirm` | a move that costs something, asked without `"confirm":true` — see below |
| `409 not_held` | a server that runs its terminals itself, *this server runs its terminals itself, so it holds no session to resume, move or forget; the rota daemon does that*, or a terminal that is not a held session, *terminal 9a4c1e77b2d05f31 is not a held session; only a held session is resumed, moved or forgotten* |
| `409 foreign` | a session whose record this rota cannot read, *session api has a record this rota cannot read, so it can neither resume nor forget it; the rota that made it can*, or by its id alone, *session 9a4c1e77b2d05f31's record cannot be read, so this rota can neither resume nor forget it*, or one made by a rota it cannot speak to, *session api was made by rota 1.5.0, which this rota can neither resume nor forget; that version can*; and one whose record became unreadable once claimed, *session api's record cannot be read any more, so the resume is not made* |
| `409`, `502`, `503` | as `POST /v1/terminals` answers them: a busy or dead account, `max_sessions`, a holder that failed, a server that is stopping |
| `500` | for a resume or a stopped session's move, a transcript that could not be brought to the target, *the conversation c0ffee11 could not be copied to account 13*, or a store that cannot be opened, *the account store could not be opened*; the session is left as it was. A live session's copy comes after its CLI is hung up, so its failure is the `502`'s why, and the session is stopped |

**Resume** rebuilds the session's arguments rather than replaying them, and
starts it through the one path every held session takes, as *[Moving a
chat](#moving-a-chat)* says; a new holder takes the session's directory once
the old one's lock is free, and its output goes on from where the last life
got to, so offsets for one id never go back and a recording goes on. The
record is left as it was until then, so a resume that cannot start leaves
the session stopped and resumable. While it starts, the session is listed
with `state` `resuming`, `resumable` false and `status` `stopped`, and is
still `ended` with its last life's `exit` and `ended_at`; an attach is
refused `409` *terminal api is being resumed*, a send `409 moving` in the
same words, and a forget or another resume `409 moving`. A `DELETE`
meanwhile wins: the resume starts no CLI, or hangs up the one it started as
soon as it is ready, the session stays stopped, and the resume answers *a
stop by alice ended the resume; the session is stopped*.

**Forget** takes a stopped session's directory away under its lock, as
`[terminal] keep_stopped` does when it runs out, *session api is running;
only a stopped session is forgotten* otherwise. Its recording and its
conversation stay, and nothing else is touched.

**Move** asks first when it costs something. The answer is then

```json
{"error": "Move api to #13 home@example.com? Its CLI is stopped and starts again there on the same conversation; whatever it is doing in this turn is lost. rota cannot tell whether #13 home@example.com is in the same organization: Claude Code keeps …",
 "reason": "confirm", "warnings": ["turn", "organization_unknown"]}
```

and the move is made by sending the same body again with `"confirm":true`.
The sentence is the person's to read, its pieces joined by spaces: *Move api
to #13 home@example.com?*; for a live session *Its CLI is stopped and starts
again there on the same conversation; whatever it is doing in this turn is
lost.*; for accounts in two organizations *#13 home@example.com is in
another organization:* and for an organization rota does not know of either
account *rota cannot tell whether #13 home@example.com is in the same
organization:*, each followed by *Claude Code keeps Claude's earlier
thinking to the organization it was written in with Sonnet 5.5, Haiku 5.5
and Fable 5.2, not with Opus 5.5, so with those models that thinking is not
used there, and Claude Code says the next responses may be slower and use
more tokens.* The `warnings` are the codes `turn`, `organization` and
`organization_unknown`. A stopped session moving between two accounts of
one known organization needs no confirm.

A live session's move is made in place: the CLI is hung up, the session
stays listed, `resuming` and not `ended`, and every viewer stays attached.
Typing into it meanwhile, a resize or a send is refused, *session api is
moving to #13 home@example.com; typing goes on once it has* (`409 moving`
for a send), and a send asked of the old CLI as it was swapped goes into
neither, *session api moved to another account as the send was asked for;
send it again*, `409 moving` too. Then a holder on the target takes the same
id, its output going on from the same offset at the same size, and every
viewer is sent `moved`, then repainted. The `PATCH` waits for it, and one
that does not end in about 45 seconds answers `504` *the move is still under
way; the session list shows how it ends*. A move whose target cannot start
leaves the session stopped and resumable where it was, `502` *session api
was stopped, but could not be started on #13 home@example.com: …; r resumes
it where it was*, such as *its CLI did not let go of the session in time*; a
stop meanwhile wins, *a stop by alice ended the move; the session is
stopped*; and a daemon that begins to stop meanwhile answers `503` *this
server is stopping; session api was stopped for its move to #13
home@example.com and is not started there; r resumes it where it was*; one
that stops as the target starts, *this server is stopping; session api was
stopped as it started on #13 home@example.com; r resumes it there*; or, once
the target started, *this server is stopping; session api moved and goes on
running, for the next rota daemon*.

**A new terminal on a conversation.** `POST /v1/terminals` takes
`"resume":"<conversation id>"`, a Claude Code session id, the field `POST
/v1/run` has: the conversation's transcript is brought to the account's home
first, and `--resume <id>` goes first among the arguments, after the guard
against Remote Control on an account whose setting is off. With no
`account`, it goes to a claude account whose own home holds a copy of it,
the newest copy first, that can take it now — under its limit, not out of
credit, not running already and launchable — and otherwise to the rotation's
first claude account that can; the description says which. It is refused
`400` for a shell, *a shell has no conversation to resume*, for another
CLI's account, *resume names a Claude Code conversation; a codex account
resumes with its own CLI's arguments*, for an id that is none, *resume is a
Claude Code session id, and "…" is not one*, and beside arguments that pick
a conversation themselves, *resume picks the conversation; its arguments may
not pick another (--continue)*, naming the flag. A conversation another live
or starting session is on is `409 conversation`, *session docs is on
conversation c0ffee11; attach to it, or m moves it*, and a resume with no
account no claude account can take is `409` *no claude account can resume
conversation c0ffee11 now: each is spent, out of credit, running already or
needs signing in again; name one with account*.

**`resumable`** is true for a stopped session — ended or interrupted — of a
claude account, on a conversation its record knows, which its arguments did
not run elsewhere (`--cloud`, `--remote`, `--teleport`). Only an
interrupted one leads with it: the TUI's `⏎` resumes it, while an ended one
offers `r`. A reader that took `resumable` to mean interrupted is now told
true for ended sessions too.

#### Moving a chat

A chat moves within one kind of CLI, and in this version only a claude one
does: across providers a move is refused by name, `409 provider`, since no
CLI can read another's conversation. `sessions.CopyForResume` brings the
conversation's transcript to the target account's home when that home does
not hold it, whatever its `--sessions` mode, and the session starts again
there from the folder the registry reported its conversation in,
`conversation_cwd`, else `cwd`, so a worktree session resumes where its
conversation lives; a folder that is gone is refused, naming it, and
`rota run <account> --resume <id>` resumes it from another. A grok
conversation's folder is copied whole.

Claude Code keeps files beside a claude transcript, in a folder named for
the conversation: its subagents' transcripts and the tool results it stored.
When rota copies, extends or finishes a claude transcript on the account
resuming it, or finds that account's own transcript already the newest, it
brings that folder too. It adds the files the account lacks, and finishes a
file the account holds the start of, a log to its last complete line, taking
each from the copy it used, or from another holding the same conversation or
a start of it, never from a fork. It never follows a link, and reads and
writes nothing outside the two folders. One resume brings at most 5,000
files or 1 GiB, and a later resume brings the files past that; a file larger
than one resume brings, or one that can never be read, is left out. What it
leaves is said through the store's warnings: *conversation <id> came to
<account> without 2 of the files kept beside it: …*, each with why, such as
*subagents/agent-1.jsonl changed while it was copied*; *conversation <id>
came to <account> without 1 of the files kept beside it, each larger than
one resume brings; they are left out*; and *conversation <id> came to
<account> without 40 more of the files kept beside it, past what one resume
brings; a later resume brings them*. The transcript's copy never fails
because of them. This is a change in what the SDK's `sessions.CopyForResume`
does, with the same signature.

The session keeps its id, its name and its arguments as they were stored,
but they are never replayed as they are. They are rebuilt: `--resume` and
the conversation first, then the flags the person gave that Claude Code's
own tables know, each with its value, in their order, every `--settings`
among them as the record has it. Left out are the positionals and every word
after `--`, so a prompt never runs its task again; `-p` and `--print`; a
`--worktree` or `-w`, which the conversation's folder decides; what picked,
continued or forked the old conversation, `--resume`, `-r`, `--continue`,
`-c`, `--session-id`, `--fork-session`, `--from-pr` and `--teleport`; what
would end the resumed terminal at once or start other work; and a flag rota
does not know, with the word after it. Remote Control is decided again for
the account the session lands on, by the rule every launch follows (*[Remote
Control](#remote-control)*): over TCP arguments that ask for it are refused,
over the control socket the account is readied, and an account whose
setting is off gets the guard, never one carried over from the old launch.

A live session keeps its viewers, its size and its id; what its CLI was
doing in that turn is lost, which is why a live move asks first. A move to
an account of another organization, or one rota cannot tell, costs Claude's
earlier thinking with some models, and asks too: *[One field per
thing](#one-field-per-thing)* says what Claude Code does. A move that
cannot start on the target leaves the session stopped and resumable where it
was, and the viewers are given its exit; `r` resumes it there.

A conversation runs in one session at a time: a resume, a move and a new
terminal on a conversation a live or starting held session is on are each
refused, *session docs is on conversation c0ffee11; attach to it, or m moves
it*, and while a session that has ended still lets go of it, its CLI
shutting down, *session docs is ending on conversation c0ffee11; try again
in a moment*. A new terminal is on a conversation when `resume` names it,
or when a claude account's arguments name it by its id, `--resume <id>`,
`-r <id>`, `--resume=<id>` or `--session-id <id>`, as `rota run --detach --
--resume <id>` hands them; arguments that pick one without naming it,
`--continue` or `-c`, cannot be known before the CLI says which, so they
are not refused. `--fork-session` writes a new conversation and leaves the
one it resumes alone: a fork is on the conversation its own `--session-id
<id>` names, the new one, and with none on no conversation known. Arguments
that name two different conversations, `--resume <id> --resume <other>` or
`--resume <id> --session-id <other>` without a fork, are refused `400`
before anything starts, *the arguments name two conversations, c0ffee11 and
0b5c7f1e; give one*; the same id twice is one.
`rota run --resume <id> --fork` is how to fork one. A terminal on a codex,
grok or kimi account (any provider's but claude's) is on no conversation
whatever its arguments say: named by `account`, it claims none and is not
refused for arguments that name two, and left to the rotation, it lets go of
the one they name as soon as the rotation lands on such an account when this
server runs it, and once it is listed when it is a held session. A resume
need not name an account to stay where it is: a stopped session's resume is
on the account it ran on, and a conversation's on the account whose home
holds it while that account can take it. A newer copy on another account is
brought over an older one, as *[One field per thing](#one-field-per-thing)*
says, for a resume, a move and `rota run --resume` alike.

#### The socket

One connection carries both directions, and the framing is what tells the two
kinds of traffic apart: **binary frames are the terminal's bytes**, text
frames are documents. The token travels as it does on every other socket here
— `Sec-WebSocket-Protocol: rota, bearer.<token>`, an `Authorization` header,
or, for a page whose person has signed in, the session cookie, which is held
to the same Origin rule.

Out:

| | |
|---|---|
| *binary* | output: write it to the terminal emulator as it arrives |
| `hello{id,kind,cols,rows,offset,holder,you:{name,role,conn},viewers}` | the first frame, always; `repaint:true` on a held session attached without `since`, whose first binary frame is then its current screen, standing for `offset`; a held session's also has `holder_conn` |
| `keyboard{holder}` | who holds it now, `null` for nobody; a held session's also has `holder_conn`, the `conn` of the connection holding it, since one person may be attached from several devices |
| `repaint{offset,cols,rows}` | a held session's viewer that fell behind, or any viewer of a held session when its holder's screen comes back: the next binary frame is the screen at that size, standing for `offset`, and output goes on from there |
| `claim_request{by,id}` | somebody is asking the holder for it |
| `resized{cols,rows}` | the terminal is a different size now; a held session's fit that was dropped is not answered at all (*Only a fit resizes*, above) |
| `viewers{list}` | who is attached: name, role and since — never an address |
| `gap{from,to,bytes}` | bytes you will never be sent: `since` was older than the scrollback (`from` to `to`, before any output), or, mid-stream, `bytes` of output that never reached this server — a shared terminal's queue that overflowed, or a held session's holder that printed past what its link carried; the offsets go on from `to`. A held session's viewer that is behind is not sent a mid-stream one, since its repaint goes on from past it; one repainted without a screen is sent one after the reset, for the scrollback it is not replayed |
| `exit{code}` | the CLI ended |
| `moved{account:{id,label,provider}}` | a held session moved to another account in place, its CLI started again there; a repaint follows, and the output goes on from the same offset |
| `state{status,waiting_for,title,name}` | a held session's state, sent to each viewer after its `hello` and before any output, and to everyone attached again whenever any of it changes: `status` (`running`, `needs_you` or `quiet`), `waiting_for`, `title` and `name`, the same as its description says them; a session that goes quiet is told so within ten seconds of its going quiet. A session that has stopped says so with `exit` instead, and a terminal that is not held sends none |
| `error{message}` | a frame that was read and will not be acted on |
| `pong` | the answer to `ping` |

In:

| | |
|---|---|
| *binary* | input: the bytes of somebody typing, control characters and all |
| `resize{cols,rows,fit?}` | holder only; on a held session only with `"fit":true` |
| `claim{force?}` / `release` | ask for the keyboard, or let it go |
| `grant{to}` / `deny{to}` | the holder answering a `claim_request`, by its `id` |
| `ping` | the one thing a watcher may send |

Which role each of those takes is one table in the server beside the table of
routes, so "who may do this?" is still read in one screen.

**Replay.** `hello.offset` is the absolute offset of the first byte you will
be sent; add the length of every binary frame to it and you have the number
to reconnect with. `?since=N` gives you everything from there; saying nothing
gives you the whole scrollback, which is what a page opening a terminal for
the first time wants. If `N` is older than `scrollback_bytes`, a `gap` frame
comes first and says exactly which bytes were lost. A `gap` can also come in
the middle of the output, for bytes this server itself never received; the
next binary frame then starts at its `to`.

**Falling behind.** Each connection has a bounded queue and the terminal
never waits for one: a reader that stops reading is closed with `1013` and
reattaches with `since`. One slow watcher cannot stall the CLI or anybody
else watching it. A held session's viewer is not closed for its output:
the output it fell behind on is thrown away, and once it has caught up
with what was queued it is sent `repaint{offset,cols,rows}`, the screen as
it is now as the next binary frame, and the output after `offset`. The
screen is asked for twice; a holder with none to give gets the viewer a
reset (`ESC c`) as that frame, a `gap` for the scrollback before the last
64 KiB, and those 64 KiB. A holder has none while its screen is further
behind its CLI than it can draw in a moment at the size it is taking, and
none while its screen is retired: when the CLI prints a whole
`scrollback_bytes` beyond what the screen has drawn, as one burst of output
can, when the session is, or is made, larger than 200,000 cells, as 500×401
is, or when the screen fails. Meanwhile `hello` has no `repaint`, every
viewer is replayed the scrollback instead, and a cursor-position query is
answered with the top left corner; the holder's log says which of the three
it was. A screen that failed is retired for the rest of the session. Any
other is kept again on its own once the session is within 200,000 cells and
the CLI has printed nothing for a second, and the log says so. The fresh
screen starts on the last of the scrollback: no further back than the
session last changed size, which a fit to the size it has does not do, nor
than it can draw in a moment, 32 KiB at 80×24 and less on a larger screen.
There it starts just past the last switch to or from the alternate screen,
or else where the size changed, or else at the first escape sequence, or
else just past the end of a string, or else at the start of a line; it
does not start inside a string the CLI has not finished, nor before the
CLI has printed anything since the size changed. The holder does not ask
the CLI to draw again, so a CLI that redraws itself when it is resized, as
a full-screen one does, is all there after a fit back, and one that does
not shows only what it printed since. Otherwise the fresh screen shows
what a replayed viewer sees, or the end of it, and what the CLI drew
before that is lost to it. When the screen is kept again, every viewer
then attached is repainted from it, as one that fell behind is, so one
attached meanwhile leaves its replay, and the `hello` of the next attach
has the fresh screen too; a holder from an older rota does not say when
its screen comes back, so its viewers get it at their next `repaint`. What
a held session's viewer is replayed — on attaching, or after a repaint —
comes in frames of at most 64 KiB, each with its own write deadline, and
one viewer is repainted at most four times a second. Documents still
arrive, and the ones that came while it was behind arrive after the
repaint; a viewer owed more documents than it has room for (64 waiting to
be written, or 1024 waiting for its repaint) is closed with `1013` after
all, since a repaint does not say them again.

```js
const ws = new WebSocket(`wss://host/v1/terminals/${id}/ws`);
ws.binaryType = "arraybuffer";
ws.onmessage = e => {
  if (typeof e.data === "string") return onDocument(JSON.parse(e.data));
  offset += e.data.byteLength;
  term.write(new Uint8Array(e.data));
};
term.onData(d => ws.send(d));                       // binary: what was typed
term.onResize(({cols, rows}) => ws.send(JSON.stringify({type:"resize", cols, rows})));
```

#### The terminal page

`GET /terminal` is where a terminal is watched and typed at. It is in the
`terminal` group, not the playground's: a server that holds terminals and
serves no playground has this page, and a server with no terminals does not
have it at all. It is the same origin and the same sign-in as the playground
— one cookie, one bearer token in that tab's storage — and each page carries
a link to the other, shown only where the other one is being served. Both
pages draw their muted text, rules, accent, warning, error and success
colours, light and dark, as the TUI does, and a test holds them to it; their
backgrounds, text and panels are their own.

Three regions side by side — the list, the terminal, and what is true about
it — with a dock under the terminal for whoever may type into it. On a
screen 1040 pixels wide or narrower the page is one column, and it shows the
list or the open terminal with its information, never both stacked:
choosing a row opens it, and **← Sessions** at the start of its strip goes
back.

**The list**, on the left: every terminal this server holds, in two groups.
*Live* comes first, newest started first; *Stopped* after, the one that
stopped last first; two that tie go by id. The order is the page's own,
never the order the server happened to list them in, and within its group a
change of status never moves a row, so a poll does not put another row under
a finger. Each row is four lines: its name, with its status as a chip —
*running*, *needs you* or *quiet*, a held session that has stopped in the
words of the TUI's Sessions tab (*interrupted*, *broken*, or *ended* with
its exit, as *ended 0*, and *resuming* while it starts again), and *ended*
for a terminal that is not held; what it is about, the title its CLI set or
else its folder's last element, or, for a shared terminal, *shared from a
local terminal*; what it runs on, the account and the credential it
launches on — *login*, *long token* or *API key* — or *a plain shell*; and
who holds its keyboard and how many are watching, or, once it has stopped,
how it ended, a held session in the Sessions tab's words again
(*interrupted: its holder went away*, *broken: its record cannot be read*
or *ended, exit 0*), and, where that is known, how long ago. The Live
heading counts its rows and the ones that need you,
*Live · 3 · 1 needs you*, and the tab's title counts the ones that need
you, *(1) rota terminal*, so a session waiting on its person shows in a tab
that is not in front. *Stopped · N* folds its rows
away and back again, which this device remembers; a stopped session that is
open keeps its group unfolded. The list is refreshed when a terminal is
started or stopped, when a frame about the open terminal arrives, and
otherwise every ten seconds while somebody is looking at it. While the page
is shown it also follows `GET /v1/events`, its credential in a header and
never in the address, and refreshes the list half a second after a
`session.*` or `viewer.*` event, once for all that arrive in that time — a
session starting, ending, wanting its person, going quiet, or gaining or
losing a viewer — and once more as a stream that dropped, or was answered
with any other error, a `5xx` among them, opens again, after 1, 2, 4, 8 and
then every 15 seconds. A hidden page holds no stream, so that tabs left open
do not take the browser's few connections to the server, and asks for the
list every 30 seconds instead, which keeps the count in its title true;
shown again, it opens the stream and asks for the list once.

A `401`, `403` or `429` to any of the page's reads — the list, a session's
description or the stream — refuses the credential, and the page signs
itself out as the server already has: it forgets a token, shows the
sign-in, and stops every poll, retry, socket and stream, until another
sign-in. Each try with a refused token counts against this address, and
once the address is blocked nobody behind it can sign in with a password
either, so a token taken out of `[[tokens]]`, the daemon restarted, is asked
with at most three times, once each: an upgrade, the event stream and a
read. A sign-in the restarted daemon
has forgotten ends at the sign-in the same way, rather than at an empty
list. A refusal is held against the sign-in its request was sent in, so
one that answers after a sign-out and another sign-in leaves the new
sign-in alone, a cookie's as much as a token's, and a cookie refused before
is not taken for the next one. A browser is shown a refused upgrade only
as a socket that closed, so a socket that closes before its `hello` asks
for the list once before it is tried again. A server, or a proxy in front
of it, that answers the stream `404` or `405`, or a success that is not an
event stream, is not asked again while the page is open.

**A link to a session.** The open terminal is in the address, as
`/terminal#<id>`, so the address is a link to it; choosing another replaces
the address rather than adding to the browser's history. A link opens its
terminal as the page starts, after a sign-in where one is needed, and so
does a `#` changed in a tab already open. A `#` that is not sixteen
lowercase hex characters, the shape of an id, is opened only if the server
lists it, after the page has asked for the list once more; otherwise the
list says *that link names no session here* above everything else, and
what the link said is never asked for and never shown.

**New terminal**, at the top of the list for a control principal: the
account, each listed by its id, its name and its provider, or the
rotation's choice; a **Name**, which is how the session is listed and what
`rota send <name>` finds it by; arguments, split the way a shell splits
them, as far as quoting goes, with nothing expanded; a folder, with the note
that the session starts with the environment of the rota serving the page,
not the shell of whoever is looking at it; **Worktree**; and a plain shell
where `terminal.shell` allowed one. A worktree is Claude Code's, so it is
offered only for a claude account chosen by id and never with a plain
shell: it adds `--worktree` to the arguments unless they ask for one already,
as `-w`, `--worktree` or `--worktree=…`, and its note says that Claude Code
makes a git worktree for the session, in which the files git ignores, such
as `.env`, are not. **Remote Control** is shown where the TUI's New shows
it, for a claude account chosen by id or the rotation's choice, and never
for another provider or a plain shell. Where `terminal.remote_control` is
true it is a switch, *Claude Code's Remote Control, so the session can be
driven from claude.ai; the account's remote control setting is turned on
first.*, and turned on it offers a name for the session in Remote Control:
New sends `"remote_control":true`, or the name. Where it is not, the server
takes Remote Control over the control socket alone, so the switch is off
and cannot be turned on, and its line says where it is started instead and
how to start it here: *Remote Control starts only from this machine: rota
run 1 --detach --remote-control, or n in rota's Sessions tab. To start it
here, set remote_control = true under [terminal] in server.toml.*, with the
chosen account's id, or none for the rotation's choice; then nothing about
Remote Control is sent from the page. New sends no size, so a terminal
starts at 80×24 until it is fitted. What is typed into New stays while it
is open, through every redraw and every poll.

**The terminal**, in the middle, with one strip above it: whether the socket
is *connecting*, *live*, *reconnecting in Ns* or *ended, code N*
(*ended, exit N* for a held session), or *stopped* for a session the page
does not attach to; and the keyboard, which
has exactly three states —

- you hold it, and may **Release** it;
- nobody holds it, and you may **Take the keyboard**;
- somebody else holds it, and you may **Ask for the keyboard**. That sends a
  `claim`; the page then counts down the same ten seconds the server counts,
  and offers **Force** when they are up and nobody has answered. Offering it
  sooner would be a lie: the server refuses it.

The holder's tab shows a request from anybody else as a prompt with **Grant**
and **Deny**, which are `grant{to}` and `deny{to}` under the asking
connection's own id. A watcher is shown none of this, only a *watching*
badge — and a key pressed by somebody who is not holding is not sent to be
refused: it goes nowhere, and the keyboard control flashes once.

**Its size.** A terminal that is not held is fitted to its container for
whoever holds the keyboard, which sends `resize` when the fitted size
changes; for everybody else, and for a shared terminal even for its holder,
it is set to the session's own `cols`×`rows` and scrolls inside the
container rather than lying about how wide the terminal on the server is.

A held session is never resized by the page on its own: it is one size for
everyone, and only drawn to suit each window. Its font is scaled to fit its
columns to the window's width, from 13 pixels down to 7, and whatever is
still wider or taller pans inside the screen. The strip shows the size, and
when the window has less room than that at 13 pixels it says *larger than
this window: drawn smaller*, or *larger than this window* where it is not
scaled, and offers **Actual size**, which draws it at 13 pixels and pans,
and **Scaled** to go back; this device remembers which. **Fit**, for whoever
may type, makes the session the size of this window at 13 pixels, for
everyone: it asks first when others are watching (*Make fintech 96×30 for
the 2 others watching it?*), takes the keyboard for this tab if this tab
does not hold it, and sends `resize` with `"fit":true`. It is greyed out
while somebody else holds the keyboard, and a window with no room for a
terminal says so and sends nothing. The page draws the size the session has
until `resized` says it has taken the new one, and follows a size anybody
makes as it is announced.

**The dock**, under the terminal, is for a phone, whose own keyboard has
neither an Esc nor an arrow. It shows by itself where the pointer is a
finger (`(hover:none) and (pointer:coarse)`), and **Composer** in the strip
shows or hides it on any device, which that device remembers. Both are
offered only to whoever may type into the open terminal. It has two parts:

- **The composer**, a box a whole message is written in with the phone's
  own keyboard, its autocorrect and its input methods. **Send**, or
  Ctrl+Enter or ⌘+Enter, posts it to `/v1/terminals/{id}/messages`, so
  it is typed into the session in one piece once the session is ready, then
  Enter. Trailing whitespace is trimmed and nothing else is changed, and a
  message is at most 256 KiB. A send the server takes clears what was sent
  and keeps anything written after it; a refusal is said in the server's
  words and keeps the text, and a `409` whose reason is `waiting` — the CLI
  waits on its person, where Enter may approve something — also offers
  **Send anyway**, which sends it again with `"force":true`. A send whose
  answer never came is not sent again by the page: it says *the message may
  not have been sent; look at the screen before sending it again*, and the
  person decides. What is written is kept for each session while another
  one is open, in the tab's memory only, and dropped when somebody else
  signs in on the tab. The composer types into held sessions; on a terminal
  that is not held the dock says so and has only the keys.
- **The keys** a CLI asks for: 1, 2, 3, Esc, Enter, Tab, the four arrows and
  Ctrl-C. Each is sent as one binary frame of exactly its bytes, so an Esc
  or a Ctrl-C alone is the single key a waiting send lets through and an
  arrow is never split into an Esc and the rest, and the arrows follow the
  cursor-key mode the CLI set. They type under the keyboard of the person
  at this tab, here or on another of their devices, or a free one they take
  first, and never under somebody else's: then the keyboard control flashes
  and the strip says who holds it.

While the session waits on its person — a `state` frame's `waiting_for`, or
its status *needs you* — the keys come forward, above the composer, under a
line in the warning's colour: *fintech is waiting for a permission: answer
with these keys*. Nothing on the page answers for anybody; a key is sent only
when a person presses it.

**Reconnecting** is the socket's own rules, followed exactly. The page adds
every binary frame's length to `hello.offset`, so it always knows the offset
it has actually been shown, and it reattaches with `?since=` that number —
never with what the server last said. A first attach says nothing, which
replays the whole scrollback. On a held session the screen after a `repaint`
frame, or after a `hello` with `repaint`, is not output: the offset is the
one that frame said, and only what follows the screen adds to it. A
mid-stream `gap` moves the offset to its `to`. Close code `1013` is "you
fell behind", and it goes back at once; anything else waits 1, 2, 4, 8 and
then 15 seconds. A `gap` frame is written into the terminal itself as a dim
line, *… N bytes were not kept …*, because a terminal that looked continuous
when it was not is worse than a visible hole. An `exit` stops all of it.
There is never a second socket for one terminal, and leaving the page or
choosing another terminal closes the one there is with a clean `1000`. A
held session's `state` frames change the list, the strip, the information
and the dock as they arrive, so a session that starts waiting on its person
says so at once rather than at the next poll.

**What the page does not attach to.** A held session whose description says
it cannot be attached to — one that has stopped and is listed from its
record, with no screen kept, or one made by a rota this one cannot attach to
— is given no socket, and neither is an id this server does not have,
however long the page stays open and whatever retries, polls and sign-ins
happen meanwhile. The strip reads *stopped*, with no keyboard to take, and
the screen names the session and says why, how it ended in the words of
its list row: *interrupted: its holder went away; its screen is not kept*
or *ended, exit 0; its screen is not kept*, *made by rota 1.4.0-beta.3,
which this rota cannot attach to; stop it, or attach with that version*, or
*no session 9a4c1e77b2d05f31 on this server*. A description that got no
answer is tried again as a dropped socket is, and the retry asks for the
description before any socket, so an id the server does not have is said as
soon as the server answers, and nothing more is tried. A session the server
lists keeps its information, from its description; an id it does not have
has none, and the information says what the screen says. Once the list says
a session shown so may be attached to, as after a resume from the TUI, the
page attaches to it, from the top.

**The information**, on the right: a held session's name, or another
terminal's label; its status, with what it waits for while it does (*needs
you: waiting for a permission*), and the title its CLI set; the account, the
credential it launches on and the provider; the folder and, where the
conversation is in a worktree of its own, the worktree's path with **Copy**,
since a path that long is wanted in another terminal rather than read —
where the browser will not copy, as on a page that is not a secure context
or has no permission to, the strip says so; the first eight characters of
the conversation's id; how long ago it started, and stopped; the size; who
holds the keyboard; who is watching and as what; whether it is being
recorded — and **the login inside lapses in …**, from `token_until`, which
turns into a warning under an hour, because nothing else on the screen shows
that the CLI in there will stop working at a particular time. Once it has
ended it says how; a holder made by another rota says which version made it,
and, since it is never linked to, *not reachable from this server; not tried
again*; and a held session whose holder the daemon has lost its link to says
*not answering; tried again shortly*. A control principal also gets **Stop**
for a held session, behind a confirmation that names it and says that its
CLI is sent a hangup and a worktree it used is left as it is, and **Kill**
for any other terminal, behind one of its own; neither once it has ended. An
ended terminal the server still keeps reads the same way, and its scrollback
is replayed for as long as it is kept.

**Resume and Move**, for a control principal, are the `PATCH` of
*[Resuming, moving and forgetting](#resuming-moving-and-forgetting)*, in the
information, after **Stop** while the session has one, or, for a session
the page does not attach to, on its screen. **Resume** is offered for a
session whose description says `resumable`, and leads for one that was
interrupted. **Move** is offered for a held claude session on a
conversation rota knows that is either stopped and resumable or live in
this daemon's hands, with every other claude account that does not need
signing in again to choose from. A live session the daemon lists from its
record alone, one it is not linked to or one made by another rota, is not
offered it, since the server moves a live session only in place. A watcher
is offered neither, and nor is a session on its way somewhere already. A
resume, and a stopped session's move, ask for the size this window fits at
13 pixels, as Fit would make it, or 120×40 where there is no screen to
measure; a live session that moves keeps its own. A move that costs
something is asked in the server's own sentence, *Move work to #3 three?
Its CLI is stopped and starts again there on the same conversation;
whatever it is doing in this turn is lost.*, and it is sent again with
`"confirm":true` only on a yes. While either is out, neither can be pressed
again, on any session. A refusal is said in the strip in the server's
words, such as a live move's `504` *the move is still under way; the
session list shows how it ends*, and an answer that never came says *no
answer came; the session list shows what became of it*. Once a resume or a
stopped session's move is made, the page attaches to the session again,
unless another one has been opened meanwhile. A page attached to a live
session that moves stays attached: the information says the account the
`moved` frame names, and the screen goes on from the repaint after it. A
session on its way to a holder again reads *resuming*, in its chip, its
status and how it ended, and its screen says *this session is being
resumed*. A stopped one stays under *Stopped*, without its last life's age,
and a live one moving in place stays under *Live*.

**From a phone.** A phone opens the page at the server's own address, as any
browser does, so the rule in *A terminal on the server* holds there too: off
the loopback, a server with the terminal group on does not start without
TLS. Two ways in fit that rule. One is a private network that both the
phone and the server are on, Tailscale or WireGuard, with the server
listening on its address in that network, so the port is reached only from
that network's devices, the phone among them, and never from the open
internet; the certificate is then one for the server's name there. For
Tailscale that is the one `tailscale cert <machine>.<tailnet>.ts.net` makes,
and the phone opens the page by that name; it can be made once HTTPS is
turned on for the tailnet in its admin console, which publishes the
tailnet's machine names in a public ledger of certificates. It lasts 90 days
and renewing it is yours to do, and rota reads its certificate as it starts,
so a renewed one is served once rota is started again. The other way in is a
real certificate, from an authority the phone already trusts, on the
server's own address. Either way the phone talks to this server itself:
rota has no relay of its own, and a relay the network uses on the way, as
Tailscale does when two devices cannot reach each other directly, carries
only TLS that ends here.

#### Vendored assets

The emulator is [xterm.js](https://xtermjs.org) — `@xterm/xterm` 5.5.0,
`@xterm/addon-fit` 0.10.0 and `@xterm/addon-unicode11` 0.8.0, all three MIT
— carried in the rota binary and served from `/assets/xterm/`. Nothing is
fetched from another host at run time, by this page or any other: rota is
usually on a loopback address with no route out, and a page that asked a
CDN for the code that draws somebody's shell would be both broken there and
a third party's to change.

The Unicode 11 addon is there for the width of a character. A held
session's screen is kept by its holder, which measures characters by
Unicode 11; by xterm's own Unicode 6 widths an emoji such as ✅ takes one
column where the holder gives it two, and every cell after it on that line
would be drawn one column off. The page turns it on before it draws
anything, as `scripts/vt/` does when it checks the holder's screens against
xterm's.

Each file was taken from the npm tarball for that exact version after the
tarball had answered the `dist.integrity` sha512 in the registry's own
metadata. `api/assets/xterm/README` records the versions, those integrity
strings, the SHA-256 of every vendored file and the three steps to update;
a Go test recomputes those SHA-256s from what is embedded, so none of it can
be edited quietly. The files are served with their right types, `nosniff`
and a year of caching, under a `?v=` query carrying this server's version —
so an upgraded rota is a different URL rather than a stale script.

The files under `/assets/term/` are not vendored: they are rota's own, the
terminal page's script and styles in one file for each part of the page,
loaded in the order `api/terminal.html` names them.

The pages' own Content-Security-Policy admits `'self'` for scripts and
styles, which is the emulator's files, the two shared ones and those under
`/assets/term/`, and nothing else: no remote host, and no `unsafe-eval`,
which the emulator does not need. The terminal page admits no
inline script either, since all of its script is in those files; the
playground still runs one of its own. The pages' own files, the two shared
ones and those under `/assets/term/`, are asked for with `?v=` and a digest
of every file the binary carries under `/assets/` rather than the version,
so the year of caching never keeps an old script once the files have
changed, even between two builds of one version. Only the query this server
names a file by earns the year; under any other, or none, the file is
answered as it is now with `Cache-Control: no-cache`, so a page from
another build cannot pin today's bytes under its own URL.

#### Limits, the audit log and recording

`max_sessions` caps the terminals running at once; past it, `POST` answers
`409` and says which setting it was. `idle_timeout` ends a terminal nobody
has been attached to for that long — measured from the last person leaving,
not from the last keystroke. Stopping the server ends every terminal: each
one is a CLI in a session of its own, which is exactly what a signal to rota
does not reach. An ended terminal stays listed for five minutes, with its
exit code, so a client reattaching a moment late reads the end rather than a
404 it cannot tell from a wrong id. It is then held by nobody: `holder` is
`null` in the description and in the listing once a terminal has ended,
because there is no keyboard left to hold.

The audit log is always on, and never carries a keystroke or a line of
output: `terminal created` (id, kind, account, by), `terminal attached` and
`terminal detached` (id, name, role), `keyboard taken`, `keyboard released`,
`keyboard granted` and `keyboard forced` (id, from, to), `terminal killed`
(id, by) and `terminal ended` (id, exit); for a held session, `terminal
adopted` (id, kind, account, pid) when a daemon takes it up, `terminal
relinked` (id, pid) when its link comes back, `keyboard moved` (id, from,
to) when it follows its person to another connection, `terminal sent`
(id, by, force, answer) for a send, without its text, `terminal resumed`
(id, account, by, dropped) and `terminal moved` (id, account, from, by, and
dropped for a stopped one), with `terminal moving` (id, account, by) before
a live one — `dropped` counting the saved words a resume left out — and, for
one that was offered from a local terminal, `terminal shared` (id, account,
label, pid, mode) and `terminal unshared` (id, exit) beside the last of
those. `terminal remote control` (id, account, by) is written for every
terminal started with `remote_control`, over the control socket too
(`by=local`), and for every resume or move that starts a session with Remote
Control again: one from the port that takes up rota's own `--remote-control`,
and one over the socket whose arguments ask for it.

With `record = true`, what each terminal **printed** is appended to
`<store>/terminals/<id>.out`, up to `record_max_bytes`, with the description
above written beside it as `<id>.json` when it ends. A held session's
recording is carried on by the next daemon from where in the output it had
got to, so nothing is recorded twice; where output never reached it — a gap,
or more printed with no daemon there than its holder kept — `<id>.gaps`
gets a line `<bytes in the file> <offset in the output>` before the file
goes on. Input is never recorded
— what reaches the file is the same bytes every attached client was sent, and
nothing else. The files are mode `0600` and the directory `0700`: a recording
is a transcript of somebody's working session.

### Sharing the terminal you are sitting at

The terminals above are the server's own: it started the CLI and it holds the
pseudo-terminal. This is the other direction. You are at a terminal, you run
the CLI there as you always did, and the same session also appears on the
page — to be watched, or to be typed into from a browser while you keep
typing at your desk.

```sh
rota run 1 --share                  # the CLI as it comes, and watchable
rota run --share=watch --label api  # offered to be read, under that name
rota run 1 --share -- --some-flag   # with the CLI's own arguments
```

**What it does not change.** `rota run <id>` with no prompt hands the terminal
over by replacing rota with the CLI; `--share` prepares the account in exactly
the same way — the token refreshed or the long-lived one used, the credential
staged, the account's own Claude world mirrored, the instance recorded — and
then runs the CLI on a pseudo-terminal with rota still above it, copying both
ways. The CLI's exit code is rota's. `SIGWINCH` resizes it, `SIGHUP` and
`SIGTERM` hang it up, and the terminal's modes are put back on every path out
— a normal exit, a signal, a panic. Without `--share`, nothing whatever
changes: the exec handover is still the exec handover.

**Sharing never blocks or slows the terminal.** This is the rule the rest
follows from. What you type goes straight into the CLI and is never carried
near the link. What the CLI prints is written to your screen first and offered
to the server afterwards, into a bounded queue — a few mebibytes — that drops
rather than waits. A server that is slow, that went away, or that was never
started costs you nothing: the bytes it missed are counted and announced to
whoever is watching as a `gap`, and the page writes that hole into the
terminal rather than pretending the output was continuous.

**The socket.** A server with `[routes] terminal = true` and `[terminal]
share = true` — the default — listens on `<store>/terminals/share.sock`, mode
`0600` inside a directory that is `0700`. **Who may share a terminal is
decided by the filesystem**: the only process that can connect is one run by
the user the server runs as. There is no token, because a token would be a
second secret protecting something the kernel already protects. A stale
socket left by a killed server is replaced at start-up; one removed on
shutdown.

The sharer dials it, and if nobody is listening it keeps running and retries
every few seconds — quietly, because sharing is an extra and not a condition
for running. Before the CLI takes the screen rota prints one line saying
which of the two happened: *shared to the rota server on this machine as
terminal `<id>`*, or *no rota server is listening at `<path>`; sharing begins
when one is*. A server that refuses — a protocol version that does not match,
or `max_sessions` already reached — says so in a sentence rota prints once.

The protocol is length-prefixed frames, four bytes big-endian and a type
byte. Sharer to server: `hello` (version, account, label, folder, size, pid,
mode), `output` (bytes), `resized`, `gap` (how much never left), `exit`.
Server to sharer: `welcome` (the terminal's id) or `refused` (a sentence, and
whether it is worth coming back), `input` (bytes), `kill`. `ping` and `pong`
go both ways. One comment in `internal/share` is the whole of it.

**On the page** a shared terminal is a terminal like any other — the same
list, the same socket, the same replay with absolute offsets, the same
one-holder keyboard among web connections, the same `?since=`, the same
`1013` for a reader that falls behind, the same audit lines. It is
`kind: "shared"` and carries `pid` and `mode`, and it says *shared from a
local terminal*.

Two things about it are different, and both are facts about where it is:

- **Its size follows the window it was started in.** A `resize` from the page
  is answered with `{"message":"this terminal's size follows the window it was
  started in","type":"error"}` and changes nothing; the page draws it at
  the session's `cols`×`rows` and follows `resized`, even for the holder.
- **The person at the terminal can always type**, because their keystrokes
  never pass through the server at all. With `--share=watch` nobody on the
  page ever can: `claim` and input are refused with *this terminal is shared
  to be watched only*, whatever role the sign-in has, and the page shows no
  keyboard controls to anybody.

**Ending it.** The CLI exiting sends `exit` with its code. `DELETE
/v1/terminals/{id}` sends `kill`, and the sharer hangs up its child and
insists three seconds later. The link breaking without an `exit` is the third
ending: the terminal ends with code `-1`, `lost: true`, and the description
says *the sharing process went away*. Shared terminals count against
`max_sessions` like the rest.

It runs on **Linux and macOS**, and is refused by name anywhere else:
`--share` needs a pseudo-terminal for the CLI, a raw mode for the window you
are at, and a signal when that window is dragged. Standard input that is not
a terminal is refused too, with *--share needs a terminal to share* — there
would be nothing to share.

### Held sessions and the daemon

```sh
rota run 2 --detach --label api    # account 2's CLI, held by this store's daemon
rota list --sessions               # ...listed under Held sessions
rota send api "and the tests?"     # typed into it once it is ready for a message
rota serve stop                    # the daemon goes, and api goes on running
rota serve start                   # the next daemon takes api up where it was
```

A terminal `rota serve` holds lives inside the server, and stopping the
server ends it. A terminal `--share` offers lives inside the `rota` at your
desk, and closing that window ends it. A held session lives in neither. The
store's daemon — *[The daemon](#the-daemon)* says how it is started, stopped
and supervised — starts each one as a process of its own, `rota serve
hold`, its **holder**, which keeps the CLI on a pseudo-terminal with a
picture of its screen and its scrollback, and lives exactly as long as the
CLI does. The daemon only links to it. That split is the design, and it buys
two things:

- **Survival.** Stopping, restarting, upgrading or crashing the daemon ends
  no session, because no session is inside it.
- **Isolation.** A holder that crashes, or is killed, takes its own session
  with it and no other.

The holder is asked for an account, never handed a credential: it prepares
the account itself, as `rota run` does, so no token passes between
processes, and the account stays claimed for as long as the CLI runs. A
claude CLI is given the claim, as an interactive run's is, and keeps it
with its holder killed or not. A codex CLI is not, since Codex's app-server
daemon would hold it on after the session ended: its holder keeps the claim
and lets go once the CLI has exited, or early when the holder is killed
outright, as the claim helper, `rota serve claim`, does for an interactive
run (see *[One run at a time, where the CLI owns the
credential](#one-run-at-a-time-where-the-cli-owns-the-credential)*). Its own
argument list is `rota serve hold` and nothing more; what it is to run,
which may hold a prompt, comes on its standard input. A person who types
`rota serve hold` is told *rota serve hold is started by the rota daemon
(rota serve start), never by hand*, and it exits `2`.

A holder records how its CLI ended, and when, before it goes: whether the
CLI exited, was stopped, or was hung up on a SIGTERM or SIGHUP to the
holder. That ending is exact, and is what the session's `ended_at` says.
A holder killed outright records nothing; while it runs it touches its
record every minute, and never once the ending is recorded, so with no
daemon there to see it go its `ended_at` is within a minute of when it
went.

Every terminal a daemon starts is a held session: `rota run --detach`
starts one, and so does `POST /v1/terminals` on a daemon. `rota list
--sessions` and `GET /v1/terminals` list them, the terminal page watches
and types at them, `rota send` types a message into one, and `rota run
--attach` and SSH put a terminal on one (*[Attaching from a
terminal](#attaching-from-a-terminal)*, *[Over SSH](#over-ssh)*).

**Where its files are.** Everything is under the store's `terminals/`,
which is `0700`:

| Path | What it is |
|---|---|
| `ctl.sock` | the daemon's control socket, `0600`: who reaches it, and how long its path may be, are in *[The control socket](#the-control-socket)* |
| `daemon.lock` | locked by the one daemon serving the store, for as long as it does. Only this lock says a daemon runs; a socket or a pid file left behind never does |
| `daemon.pid` | which process that daemon is, its version, when it started, the port it serves, and the address and host key fingerprint of its SSH server when it runs one, for `serve status` and `serve stop` |
| `sinks.json` | how each event sink is doing, for `serve status`, `0600` and with no secret in it; written only by a daemon with sinks (*[Events](#events)*) |
| `taught` | who has been shown the chord before a first attach, one name per line, `0600` (*[Attaching from a terminal](#attaching-from-a-terminal)*) |
| `<id>/` | one held session, `0700`; its id is 16 hexadecimal characters |
| `<id>/sock` | the holder's socket, `0600`. It takes a link only from the daemon serving the store: *only the rota daemon serving this store may link to a session* |
| `<id>/lock` | locked by the holder for its whole life: locked is running, whatever its socket does |
| `<id>/meta.json` | the session's record, `0600`: its account, folder, arguments and conversation, which process its holder and its CLI are and when each started, and, once it stops, when and with what exit. It outlives the holder, which is how a stopped session is still listed. It holds no credential rota keeps; its arguments are what was typed, less the flags that pick a conversation |
| `<id>/holder.log` | what the holder had to say, among it the warning a claude launch gives about a settings file that puts back what it drops (see *[Providers](#providers)*), and why the holder crashed if it did; moved to `holder.log.1` at 1 MiB. It is written only as a plain file, never through a link, and not at all once others may read or write it |

The daemon's own log is `<store>/daemon.log`, or `[server] log_file`. A
recording, where `[terminal] record` asks for one, is `<id>.out` beside the
sessions' directories, as for any terminal.

**Five states.** A session is `live` while its holder holds its lock,
`ended` once the holder recorded how its CLI exited, `interrupted` when the
holder went without recording it, `broken` when its record cannot be read,
and `resuming` for the moments one is started again or moved. A stopped
claude one can be resumed under its id, moved or forgotten (*[Resuming,
moving and forgetting](#resuming-moving-and-forgetting)*). A stopped one
stays listed for `[terminal] keep_stopped`, a week by default, and a holder
this rota cannot speak to is listed `live` and not attachable. *[A terminal
on the server](#a-terminal-on-the-server)* has every field and rule. Besides
those, a directory a holder never wrote a record in goes after an hour, and
`keep_stopped` has to be longer than nothing: *terminal.keep_stopped must be
longer than nothing*.

**Restarting changes nothing.** A daemon that starts takes up every holder
still running on its store, as *[A terminal on the
server](#a-terminal-on-the-server)* says, each given two seconds to answer;
what a session printed while no daemon was there is in its holder's
scrollback, up to `scrollback_bytes`. An upgrade changes only the holders
started after it: one it left behind is taken up like any other while the
two speak a protocol in common. A daemon itself keeps the behaviour of the
rota that started it until it is restarted, so after an upgrade run
`rota serve stop`, then `rota serve start`, or let the service restart it:
without `--all` the stop ends no session, and a stopped one is resumed or
moved on the new rota.

**This machine's own commands** reach the daemon over its control socket as the
principal `local`, with no token, since the socket's permission and the
kernel's word on who connected are the whole authorization. Inside a held
session — the agent in it, or anything it started — a caller may only
watch. *[The control socket](#the-control-socket)* is the whole of it.

**The keyboard follows the person.** On a held session the keyboard is a
person's rather than one connection's, and `local` is a person too, by
`[auth] local_user` when more than one user may control: see *[Roles, and
the keyboard](#roles-and-the-keyboard)*. `local_user` must name a
`[[users]]` entry that may control, or the file is refused:
*auth.local_user names "bob", who is not a [[users]] entry that may
control*.

**Only a fit resizes.** A held session is watched from several windows at
once, and the last one to attach is not the one whose size it should take,
so only a `resize` with `"fit":true` changes it (*[Roles, and the
keyboard](#roles-and-the-keyboard)*).

**The holder answers the CLI's questions.** A CLI asks its terminal what it
is, what colours it draws in and where the cursor is, and a held session's
terminal may have nobody looking at it. So the holder answers, the same
whoever is attached:

| Query | Answer |
|---|---|
| device attributes, DA1 | `ESC[?62;22c`: a VT220 with ANSI colour |
| secondary attributes, DA2 | `ESC[>1;10;0c` |
| XTVERSION | `xterm(390)` |
| status report, DSR 5 | `ESC[0n` |
| cursor position, DSR 6 | where the cursor is on the holder's own screen at that point in the output; the top left corner when it has no screen, as while the screen is retired (*Falling behind*) |
| OSC 10 and 11 | light grey on black, `rgb:d0d0/d0d0/d0d0` and `rgb:0000/0000/0000` |
| OSC 4 | xterm's default palette |
| XTGETTCAP | `TN` is `xterm-256color`, `Co` and `colors` are `256`; any other name is said to be unknown |
| DECRQM | set or reset for the modes the holder tracks — cursor keys, the cursor shown, the alternate screen, the mouse and its encodings, focus, bracketed paste — and unknown for every other |

The kitty keyboard protocol's query goes unanswered, so a CLI stays on the
keys every viewer's terminal can send. What a viewer's own terminal answers
is taken out of its typing: *[Roles, and the
keyboard](#roles-and-the-keyboard)*.

**Sending.** `rota send` and `POST /v1/terminals/{id}/messages` type a message
into a held session once its CLI is ready for one: *Sending into a held
session*, under *[The daemon](#the-daemon)*.

**Attaching.** `rota run --attach <session>` puts the terminal you are at
on a held session, and `ssh -t -p 2222 <host> attach <session>` puts one
anywhere else on it, both as the next two sections say. Each looks and types
as the page does, by the same rules.

**Not yet, and not everywhere.**

- **On Linux, a held session is sure to outlive its person's logout only
  under `rota serve install` with lingering on.** A daemon started by hand,
  and the sessions it holds, belong to the login and may end with it;
  `install` says the `loginctl enable-linger` line when the user does not
  linger.
- **On macOS, launchd's default would hold the daemon and every session it
  holds at priority 20**, under a ceiling of 20, so the agent sets
  `Interactive`, which runs them as a daemon started by hand runs (*Under a
  supervisor*, in *[The daemon](#the-daemon)*).
- **Watch-only on the control socket is a guard against accidents, not a
  wall.** A
  process inside a held session that leaves both its parent and its
  session, as a daemon does by forking twice, leaves the rule with it, and
  so does one that signs in over SSH with this user's own key (*[Over
  SSH](#over-ssh)*).
- **Windows has none of this.** Every command that needs the daemon refuses
  there with *held sessions and the rota daemon run on linux and macOS*, and
  foreground `rota serve` is the server it always was, which refuses
  `[ssh] enabled`: *the SSH server runs on linux and macOS*.

### Attaching from a terminal

```sh
rota run 2 --detach --label api    # a held session, as above
rota run --attach api              # this terminal on it; Ctrl-\ then d leaves
rota run --attach api              # ...and back, from any terminal here
```

`rota run --attach <session>` hands the terminal you are at to a held
session: what the session draws is drawn here, with its colours, mouse and
keys as the CLI's own, what you type goes to it, and nothing of rota's is
drawn around it. Nothing is started. A session held by `--detach`, by the
terminal page or over SSH is joined as it is, and goes on when you leave.

It needs three things, and says which is missing:

- **A terminal**, on standard input and output both: *--attach needs a
  terminal; rota send <session> "text" types into one from a script*, a
  usage error.
- **A daemon**: *no rota daemon is running for /home/me/.rota, so there is
  no session to attach to; rota run <id> --detach starts one*, exit `1`.
  Nothing is started for it.
- **A live session.** It is found as `rota send` finds one (*Sending into a
  held session*, under *[The daemon](#the-daemon)*): its id, the start of
  one four characters or longer, or the label, the name or the folder of a
  running one. One that is not found is *no session is "api": it is not an
  id, the start of one, or the name of a live session*, and one that has
  stopped, which only its id or the start of one finds, is *session api has
  ended; rota list --sessions shows it*, exit `1` both.

It never attaches to the session it runs in. Shown inside itself, a session
would be shown its own output, print it again, and so on without end, so
`--attach` run inside a held session refuses that one however it is named:
*you are
inside api; attaching to it would feed it its own output*, exit `1`.
`Ctrl-\` `n` and `p` pass it over too. A process is inside a session as
the control socket tells it (*[The control socket](#the-control-socket)*),
and one that cannot be placed is let through. Over SSH nothing can tell
(*[Over SSH](#over-ssh)*).

Nor does it close a loop. Two sessions attached into each other — inside
`a` an attach to `b`, then inside `b` one to `a` — would each show the
other showing itself, and every byte one prints would go round again
without end. So the daemon remembers, while each attach made inside a held
session lasts, which session shows which, and refuses the attach that
would close a loop, of two sessions or of more: *rota: session a shows
session b already, through an attach inside it; attaching to a from inside
b would feed both their own output without end*, with the sessions' ids,
exit `1`, and `n` and `p` pass such a session over, as *Switching* says. The
TUI's attach and its preview are attaches too. It sees what the control
socket places, as above: an attach from a process it cannot place, or over SSH,
is let through.

`--attach` takes the session and nothing else: no account (*--attach takes a
session, not an account: rota run --attach <session>*), no prompt or CLI
arguments, and none of `--detach`, `--share`, `--label` or
`--remote-control` (*--attach joins a session that is running; it takes no
--detach, --share, --label or --remote-control*), each a usage error. It runs
on Linux and macOS, as the daemon does, and anywhere else is refused with
*held sessions and the rota daemon run on linux and macOS*.

**The chord.** One key is rota's while you are attached, `Ctrl-\`, and only
as the first of two:

| Keys | What they do |
|---|---|
| `Ctrl-\` `d` | leave; the session goes on |
| `Ctrl-\` `n`, `Ctrl-\` `p` | the next or the previous session: the live ones you may attach to, oldest started first, round from the last to the first |
| `Ctrl-\` `k` | take the keyboard |
| `Ctrl-\` `z` | fit the session to this window |
| `Ctrl-\` `?` | show these keys, until the next key |
| `Ctrl-\` `Ctrl-\` | send `Ctrl-\` itself to the session |

`Ctrl-]` was not taken because Claude Code binds it itself. The second key
may be the letter, its capital, or the letter with Ctrl held, and the chord
is read however the terminal sends it: the byte, the kitty keyboard
protocol's form, xterm's modifyOtherKeys, or split across reads. Inside a
bracketed paste nothing is a chord, and every byte is typed. Another second
key ends the chord and is dropped. The key is `Ctrl-\` in 1.4.0, with no
setting to change it; one that can be set may come later.

With no second key after 400 ms, one row at the bottom of the window says
what may follow, dropping whole items when the window is narrow:

```
Ctrl-\  d leave | n/p next/prev | k keyboard | z fit | ? help | Ctrl-\ itself
```

What the row covered is drawn again from the attach's own copy of the
screen once the chord ends, or three seconds after a key it does not know.

**The first time.** Before a person's first attach, a card in the middle of
the window says how to leave, beginning *rota: to leave, press Ctrl-\ then
d; the session goes on*, and names the keys. It stays five seconds or until
a key, and that key does what it would have done anyway. Who has been shown
it is remembered in the store's `terminals/taught`, one name per line, by
the name the attach is made as: `local` for `rota run --attach` at this
machine, and the user's own name over SSH. So it is shown once for each of
those names, and an owner who attaches both here and over SSH sees it once
in each.

**Its size.** Attaching never resizes a session: it is watched from several
windows at once, and the last one to attach is not the one whose size it
should take. `Ctrl-\ z` asks for this window's size, as a `fit` does on the
page (*[Roles, and the keyboard](#roles-and-the-keyboard)*). Changing the
window while attached changes nothing in the session either.

- **A window that holds the session** is shown its bytes as they came. One
  larger than the session shows it in its top left corner.
- **A smaller window** is shown a crop, never the session's bytes wrapped,
  which would garble it. The attach keeps its own copy of the session's
  screen, and draws from it, on the window's alternate screen, the part
  that fits: the bottom of what the session has drawn, its last row with
  anything on it or the cursor's row when that is lower, since Claude Code
  draws its prompt at the bottom with a box under the cursor, moved up
  further only as far as keeps the cursor's row in view, and sideways only
  as far as keeps its column in view. So a session that has just started,
  and drawn only its first rows, is shown those rows rather than the empty
  ones below them, and the crop moves down a row at a time as the session
  draws lower. The window's last row is a note, *rota: Ctrl-\ z fits;
  api is 100x30, this window 40x12*, and a name too long for it is cut to
  end in `...`, so the sizes still show.
  Mouse reporting is off while the window is cropped, because its
  positions would point at the wrong cells; the other modes the session set
  stay on. A window made large enough leaves the crop and is drawn the
  session's screen again. A program that draws at the top of the screen
  with its cursor at the bottom shows its bottom half first, and `z` fixes
  that.
- **A session too large to keep a screen of** (*Falling behind*, in *[A
  terminal on the server](#a-terminal-on-the-server)*) is shown to a smaller
  window as the note alone, on a cleared window.

**The keyboard and the notes.** The keyboard rules are the page's: you are
a person, as `local` on the control socket is, so typing here takes the
keyboard from another of your own devices and not from somebody else.
The first `Ctrl-\ k` asks whoever holds the keyboard, and says nothing; a
second within ten seconds says *rota: asked alice for the keyboard; Ctrl-\ k
again after 10s takes it*, and one ten seconds or more after the first takes
it. A `k` at the window that holds it already says *rota: this window holds
the keyboard*. Somebody asking you is said as *rota: bob asks for the keyboard;
they may take it in 10s*, and the attach neither grants nor denies: the
page does. What the daemon refuses is said in the last row the same way,
*rota: * and its sentence, once in three seconds however often it is said.
Each note stays three seconds.

**Watching.** SSH's `watch`, and any attach by a watch sign-in over SSH,
look and never type. Their keys are dropped before they leave, and the
chord is still read: `d`, `n`, `p` and `?` work, and `k` and `z` are
answered with *rota: watching; this window cannot take the keyboard* and
*rota: watching; this window cannot fit the session*. The first key that
is dropped so, and only that one, is answered with *rota: you are watching
api; keys are not sent*; a chord's key is read, not dropped, a key that
takes a card down is dropped for anybody, and what the watcher's terminal
sends by itself, a focus or mouse report or a reply to a query, is no key,
so none of those says it. A
watch whose input ends, as `ssh -tt host watch api </dev/null` ends it,
leaves as `d` does, the session going on, and exits `0`; an attach whose
input ends is lost. `rota run --attach`
run inside a held session — by the agent in one, or anything it started —
reaches the daemon as a watcher (*[The control
socket](#the-control-socket)*): it shows the session, and the daemon
refuses its typing in a note.

**Switching.** `n` and `p` show the next session in the same window,
cleared first. One the daemon will not open is passed over for the one
after it, and only when every other is refused is the one shown kept,
saying why the last was; with no other, *rota: no other live session*.
What you type between the chord and the next session's first frame is
dropped, so no key meant for one session ever reaches another.

**A daemon restart is a reconnect.** When the link to the daemon goes —
`rota serve stop` and `start`, an upgrade, a crash — the last row says
*rota: the rota daemon went away; waiting for it (Ctrl-\ d leaves)*, and the
attach dials again every half second for up to 60 seconds. The session is
in its own process and goes on meanwhile. When the daemon is back the
window is repainted from the session's screen, and what was typed in
between is dropped, never replayed; the chord is still read, so `Ctrl-\ d`
leaves while it waits. A session that stopped meanwhile ends the attach as
the session's end; a daemon not back within the minute ends it as lost.

**How it ends.** On every end — leaving, the session ending, the link lost,
a write to the terminal failing, `SIGTERM`, `SIGHUP` or an interrupt sent to
this `rota`, even a panic — the terminal is given back as it was found: its
own settings, the main screen, the cursor shown, and every mode a CLI may
have set reset (cursor keys, bracketed paste, the mouse and its encoding,
focus reporting, the kitty keyboard flags on both screens). Leaving waits
150 ms for the session's output to drain first. Then one line on stderr
says why it ended and how to come back, as text with `--json` or not:

```
rota: detached from api; rota run --attach api returns to it
rota: api ended, exit 0
rota: api ended with no exit code: a signal stopped its CLI, or its holder went
rota: lost api: rota was signalled to stop; rota run --attach api tries again
```

The exit code is `0` for a leave; the CLI's own code for an end, held to
`0`–`255`, with no code at all `1`; `1` for an attach lost or refused; and
`2` for a usage error, before anything is attached. A name that a shell
would change is said in single quotes, or as the session's id when quotes
would not do, so the line can be typed back as it is.

### Over SSH

```sh
ssh -p 2222 me@desk list                      # every session
ssh -t -p 2222 me@desk attach api             # this terminal on it
ssh -t -p 2222 me@desk watch api              # ...to look only
ssh -t -p 2222 me@desk new --label job -- --model sonnet
ssh -p 2222 me@desk                           # the TUI, as the key's user
```

rota has an SSH server of its own, on `golang.org/x/crypto/ssh` with nothing
in between, so the held sessions can be reached from a terminal anywhere,
a phone's included. It is off unless the file says so:

```toml
[ssh]
enabled = false             # nothing listens unless this is true
listen = "127.0.0.1:2222"   # host:port, or a bare port for every interface;
                            # beyond the loopback is allowed: SSH encrypts
host_key = ""               # the server's ed25519 key, an absolute path; empty is
                            # <store>/ssh_host_ed25519_key, made 0600 on first use

[[users]]
name     = "me"
role     = "control"
ssh_keys = ["ssh-ed25519 AAAA... me@laptop"]   # then no password is needed
```

**A control role here can run commands as the daemon's user, as on the
web.** That is the sentence worth saying plainly, as it is for the
terminal page: whoever signs in with a control user's key can start a CLI,
or a login shell where `[terminal] shell` allows one. A bare port in
`listen`, `"2222"`, listens on every interface, as it does in `[server]`. An
address beyond the loopback needs no certificate, because SSH encrypts by
itself. `[ssh] enabled` with no `[[users]]` entry holding `ssh_keys` is
refused, *ssh.enabled is true, and no [[users]] entry has ssh_keys, so
nobody could sign in*, and so is an empty `listen`, *ssh.listen is empty;
write a host:port such as 127.0.0.1:2222*.

**Keys alone.** A person signs in with a public key their `[[users]]` entry
lists in `ssh_keys`, one `authorized_keys` line each with nothing before the
type, and with nothing else: no password, no keyboard-interactive, and
three tries. A user with keys may leave the password out, and then signs
in over SSH alone; on the page their name is refused as an unknown name is
(*[The principals](#the-principals)*). The keys taken are `ssh-ed25519`,
`ecdsa-sha2-nistp256`, `-nistp384` and `-nistp521`, the security keys'
`sk-ssh-ed25519@openssh.com` and `sk-ecdsa-sha2-nistp256@openssh.com`, and
`ssh-rsa` of 2048 bits or more, signing with SHA-2 alone. Certificates,
`authorized_keys` options such as `from=`, DSA, a shorter RSA key and an RSA
signature by SHA-1 are refused, and one key belongs to one user. A key the
file cannot take is refused when the file is read, naming the entry and
the key's place and never the key: `[[users]] "me": ssh_keys #2: options
before the key, such as from=, are not read; give the key alone`.

**Who you are.** The key decides, and the login name typed before the `@`
is not checked: it is logged beside the user, as `git@github.com` would be.
A sign-in is the person the key belongs to, `{"name":"me","role":"control",
"via":"user"}`, the same person as their sign-in on the page, so the
keyboard follows one person across the page and SSH, and this machine's own
terminal when `local` is that person: `[auth] local_user`, or the only
control user (*[The control socket](#the-control-socket)*, *[Roles, and the
keyboard](#roles-and-the-keyboard)*). It reaches
the API in the daemon's own process, with no socket and no port between,
and the role table decides what it may do, as for anyone.

**What a connection may ask.** Only `session` channels, up to eight on one
connection. Port forwarding either way, agent forwarding, X11, subsystems
such as `sftp`, signals and every `env` but `TERM` are refused. `TERM`, from
the pty request or `env`, is taken only when it matches
`^[A-Za-z0-9._+-]{1,64}$`: one that does not is not taken, and a pty
request carrying it leaves `TERM` unset. A session runs one
command from a fixed list, split on spaces and tabs with single and double
quotes and nothing else — no escapes, globs or variables — and no shell
ever reads the line:

```
rota over ssh takes one of:
  list [--json]                      every session the daemon holds or lists
  attach <session>                   look and type; Ctrl-\ then d leaves
  watch <session>                    look only
  new [--account N] [--label NAME] [--cwd DIR] [--shell] [--json] [-- ARGS]
```

Any other word, `list; rm -rf ~` included, runs nothing: *rota over ssh runs
list, attach, watch and new, and nothing else*, then that text, on stderr,
and the exit status is `2`. A line of more than 4096 bytes runs nothing
either, *rota over ssh takes a command line of at most 4096 bytes*, exit
`2`.

- **`list`** prints one line per session, its values two spaces apart and
  each made one line: the id; its status (`running`, `needs_you`, `quiet`),
  or once stopped its state; its name, or for a terminal with none its
  label, folder or id; its provider and account, `shell` for a login shell;
  and its folder. An account or a folder nobody gave is `-`. With none it
  prints `no sessions`.
  `list --json` prints `{"terminals":[…]}`, each session's own document as
  `GET /v1/terminals` lists it, with every control character escaped.

  ```
  0123456789abcdef  running  api  claude/me@example.com  /home/me/src/api
  ```

- **`attach <session>`** puts the terminal at the other end on the session
  as `rota run --attach` does, chord, crop, notes, card and all (*[Attaching
  from a terminal](#attaching-from-a-terminal)*); `n` and `p` move among a
  daemon's held sessions, and on foreground `rota serve` among the
  account CLIs and shells it runs, never to a shared terminal. The
  session is found by its id or the start of one, or the label, the name
  or the folder of a live one; a terminal shared with `--share` by its id
  alone. It needs a terminal,
  *attach needs a terminal: ssh -t <host> attach <session>*, exit
  `2`: `ssh` asks for one by itself only with no command, so give `-t`. A
  session that has stopped is *session api has ended*, exit `1`. The last
  line goes to stderr and says to come back with `attach` and the word, or
  the id when the name is one a shell would change: *rota: detached from
  api; attach api returns to it*. The exit status is the attach's, as
  above. There is no redial: the SSH server is inside the daemon, so a
  daemon that stops ends the connection, and the attach ends lost with its
  line.
- **`watch <session>`** is `attach` that never types. A watch sign-in's
  `attach` is a watch too.
- **`new`** starts a session for the person the key signed in, as `POST
  /v1/terminals` does: `--account N` (the rotation chooses when it is left
  out), `--label NAME`, `--cwd DIR`, `--shell` for the login shell the file
  must allow, which takes no account or arguments, and the CLI's own
  arguments after `--`. Its size is the terminal's, or 120×40 with none. A
  prompt, or `-p` or `--print` among the arguments, is refused, *new hands
  the CLI its terminal, so it takes no prompt or -p: give the CLI's
  arguments after --*, exit `2`, as for `--detach`. On a terminal it then
  attaches to the session, as `attach` does; otherwise it says *held as
  session job (0123456789abcdef)*, or with `--json` prints the session's
  document. It runs with the daemon's environment, since a session's `env`
  is taken over the control socket alone, and it has no Remote Control:
  `new` takes no `remote_control`, whatever `terminal.remote_control` says.
  A watch sign-in starts nothing: *this
  sign-in may only watch; nothing here can be changed from it*, exit `1`.
- **A bare `ssh`**, with no command, on a terminal, `ssh -p 2222 me@desk`,
  opens the same TUI bare `rota` opens, allowed what the key's user may do
  and no more (*[The TUI over SSH](#the-tui-over-ssh)*); with no terminal,
  or a `dumb` one, it prints `list`'s lines, a blank line and the commands,
  and exits `0`, or `1` when the sessions could not be listed.

**The host key.** The server proves itself with an ed25519 key, the only
kind it signs with. Empty `host_key` is `<store>/ssh_host_ed25519_key`,
made `0600` the first time the server starts; a daemon and a foreground
`serve` starting at once keep one key between them. A `host_key` the file
names is never made, and must already exist: *ssh.host_key /etc/rota/key
does not exist; rota makes one only at its default path, so make it with:
ssh-keygen -t ed25519 -N '' -f /etc/rota/key*. Either is refused when
anybody but its owner may read it, when it is not ed25519 (*ssh.host_key
/etc/rota/key is a ssh-rsa key; rota's host key is ed25519*), and when it
has a passphrase (*ssh.host_key /etc/rota/key is encrypted; rota reads a key
without a passphrase*), since nobody is there to type one.

`rota serve status` says the key's fingerprint (*[The daemon](#the-daemon)*),
`SHA256:` and 43 characters. The first time `ssh` connects it shows that
fingerprint and asks: answer `yes` only when the two are the same. To
change the key, stop the server, remove the file and start it again: a new
one is made, and every client then sees a changed host key, which it is
right to refuse until its fingerprint is compared with `serve status`'s
once more and the old one taken out of `known_hosts` (`ssh-keygen -R
'[desk]:2222'`).

**Where it runs.** The daemon `rota serve start` starts serves SSH when its
file says `[ssh] enabled`, beside its control socket and whatever port
`[server] listen` opens; a file with `[ssh]` and no `[server] listen` opens
SSH alone. A daemon that a session started by itself, `--ctl-only`, never
opens SSH, whatever the file says. `serve start` adds where it listens to
its line, `; ssh on 127.0.0.1:2222`, and the log says `rota daemon serves
ssh` with the address and the fingerprint. Stopping the daemon closes SSH
first, so each attach over it ends lost with its line, *rota: lost api: the
SSH server is stopping; attach api tries again*, and the sessions go on.

Foreground `rota serve` serves SSH as well, only with `[routes] terminal`,
since SSH reaches the terminals and nothing else: *[ssh] enabled needs
[routes] terminal in rota serve: SSH reaches the terminals and nothing else;
rota serve start serves held sessions without it*, a usage error. That
departs from the design, where `[ssh] enabled` alone would do: `[routes]
terminal` also opens the terminals on the TCP port, which beyond the
loopback needs TLS (*[A terminal on the server](#a-terminal-on-the-server)*).
It says `rota 1.4.0 serving ssh on 127.0.0.1:2222 (host key SHA256:…)`.
Its `list` shows the terminals it runs and those shared with it, and
`attach` reaches them, a shared one by its id alone; `Ctrl-\` `n` and `p`
go round the running account CLIs and shells among them, oldest started
first, as in a daemon they go round its held sessions.
Windows refuses it: *the SSH server runs on linux and macOS*.

**Limits.** A peer that has not signed in costs a bounded share of the
server and learns only that it is an SSH server: the version string is
`SSH-2.0-rota`, with no version number.

| | |
|---|---|
| connecting and signing in | 20 seconds, then the connection is closed |
| signing in at once | 32, and 8 from one address: an IPv4 host, or an IPv6 /64. On the default loopback listen every client is one address, so 8 |
| connections open | 64, at most 16 of them one person's, and the last 16 kept for control users |
| channels | 8 on one connection |
| a command line | 4096 bytes |
| attached at once | 16, at most 2 on one connection and 8 of them one person's, and the last 4 kept for control users |
| keepalives | one every 30 seconds; three intervals unanswered close the connection |
| idle | a signed-in connection with no command running is closed after 60 seconds |

Each attach keeps a copy of its session's screen in the daemon, which is
what the attach limits are for. A connection past a limit before signing in
is closed with nothing said; one past a per-person limit is signed in,
closed, and logged; an attach past one is refused in a sentence, *rota over
ssh keeps the last 4 attached sessions for control; leave one first*. The
key exchanges are ML-KEM and the elliptic curves, never the finite-field
groups, and the MACs SHA-2 alone.

**What is written down.** `ssh signed in` with the user, the login name, the
key's fingerprint and the address; `ssh refused` with the address and the
fingerprints of up to three keys it offered, at most once a minute for one
address, the next line counting what was left out; `ssh command` with the
user and the command's word, never its arguments; `ssh signed out`. Never a
key.

**A limit, the same as the double fork.** An agent inside a held session
may watch only on the control socket (*[The control
socket](#the-control-socket)*), but it runs as this user, so it can read
this user's own SSH key in `~/.ssh`, or use the agent behind
`SSH_AUTH_SOCK`, and sign in over SSH as the person that key belongs to,
with that person's role. The watch-only rule is a guard against accidents,
not a wall, and using a key is not an accident. Give rota a key of its own,
with a passphrase, and list that one in `ssh_keys`, not the key you use
for everything else. Keep it out of the ssh-agent the sessions can reach,
or add it with `ssh-add -c`, which asks before each use: a key in the agent
signs for whatever reaches `SSH_AUTH_SOCK`, passphrase or not, and a held
CLI keeps that variable, since git over SSH inside a session needs it.

**Another limit: the session you are in.** `rota run --attach` refuses the
session it runs in (*[Attaching from a terminal](#attaching-from-a-terminal)*),
but the SSH server cannot see the process at the other end of a connection, so
it cannot tell that an `ssh -t <host> attach api` typed inside session api
comes from api itself. That attach shows api its own output, which api
prints again, without end, and floods every other window on it. Don't:
attach over SSH from outside the session. If it happens, `Ctrl-\` `d`
typed at a window outside leaves only that window; stop the loop with
`Ctrl-\` `Ctrl-\` `d` at the window that holds api's keyboard, which types
the chord into api for the inner attach to read, or by killing that `ssh`
from elsewhere.

### Events

```sh
curl -N -H "authorization: Bearer $T" localhost:8787/v1/events      # what happens from now on
curl -N -H "authorization: Bearer $T" "localhost:8787/v1/events?since=0&on=account.*,session.attention"
rota serve status --test all    # a test event to every sink the daemon sends to
```

A server says what has happened to the accounts and the sessions it looks
after: an account crossing its threshold or needing a login, a session that
wants its person or has ended, somebody attaching to one, the daemon itself
starting and stopping. Each is an **event**, kept with the last 1024 and
streamed to whoever asks over `GET /v1/events`. The daemon also pushes them
to the **sinks** `server.toml` names — a Telegram chat, a webhook, a program
— so that a phone hears a session is waiting for a permission without
anybody watching the page.

**Nothing is sent anywhere unless a `[[events.sink]]` says where.** A file
without one starts no sink, writes no file and logs nothing about events.
What is new on such a server is the route, which answers only somebody who
asks for it.

Every server keeps events, and a foreground `rota serve` streams them too;
only the daemon sends them on, and some events only it can say:

| | foreground `rota serve` | the daemon |
|---|---|---|
| `account.*` | after each background sweep; a session's token with the terminals' sweep | the same |
| `session.started`, `session.ended`, `viewer.*` | of its own terminals, shared ones among them | of its held sessions, and shared ones |
| `session.attention`, `session.quiet` | — | of its held sessions |
| `daemon.started`, `daemon.stopped` | — | yes |
| sinks | none: it says once at start *events: [[events.sink]] is sent by the rota daemon (rota serve start); this foreground server sends none* | every `[[events.sink]]` |

#### The event

One JSON object. The first seven keys are always there; the others only on
the types that carry them, and absent rather than empty elsewhere.

| Key | Type | |
|---|---|---|
| `id` | integer | its place in the stream: microseconds since the Unix epoch, made strictly increasing, so ids keep rising across a daemon's restart |
| `type` | string | one of the types below |
| `time` | string | when it happened, RFC 3339 in UTC |
| `account` | integer | the account's id, `0` for none |
| `session` | string | the session's id, `""` for none |
| `name` | string | what it is about: the session's name when `session` is set, else the account's label, else `""`; `account.dead` names its account even when it says which session |
| `text` | string | the words that follow `name` in a sentence, or the whole sentence when `name` is `""` |
| `reason` | string | what kind of the type it is, by the table below |
| `exit` | integer | `session.ended`: the CLI's exit code, `-1` when it was interrupted |
| `window`, `percent`, `limit` | string, number, integer | `account.threshold` and `account.reset`: the window, its reading (what it had reached, for a reset), and the account's threshold |
| `viewer` | string | `viewer.*`: the person's name |
| `sink` | string | `test`: the sink it is for, absent when it is for every sink |

```json
{"id":1794409200123456,"type":"session.attention","time":"2026-11-11T15:00:00.123456Z","account":2,"session":"0123456789abcdef","name":"api","text":"is waiting for your permission","reason":"permission"}
```

`name`, a space and `text` is the sentence a person reads, and the one a
Telegram message carries. A session's name is its `--label`, else its
folder's base name, else its id — never the name of its conversation, nor
the title its CLI sets, which are the CLI's words and may be what somebody
typed into it. An account's is its label.

| Type | `reason` | Said when |
|---|---|---|
| `account.threshold` | `up`, `down` | an account's reading crosses its threshold, either way |
| `account.reset` | | a window it had used comes back |
| `account.dead` | `login`, `token` | it needs a login; the credential a session of it was started with ended |
| `account.rotated` | `spent`, `dead`, `credit`, `left`, `removed`, `back`, `order`, `none` | the account a bare run would take changes |
| `session.started` | | a session is listed as running |
| `session.ended` | `exited`, `stopped`, `interrupted` | its CLI has ended |
| `session.attention` | `permission`, `question`, `done`, `bell`, `title`, `quiet` | it wants its person |
| `session.quiet` | | it has printed nothing for 30 seconds |
| `viewer.joined`, `viewer.left` | how the person came in: `user`, `token` or `invite` | a person attaches to a session, or is no longer attached |
| `daemon.started`, `daemon.stopped` | | the daemon has started; it has begun to stop |
| `test` | | somebody asked for a test (`POST /v1/events`, `rota serve status --test`) |

`session.started` also has the reasons `resumed` and `moved`, and
`session.ended` `moved`, for resuming a session and moving one to another
account (*[Resuming, moving and
forgetting](#resuming-moving-and-forgetting)*): a resumed one says `was
resumed on work@x.com (claude) in app`, and a live move ends `is moving to
home@x.com` on the account it leaves, then starts `moved to home@x.com
(claude)`. A live move that does not get there ends `stopped`, `was stopped
to move to home@x.com, but could not be started there: ` and why, or `was
stopped to move to home@x.com, and this server stopped before it started
there`.

#### The words

What `text` says, by type, with `name` before it. A percentage is rounded to
a whole number, a time is `21:20 UTC`, a span is whole seconds, whole
minutes, or its two largest units above that — `45s`, `12m`, `1h 3m`, `2h`,
`2d 4h` — and a folder is its base name, never its path.

| Type (reason) | `text` |
|---|---|
| `account.threshold` (up) | `reached its 80% limit: 5h at 82%`, then, while sessions run on the account, `; refactor runs on it` — up to three named, oldest first, and the rest counted: `; a, b, c and 2 more run on it`. `usage at 82%` when the reading names no window |
| `account.threshold` (down) | `is under its 80% limit again: 5h at 12%`, with the sessions as above |
| `account.reset` | `has its 5h window back: it had reached 95%` |
| `account.dead` (login) | `needs a login: ` and why it was marked so, or for a login that ended and is not marked dead `its login ended on 2026-12-01 UTC; rota login 3 makes a new one` |
| `account.dead` (token) | `can no longer be reached from refactor: the token it was started with ended at 21:20 UTC`; a claude session on its account's stored login reads `…: its login ended at 21:20 UTC`. `name` is the account's, `session` the session's |
| `account.rotated` | `is first in the rotation now: ` and why: `work@x.com reached its 80% limit`, `work@x.com needs a login`, `work@x.com is out of credit`, `work@x.com left the rotation`, `work@x.com was removed`, `it can be used again` (back) or `the rotation was reordered` (order) |
| `account.rotated` (none) | `No account is available in the rotation: every account in it is spent, needs a login or is out of credit`, or `…: no account is in it`; `name` is `""` |
| `session.started` | `started by alice on work@x.com (claude) in app`, without `by …` when this machine's own user or nobody started it; a shell `started a shell in app`, or `started by alice as a shell in app`; a shared terminal `is shared from a terminal on this machine` |
| `session.ended` (exited) | `ended with exit 0 after 1h 3m` |
| `session.ended` (stopped) | `was stopped by alice after 12m (exit 129)`, or `was stopped after 12m (exit 129)` when this machine's own user stopped it; for `[terminal] idle_timeout`, `was stopped after 12h with nobody attached` |
| `session.ended` (interrupted) | `was interrupted after 2h: its holder went away` |
| `session.attention` | permission `is waiting for your permission`; question `is asking you something`; done `has finished and is waiting for you`; bell `rang its bell`; title `is idle again`; quiet `has gone quiet` |
| `session.quiet` | `has printed nothing for 30s` |
| `viewer.joined` | `has alice attached, to control`, or `…, to watch` |
| `viewer.left` | `no longer has alice attached` |
| `daemon.started` | `The rota daemon 1.4.0 started for /home/me/.rota with 3 sessions running and 2 stopped` |
| `daemon.stopped` | `The rota daemon for /home/me/.rota is stopping; its 3 running sessions go on`, `…; its 1 running session goes on`, or `…; no session is running` |
| `test` | `A test event from local`, by whoever asked |

#### The stream

`GET /v1/events` takes the `watch` role. It is server-sent events, what a
browser's `EventSource` reads as they are: `retry: 3000` first, then each
event as an `id:` line, an `event:` line with its type and one `data:` line
of its JSON, and `: ping` every 25 seconds while nothing happens, so that a
proxy or a phone does not take a quiet stream for a dead one. A page on this
server can read it by its cookie with `new EventSource("/v1/events")`; the
terminal page reads it with `fetch` and a stream reader either way, so that a
bearer token goes in the `authorization` header, which `EventSource` cannot
set. The
answer says `Cache-Control: no-store` and `X-Accel-Buffering: no`, so that
a proxy in front passes each event on as it comes.

It starts after the id `Last-Event-ID` names, else after `?since=N`, else
from now: `0` is everything still kept. Anything but a whole number at or
above `0` is `400` *since must be an event id*. `?on=` is a comma-separated
list of patterns — a type, `<prefix>.*` for every type under it, or `*` —
and a pattern that matches no type is `400`, naming it and listing the
types: `on: "acount.*" names no event; the events are account.threshold,
account.reset, …`; an `on` of nothing but commas is `400` *on names no
event*.

Ids are the time they were given, in microseconds, and one more than the
last when the clock has not moved on, so they keep rising across a restart:
a `Last-Event-ID` from before the daemon restarted is older than anything
the new one has, and gets everything it keeps and nothing twice. A stream
asked for events older than any still kept says so first, once, and again if
it falls that far behind, with `event: gap` and a `data:` line whose `text`
is `events before <id> were not kept`; a gap has no `id:` line, so the
browser's `Last-Event-ID` stays where it was. An id newer than any this
server gave — a daemon whose clock ran ahead, an id from another server — is
not trusted: the stream gives everything kept, after a gap.

Publishing never waits for a reader. A stream ends when:

- its reader goes;
- a write to it has not finished within 30 seconds, as when its reader has
  stopped reading: it is let go of, and costs the server nothing more;
- the page sign-in it was opened with has signed out or expired, which is
  looked at with each heartbeat;
- the server begins to stop, after the events it had not yet sent. A stream
  opened after that gives what it asks for of what is kept, and ends.

A server holds 64 streams at once from the network, and one sign-in — a
page session, else a token or a user — 16 of them; past either it answers
`503` *too many event streams are open*, or *… open for this sign-in*. The
control socket's are not counted, the daemon's own sinks among them.

**The test event.** `POST /v1/events` takes the `control` role and one body,
`{"type":"test","sink":"telegram"}`, or with no `sink` for every sink, and
answers `202 {"id":N}`: the daemon's sinks send it whatever their `on` says,
and sending it is theirs to do; only `rota serve status --test` waits for
what each did. Any other body is `400` *only a test event can be posted:
{"type":"test","sink":"<name or empty for every sink>"}*, one over 4096
bytes *a test event is at most 4096 bytes*, and a `sink` that could not be a
sink's name *sink must be a sink's name, or empty for every sink*; a second
for the same sink within a second is `429` *a test event for telegram was
sent a moment ago*; a server that is stopping answers `503` *this server is
stopping*.

#### When each is said

Each event is said once, where the thing happens. **What is already so when
a server starts is a baseline, and nothing about it is said**: the accounts
as it first reads them, the sessions it takes up, and what each of those
was doing. `daemon.started` says how many it took up. So a daemon restarted
for an upgrade does not announce every account over its threshold and every
session that is waiting, and a crossing that happened during a night with
no daemon is never pushed.

- **Accounts** are looked at after each background sweep — `refresh_every`,
  two minutes by default, and the read a few seconds after a window resets
  — against what the sweep before read. With `refresh_every = "0s"` there
  are none. A reading that failed is no reading, and changes nothing; one
  taken more than two sweeps before the server's first look is not this
  server's, and counts as none, so a night with no daemon says nothing while
  a quick restart still says a crossing its first sweep finds.
  - `account.threshold` is the rotation's verdict that an account is spent
    changing between two readings that both exist. Usage only rises inside
    a window, so there is no margin around the threshold, and a threshold
    changed under a steady reading is said as a crossing. The window named
    is the one with the highest reading.
  - `account.reset` is said once for a window that had read above 0%, when
    its reset moves on by more than a minute, once it was due or as the
    reading falls, or when its reset has passed and it reads lower or is
    gone. A reset that jitters is not one.
  - `account.dead` with `login` is said when the account comes to need a
    login, marked dead or its login ended; a new login sets it again
    without a word.
  - `account.rotated` is the account `rotation.Pick` takes changing, busy
    accounts aside, since busyness is momentary. When the new first is ahead
    of the old one in the queue it is the new one that changed — `back` or
    `order`; otherwise it is why the old one is passed by — `removed`,
    `left`, `dead`, `credit` or `spent`, in that order. An account added
    since the last look is a baseline of its own, its being first included.
- **A session's token** is looked at with the terminals' sweep, every 30
  seconds: `account.dead` with `token` is said once for each running
  session whose credential has ended in a way its CLI cannot get past by
  itself — any claude session, on a token or on its account's stored login,
  and any session on a long-lived token. A codex session renews its own
  access token, and never says it. A held session the daemon took up says
  it in the same words; they are inferred from when the session's
  credential ends against the account's login, so a `rota login` between
  the session's start and the taking up can make one on its stored login
  read as one on a token.
- **`session.started`** is said once by whatever lists a new running
  session: a terminal started, a held session started, a terminal shared. A
  session taken up from a daemon before is no new session.
  **`session.ended`** is said once its CLI has ended: `interrupted` for a
  holder that went without recording its exit, `stopped` for one somebody or
  the idle timeout stopped, else `exited`. A session the daemon lets go of,
  still running, says nothing, and a session whose start failed is not said
  to end.
- **Viewers** are people, not connections: a person, by how they came in
  and their name, joins with their first connection, and leaves 10 seconds
  after their last has gone, unless they came back meanwhile, so a laptop
  lid or a refreshed tab says nothing. This machine's own user on the
  control socket is never said, and nobody joins or leaves a session that
  has ended. `to watch` is said for a connection that attached to watch, a
  session shared to be watched, or a role that cannot control. After a
  daemon restart, a page that comes back where it got to within 20 seconds
  of the next daemon taking the session up is not said to join again; a
  page opened for the first time, and a person already said to have left,
  are.
- **Attention** is looked at every second, for each running held session
  whose holder is linked, from what the holder already says — Claude Code's
  record of the session, the title, the bells — and when its output came.
  Nothing it does changes how the CLI runs. One look says at most one
  reason, the first of:
  1. the record waiting for its person: `permission` when what it waits for
     names one, else `question`;
  2. the record's status going from busy to idle: `done`;
  3. with no record that has waited for anything or been busy, a bell: at
     most one each 30 seconds, and one more as that time ends for what rang
     within it, so a CLI ringing in a loop is said once each 30 seconds. The
     holder counts the notifications OSC 9 and OSC 777 ask for as bells, so
     their text, which may be the chat's, never leaves the holder;
  4. with no record that has been busy, the title going from a working
     glyph — a braille spinner, U+2800 to U+28FF, or one of `✢ ✶ ✻ ✽ ·` — to
     `✳` and staying there two seconds: `title`;
  5. with neither such a record nor a title that has ever had a glyph:
     `quiet`.

  While the record waits, the title and quiet are that wait's, and say
  nothing of their own. **`session.quiet`** is said 30 seconds after the
  last output that was activity. Output is not activity in the first 10
  seconds after a session's output begins at this daemon, within 2 seconds
  of a resize, within 50 ms of a keystroke, or below what the daemon
  replayed on taking the session up. While somebody has typed into the
  session in the last 20 seconds neither is said — they are there — and what
  would have been is said once that is 20 seconds ago, not lost; the focus
  and mouse reports a page sends by itself are not typing. A session taken
  up is looked at only once its holder has said its state, and that first
  look is its baseline; what is under way goes on, so a busy record may
  still say `done`.
- **`daemon.started`** is said as soon as the daemon has taken up what it
  found, and **`daemon.stopped`** as it begins to stop, last: no event is
  published after it, and every stream ends once it has been sent.

#### The sinks

Where events go is `[events]` in `server.toml`, one `[[events.sink]]` block
for each place:

```toml
[events]
link = ""   # the address a phone opens this server at, so a message links to its
            # session: https://box.tail1234.ts.net:8787; empty sends no link

[[events.sink]]
type = "telegram"
on = ["account.*", "session.attention", "session.ended"]   # empty is every event
bot_token_file = "/home/me/.rota/telegram.token"           # absolute, its owner's alone
chat_id = "123"

[[events.sink]]
type = "webhook"
url = "https://example.com/hook"            # https, or http to this machine only; a secret
secret_file = "/home/me/.rota/hook.secret"  # optional: HMAC-SHA256 in X-Rota-Signature

[[events.sink]]
type = "command"
command = ["notify-send", "rota"]  # a name on PATH or an absolute path; the event on stdin
```

| Key | |
|---|---|
| `link` | an `http` or `https` address with a host, and no user, query or fragment; a Telegram message about a session ends with a line linking to that session's page under it, `<link>/terminal#<id>`. The daemon cannot know which of its addresses somebody else reaches it at, so it is said here |
| `type` | `telegram`, `webhook` or `command` |
| `on` | which events the sink is sent: types, `<prefix>.*` or `*`; empty is every event. A test is sent whatever this says |
| `bot_token_file` | telegram: an absolute path to a file holding the bot's token, its owner's alone |
| `chat_id` | telegram: the chat to send to, a number or a `@channel` |
| `url` | webhook: where to post. `secret`: `--print-config` shows it as `"(set)"`, and nothing else ever shows more than its scheme and host |
| `secret_file` | webhook, optional: an absolute path to a file holding the key the body is signed with |
| `command` | command: the program and its arguments |

A sink has no name of its own: it is called by its type, and the second and
later of one type by their type and their place among them — `telegram`,
`webhook`, `telegram-2` — so adding a sink never renames one written above
it. Those are the names `rota serve status` and `--test` use.

A sink rota could not run safely is refused with the file, naming it by
its place: *[[events.sink]] #2: url is a webhook's; a telegram sink has
bot_token_file and chat_id*. So are a type that is not one, a pattern in
`on` that matches no type, a token or secret file that is not absolute, an
empty `chat_id` or `command`, a webhook's address that is not `https`, or
`http` to anywhere but this machine — *a webhook goes over https, or over
http only to this machine (127.0.0.1, ::1, localhost)* — or that holds a
user or password, and a program given as a relative path: *command's
program must be a name on PATH or an absolute path*. No refusal repeats the
address. What can only be known as the sink starts — a token file nobody
else may read, a program on `PATH` — is the running sink's to find: it is
then `failing`, says why in the log, and is sent nothing, and it never stops
the daemon or another sink. A network that is down is only a failed
attempt, tried again as below.

**Where they run.** In every daemon: one `rota serve start` started, the one
`rota serve install` hands the supervisor, and the one `rota run --detach`
starts on its own when none runs, whose line says so — `…; events to
telegram, webhook`; `rota serve start`'s own line does not name them. As it
starts the daemon logs `events: 2 sinks: telegram, webhook`. The sinks read
the daemon's own stream over its control socket, open it again from the last
event they read if it breaks, and log *events: some events were missed* for
a gap. A foreground `rota serve` sends none, and says so once.

**Delivery.** Each sink has a queue of its own and sends in order, so a sink
that is slow or down holds up no other sink, and never the daemon:

- a queue holds 64 events; one more lets the oldest go;
- one attempt has 15 seconds;
- a failed one is tried again after 1, 2, 5, 15, 30 and 60 seconds, or after
  what the sink asked for — a webhook's `Retry-After`, Telegram's
  `retry_after` — up to five minutes, and then the event is dropped;
- an event older than ten minutes is dropped rather than sent late;
- a test goes before the queue and is tried once, even while another event
  waits to be tried again.

A sink that starts failing says so once — *events: webhook failing:
webhook answered 502 Bad Gateway* — and once it sends again, *events:
webhook sends again*. What it drops is said at once, then at most once a
minute, with the latest reason: *events: webhook dropped 3 events: its
queue was full*; the others are *older than 10 minutes*, *the daemon was
stopping*, and the sink's own error, with *(tried 7 times)* after one it
gave up retrying.

**As the daemon stops** nothing is tried again: an event waiting for its
next try is dropped, and one not yet tried gets its one attempt. The sinks
have until ten seconds after the stop began to send what they have,
`daemon.stopped` last, while the daemon still holds the store, and
`rota serve stop` returns after that; what is left then is dropped, and the
log says *events were still being sent as the rota daemon stopped*. A sink
slower than that misses `daemon.stopped`.

**Telegram** sends each event to one chat as a plain message through the Bot
API's `sendMessage`: its sentence, and the link to its session on a line of
its own when there are both, with link previews off. A message longer than
Telegram's limit of 4096, counted as Telegram counts, in UTF-16 units, is
cut there and ends with `…`. The token is read once, as the sink starts. A
link to the file is followed; the file it names must be a plain file, and a
FIFO or a device is refused at once rather than waited on: *bot_token_file
<path> is not a plain file*. It must be its owner's alone, as `server.toml`
must (*bot_token_file: <path> is readable or writable by other users (mode
0644); it is its owner's alone, so fix it with: chmod 600 <path>*), and hold
a token and nothing else: *bot_token_file <path> holds no bot token*, *…
holds more than 4096 bytes*, *… holds more than 256 bytes; a bot token is
shorter*, *… does not hold a bot token: a token is the bot's number, a colon
and its key, of letters, digits and "_-.~"*. A `2xx` is delivered, unless
Telegram's answer says it was not; `429` is tried again after its
`retry_after`; `408`, a `5xx` and a Telegram that cannot be reached are
tried again; anything else — `400`, `401`, `403`, `404`, a redirect, which
is never followed — is dropped. Its error is *telegram answered 401:
Unauthorized*, in Telegram's own description where it gave one, with the
token taken out. It goes through the proxy the daemon's environment names.

Telegram is **send-only**. rota never reads what is said to the bot, and
answering a session from the chat is not in this version.

**A webhook** is posted each event's JSON, the line a stream's `data:`
carries, with `Content-Type: application/json`, `User-Agent:
rota/<version>`, `X-Rota-Event: <type>`, `X-Rota-Delivery: <id>`, and, with
a `secret_file`, `X-Rota-Signature: sha256=<hex>`: the HMAC-SHA256 of the
body as sent, keyed with what the file holds, trimmed. That file is read as
a bot token's is, up to 4096 bytes: *secret_file <path> holds more than 4096
bytes*, *secret_file <path> holds no secret*. It goes over `https` anywhere,
through the proxy the daemon's environment names and with the certificate
checked as always; a certificate that fails is tried again, since a clock
not yet set or a captive portal mends itself. Plain `http` goes only to this
machine, never through a proxy, and that is checked at each address it
connects to, after the name is resolved and before anything is sent, so a
name that resolves elsewhere sends nothing in clear text: that is refused,
*webhook: plain http only to this machine*, and never tried again. A `2xx`
is delivered; `408`, `429`, a `5xx` and a server that cannot be reached
are tried again, as Telegram's are, after its `Retry-After`, in seconds or
as a date, when it gives one;
anything else, a redirect among them, which is never followed, is dropped.
Its error is *webhook answered 502 Bad Gateway*, in Go's words for the code:
nothing of what the server sent is repeated.

**A command** is run once for each event, its event's JSON and a newline on
its standard input, never in its arguments. Its program is the first word
of `command`: an absolute path, or a name looked up on `PATH` once, as the
daemon starts, so a program installed later needs a restart, and a name
found only in a directory `PATH` names relatively is refused. It runs where
the daemon runs, with the daemon's environment less `ROTA_TOKEN` and
the variable `auth.token_env` names; that stops the token being passed on,
not a hostile program, which running as the same user can read the
daemon's environment anyway. Its arguments are not a secret place: `ps`
shows them. Its standard output is thrown away, and the first line of its
standard error, up to 200 bytes, is what its error says. Exit `0` is
delivered, `75` (`EX_TEMPFAIL`) is tried again, and anything else is
dropped: *command exited 1: <that line>*. At 15 seconds the program's whole
process group is killed — *command did not exit in time and was killed* —
and the event dropped; whatever still holds its standard error then has two
seconds more, so an attempt takes about 17 at most. After a program
exits by itself its group is left alone, since a script may mean to leave a
job running. One that cannot start is tried again only for a cause that
passes, a fork limit or a binary being written; for any other — gone, not
allowed, not a program at all — the event is dropped. On Windows only the
program is killed, there being no process group.

#### What a sink says it did

`rota serve status` adds a line for each sink the daemon runs:

```
events: telegram ok, 12 sent, last 3m ago
events: webhook failing since 10:14: webhook answered 502 Bad Gateway
events: command waiting
```

`ok` is a sink whose last attempt was delivered, and adds `, N dropped`
when it has dropped any; `failing since` is when it began failing, which a
retry does not move, on this machine's clock, with the date when it was not
today; `waiting` has not tried anything yet. With `--json` the document adds
`sinks`, each as the daemon keeps it: `name`, `type`, `target` — `chat
123`, a webhook's scheme and host, a program's name — `on`, `state`, `sent`,
`dropped`, `last_sent`, `last_error`, `last_error_at`, `failing_since`, and
`last_test` (`id`, `ok`, `error`, `at`). A daemon with no sink adds neither.
It is read from `<store>/terminals/sinks.json`, which the daemon writes,
`0600` and whole, at most once a second, with nothing secret in it; a file
some other process wrote is not believed.

`rota serve status --test <sink>`, or `--test all`, sends a test event
through the daemon and waits up to 20 seconds for each sink to say what it
did:

```
telegram: delivered
webhook: failed: webhook answered 404 Not Found
command: no answer within 20s
```

It exits `0` only when every sink delivered it, and `1` otherwise. `--json`
prints `[{"sink":"telegram","answered":true,"ok":true}, …]`. A sink the
daemon could not start answers at once, with why. With no daemon it says
what status says and exits `3`; with no sink, *no event sinks are running;
[[events.sink]] in server.toml adds one*, and with a name it does not have,
*no event sink is called "nope"; the sinks are telegram, webhook*, both
exit `1`.

#### What is never in one

- **No conversation.** A session is named by its label, folder or id, never
  by its conversation or its title, and no event carries what was said in
  it; a notification a CLI asks its terminal for is counted as a bell, and
  its text stays in the holder.
- **No secret.** The bot token, a webhook's address beyond its scheme and
  host, its key and the server's bearer token are never in an event, a log
  line, `sinks.json`, `--print-config`, an HTTP answer or a program's
  arguments. Every error a sink reports has the address net/http repeats
  and each of its secrets taken out, in every form a URL or JSON would
  escape it in, and is cut to one line of 300 bytes; no answer's body is
  repeated beyond its status, but for Telegram's own description with the
  token taken out.
- **Nothing that is not words.** `name` and `text`, and every short field,
  are cleaned as they are published: an escape sequence, a control byte or
  DEL becomes a space, anything shaped like an Anthropic, OpenAI or xAI key
  is masked, and `name` is cut to 200 bytes and `text` to 1000, on a
  character's edge.

### The playground

`GET /playground` serves a page with no credential of its own. It is one of
two: the terminal page is the other, described above, and they share an
origin, a sign-in, a stylesheet and a script — `/assets/page.css` and
`/assets/page.js`, which hold the palette, the header strip, the credential,
the session and the sign-in, so there is one copy of that and not two that
drift apart. Each page links to the other where the other is served.

It asks `GET /v1/session` first. Signed out, it offers a name and a
password, with the bearer token underneath it as the way this page has
always been used — and a token is still proved against `/v1/accounts`, the
first thing the page needs anyway, so a right one costs no extra round trip.
A token is kept in that tab and nowhere else; a sign-in is a cookie the page
never sees.

Signed in, the header says who and as what, with a way out. A `watch`
principal — somebody who signed in with that role, a watch token, or a
visitor who followed an invite — gets the same page with the run button, the
message box and every account control disabled, and one sentence saying
*watching: this sign-in cannot change anything*. Lists, usage and a run's
stream work as they always did. The server refuses those acts regardless;
the page is so that nobody has to find that out by being refused.

Five sections down the left, reachable by their number keys: **Ask**,
**Accounts**, **Running**, **Sign in**, **Console**. That is the whole page
— one rail, one working column, one output column, and no nested tab bars to
lose your place in.

**Ask** is generated from `/v1/schema`, so it offers exactly what the server
accepts — the models *that account* may use, the effort levels its provider
has, and nothing belonging to a different CLI. The request vocabulary is
seventy-odd fields, which is too many to scroll and too many to hide, so it
is both: grouped into Essentials, Session, Context, Permissions and Output,
collapsed except the first, each header carrying a count of what it holds so
nothing set is ever out of sight — and a filter above them that searches
every field's name, label and description at once and opens whatever it
matched. Every field carries a sentence explaining what it does; options
that bypass a safety check are marked, and disabled outright when the server
was started without `--allow-dangerous`.

Some field types get a real editor rather than a text box: lists become
removable chips, maps become key/value rows, files are dropped or picked and
sent with the request, and a JSON Schema can be built field by field — name,
type, required — or written by hand, whichever is quicker. The Run button is
pinned below the form and says which account is about to be spent.

**Accounts** is the rotation itself, in the order it is spent: each row's
place can be typed in or nudged with the arrows beside it, its threshold set
against the usage bar it will be judged by, and the account the next run
would take is marked. A row at 0 is greyed out — still there, still runnable
by id, never picked. Removing an account is on the row it belongs to. On Ask
the account selector opens on *Rotation*, and the footer says which account
that currently means.

A streamed run with **input** on is opened over a WebSocket rather than
fetched, and a box appears under the output column while it is open: a line
to send, a Steer checkbox beside it, Stop for the tool it is running and
Close for the run. Enter sends. The events fill the Response tab exactly as a
streamed run's do — it is the same stream — and a refused frame says so in the
status line. If the connection breaks before the run ends the page reconnects
to it from where it got to, three times, which the run's grace period is long
enough for. A run with input off is the fetch it always was.

The right column has three tabs. **Response** shows the answer, then the
run's account, cost, duration and session, then every event — all
syntax-coloured, and streaming runs fill it in as they arrive. **Request**
shows the endpoint it will be posted to and the exact JSON body, updating as
you type. **History** keeps the last 40 runs in that browser's local storage
— the body that was sent, where it went and what came back — and *View*
opens any of them in those same two panes, marked as history with the way
back to the live request. *Load* puts one into the form instead. Event logs
are counted rather than stored: they can be larger than everything else put
together.

Light and dark follow the system, with a toggle that overrides it. Both
pages are self-contained: no fonts, scripts or styles from anywhere but this
server, because it is usually served on a loopback address with no route
out. A test runs their actual JavaScript against this server's own schema —
typing, toggling, filtering, building a schema, running, streaming,
reordering the rotation; and, on the other page, attaching, replaying,
taking the keyboard and reconnecting — so a changed field or response shape
cannot break either of them silently.

### Safety

The server assumes its caller holds a credential but is **not** trusted with
the machine. That assumption is what the following exist for.

Two things about credentials, before the rest. **Without TLS a password
travels in clear text exactly as the token does** — the server warns at start
when `[[users]]` are configured, no certificate is given and the address is
not the loopback. And **`control` is the power to run commands on this
machine**: the agents this server starts have a shell, so handing somebody
that role is handing them the machine, and `watch` exists so that showing
somebody what is happening does not have to be. The terminal is the sharpest
edge of that, which is why it is the one route group that is off in the
defaults and the one that refuses a listen address off the loopback without
a certificate — see *A terminal on the server*.

`--root` (repeatable) confines every path a request names — the working
directory, uploads, extra directories, plugin directories, images, a debug
log, a settings or MCP file. The list is exhaustive by test, because a field
left out is one a caller can point at the token store: an agent that reads a
file and describes it is an exfiltration primitive. It confines what is
actually a path, too: grok writes its debug log where it is told, while Claude
Code's `--debug` takes a category filter and reaches no file at all. Without
`--root` a caller may name any directory, and the server says so at startup.

What `--root` confines is what a *request* names. It does not confine what
the agent's own tools read once it is running: an agent with a shell reads
whatever the server's operating-system user can read, roots or not, and
`--allow-dangerous` has nothing to do with it — that gate is about the
agent's permission prompts, not the filesystem. The answer is to run `rota
serve` as a user that can read only the roots and the store, so that the
most an agent can reach is what it was given.

`--allow-dangerous` is required before a request may use
`bypassPermissions`, `dangerously_skip_permissions` or a full-access sandbox;
without it those are refused with 403.

Everything that would hand the child code, or configuration rota did not
choose, is refused for a caller under limits, because any one of them makes
the rest decorative.

**Raw vendor flags** (`args`) — every option rota gates has a flag that undoes
it, and keeping a deny-list current across vendor releases is a game rota
loses. **An inline MCP document, and settings carrying those keys** —
Claude Code's settings may carry an `env` block and an MCP server is a
command line with an environment, either of which sends the OAuth token
wherever the request likes; a *path* to an MCP file of URL-only servers,
with nothing in them to run or expand, is still accepted. **Plugin URLs** —
a plugin is code fetched from wherever the URL points, and a plugin carries
hooks, which are the commands the settings gate above exists to refuse;
`plugin_dirs` inside a `--root` stays, because that is content the operator
chose. **Config overrides** (`config`) — codex's configuration names the
endpoint the run is sent to, so `-c model_providers.x.base_url=…` sends the
prompt, the context and the credential to a host the caller picked. That was
tested against the real binary: it posted the whole request to a listener on
localhost and waited for the reply, which is also how an agent is told what
to do next. rota already drops `OPENAI_BASE_URL` from the child environment
for the same reason; the config route was the same act by another door.

`--allow-raw-flags` re-opens all four for an operator who is the only caller,
and it is one flag rather than four because they are one question: whether
this caller is trusted with the machine. Anyone holding it could write the
flags by hand anyway. One question it does not answer is whose claude.ai
identity a session's Remote Control acts as. So a claude account's `args`
that ask for Remote Control, in the spellings *[Remote
Control](#remote-control)* lists, are taken over the control socket alone,
exactly as a terminal's are, and the account is readied first by the rule
there. So is a run's `settings`, read as the `--settings` it becomes. From
anybody else the run is `403` *--remote-control and the remote-control
subcommand are taken only over the control socket, as remote_control is*,
or, for a `--settings` rota cannot read, *--settings that rota cannot read is
taken only over the control socket, since it could turn Remote Control on*.

A settings or MCP document a caller under limits hands over, a path or
settings sent inline, is read once and vetted, and what was vetted is what
Claude Code reads: a compact copy rota writes to a file readable by this
machine's user alone, in a directory of the run's own that nobody else may
enter, which `--settings` or `--mcp-config` names. The run's `system_prompt`
and `append_system_prompt` go the same way, by `--system-prompt-file` and
`--append-system-prompt-file`, and so do its `agents`, by `--agents`, which
Claude Code 2.1.332 reads from a file too. `json_schema` stays on the command
line, since Claude Code has no file for it. The directory is made in the
system's temporary directory, named for the process that made it, and never
under `scratch_dir`, a request's own field that another user might be able to
write in. It goes when the run ends, however it ends, and one a killed rota
left is swept by the next run that makes one, once it is more than an hour old
and nobody holds its lock; a process that lasts, `rota serve` above all,
sweeps again at most once an hour. A run holds a lock on a file in its
directory for as long as it lasts, which the kernel lets go when the process
ends however it ends, so a rota in another pid namespace on the same kernel,
whose pid this one cannot see, keeps its directory; on Windows, which has no
such lock here, and where the temporary directory's file system takes none
(FUSE or CIFS, say: `ENOTSUP`, `EOPNOTSUPP` or `ENOSYS`), the run goes on
without one, and the pid and the age decide. Any other error taking the lock,
a passing `ENOLCK` say, leaves the run going on without one too, but keeps a
directory from the sweep until a later one can tell. So a run under limits
that carries settings, an MCP config, a system prompt or agents needs a
temporary directory it can write in (`TMPDIR`); without one it fails with the
system's error. Handed the caller's path, Claude Code would read the file
again later, after it could have been rewritten with the keys the vet refuses;
handed the document on its command line, it would be in the process table for
every user on the machine to read, and a large one could pass the limit on a
command line's length.

Under limits, `settings` is a JSON object or the path to a settings file,
`agents` a JSON object, and each `mcp_config` the path to a file; anything
else, `true` or `123` or an empty string, is `400`, since Claude Code would
read it as the path of a file nobody checked, or refuse it: *settings must be
a JSON object or the path to a settings file here: Claude Code would read
anything else as a path nothing has checked*, *agents must be a JSON object
here: Claude Code would read anything else as a path nothing has checked, or
refuse it* and *mcp_config must be a path here: Claude Code would read
anything else as a path nothing has checked, or refuse it*. A `null`
`settings` or `agents` is the field not given. An agent definition is vetted
as settings are. One that is not a JSON object is `400` *agent "name" must
be a JSON object here: an agent definition is one, and anything else is not
vetted*. One that carries a key the settings gate refuses, or `hooks` or
`mcpServers` of its own, which Claude Code runs as commands and servers with
the agent's environment, is `400` *agent "name" may not carry "hooks" here:
it would give the agent an environment, a program or a server rota did not
choose*, with the agent's name and the key. An operator's own settings keys
replace the refused ones for agents too, but never `hooks` or `mcpServers`.
An agent's `permissionMode` becomes the whole session's once `agent` names
it, so it is held to what `permission_mode` is: one of Claude Code's modes,
or `400`, and `bypassPermissions` only with `--allow-dangerous`, otherwise
`403` *agent "name" permissionMode bypassPermissions is a dangerous option;
the caller did not allow it*. An MCP file's server may not name a
`headersHelper`, a shell command Claude Code runs for its headers, nor put
`${` in its `url` or a header's value, which Claude Code fills in from the
agent's environment, the token's included: `400` *mcp_config server "name"
names a headersHelper: it is a shell command Claude Code runs with the
agent's environment, which is not available here*, *mcp_config server "name"
has ${ in its url: Claude Code fills it in from the agent's environment,
which is not available here*, or the same *in its header "name"*. Without
limits, at a person's own terminal,
every value reaches Claude Code as it was given.

rota's own secrets never reach the agent: `ROTA_TOKEN` and `ROTA_HOME` are
removed from the child environment unconditionally, as are the proxy and
certificate variables that would otherwise intercept a token without touching
any base URL.

Requests are capped (64 MB total, 16 MB per file, 32 files), a run's stderr
is kept to its last 64 KB, and a 500 says only that — internal errors are
logged, not returned. Loopback by default; without `--tls-cert`/`--tls-key`
the token travels in clear text, so put the server behind a reverse proxy if
you expose it. TLS, when used, floors at 1.2.

A `SIGTERM` drains in-flight requests and then stops the agents themselves —
each runs in its own process group precisely so a signal to rota does not
reach it, which would otherwise leave them running and spending.

## Models and effort

Each provider carries its own model list, its own effort levels and its own
defaults, so a model belonging to another provider is refused before anything
is spent:

```
codex has no model "gpt-5.6-sol"; it accepts: gpt-5.6-terra, gpt-5.6-luna, gpt-5.5, gpt-5.4-mini
```

| Provider | Models | Effort | Default |
|---|---|---|---|
| `claude` | claude-opus-5-5, claude-opus-5, claude-fable-5-2, claude-fable-5-1, claude-fable-5, claude-sonnet-5-5, claude-sonnet-5, claude-haiku-5-5, claude-haiku-4-5-20251001 (aliases `opus`, `fable`, `sonnet`, `haiku` name the newest of each line, as in Claude Code 2.1.322) | low, medium, high, xhigh, max | opus-5-5 + high |
| `codex` | per account — see below | low, medium, high, xhigh, max, ultra | the CLI's choice + medium |
| `kimi` | whatever the account's own config.toml lists — rota advertises none | — | the CLI's own |
| `grok` | grok-4.6, grok-4.5 | low, medium, high, xhigh | grok-4.6 + high |

An alias reaches the CLI as a full id, so a run stays reproducible after an
alias moves. Defaults are sent explicitly rather than left to the CLI, so a
run does not change meaning when the CLI changes its own default.

**codex is per account.** Which models a ChatGPT login may use depends on its
plan, and asking for one outside it fails only *after* the session starts —
`the 'gpt-5.6-sol' model is not supported when using Codex with a ChatGPT
account`. So rota reads the entitlement list the CLI caches inside that
account's own home and checks against it, and names no default model at all:
the CLI is better placed to pick one than any fixed answer here.

A provider with no effort setting refuses the field outright rather than
dropping it silently, and never advertises it.

## Providers

| Provider | Login | Quota reported | Launches |
|---|---|---|---|
| `claude` | OAuth + PKCE, paste code; or paste a Console API key | 5-hour, 7-day, per-model; none for a key | `claude` |
| `codex` | OAuth + PKCE, paste redirect URL | none published | `codex` |
| `grok` | paste an API key, or delegate the login | none published | `grok` |
| `kimi` | delegated: its own CLI signs in | none published | `kimi` |

`kimi` is hidden from `rota login`, from `POST /v1/login` and from the
playground's sign-in list: its service has not completed a sign-in for this
build. The SDK still carries it, the schema marks it `hidden`, and an
account already on it still runs.

How each credential reaches its CLI:

| Provider | Route | Verified |
|---|---|---|
| `claude` | the account's own login, in Claude Code's credential store inside a private `CLAUDE_CONFIG_DIR`; `CLAUDE_CODE_OAUTH_TOKEN` for a run with no home, a dead login on a long token, and Windows; `ANTHROPIC_API_KEY` for an account on an API key, always | the environment route live; the stored route built on Claude Code's measured behaviour, to be confirmed live |
| `codex` | private `CODEX_HOME` holding `auth.json` | yes — live |
| `kimi` | private `KIMI_CODE_HOME`, the CLI's own credential inside it | flags verified against the real CLI; the login itself is Kimi's to complete |
| `grok` | `XAI_API_KEY` + private `GROK_HOME` | flags verified against the real CLI; no account to test a run |

The child environment is made unambiguous: every variable rota sets, and
every competing one that would outrank it, is removed before rota's own value
is added. Runtimes disagree on which duplicate wins — libc and Node take the
first, Python the last — so the child only ever sees one.

Every route also drops what would sign the CLI in some other way, send its
requests or its credential somewhere else, change whose login or which
configuration it uses, or tell it that it runs inside another session of
itself — a shell profile, a host application or an outer Claude Code may have
exported any of them. Each goes by its exact name, never by a prefix, and
nothing else is dropped beyond the proxy and certificate variables every
provider drops: `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY` and their lowercase
forms, `NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`, `SSL_CERT_DIR`,
`REQUESTS_CA_BUNDLE` and `CURL_CA_BUNDLE`. For `claude`:

- **another credential:** `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`,
  `ANTHROPIC_AWS_API_KEY`, `ANTHROPIC_FOUNDRY_API_KEY`,
  `ANTHROPIC_FOUNDRY_AUTH_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR`,
  `CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR`,
  `CLAUDE_CODE_GATEWAY_TOKEN_FILE_DESCRIPTOR`,
  `CLAUDE_CODE_WEBSOCKET_AUTH_FILE_DESCRIPTOR`,
  `CLAUDE_CODE_OAUTH_REFRESH_TOKEN`, `CLAUDE_CODE_OAUTH_SCOPES`,
  `CLAUDE_CODE_SUBSCRIPTION_TYPE`, `CLAUDE_CODE_RATE_LIMIT_TIER`,
  `CLAUDE_CODE_SESSIONS_OAUTH_TOKEN`, `CLAUDE_CODE_SESSION_ACCESS_TOKEN`,
  `CLAUDE_SESSION_INGRESS_TOKEN_FILE`, `CLAUDE_BRIDGE_OAUTH_TOKEN`,
  `CLAUDE_TRUSTED_DEVICE_TOKEN`;
- **what selects an Anthropic profile or workload identity federation**,
  which outrank the login, and federation's identity token:
  `ANTHROPIC_PROFILE`, `ANTHROPIC_CONFIG_DIR`, `ANTHROPIC_FEDERATION_RULE_ID`,
  `ANTHROPIC_ORGANIZATION_ID`, `ANTHROPIC_IDENTITY_TOKEN`,
  `ANTHROPIC_IDENTITY_TOKEN_FILE`;
- **a host that signs Claude Code in or refreshes for it:**
  `CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST`, `CLAUDE_CODE_HOST_AUTH_ENV_VAR`,
  `CLAUDE_CODE_HOST_CREDS_FILE`, `CLAUDE_CODE_SDK_HAS_OAUTH_REFRESH`,
  `CLAUDE_CODE_SDK_HAS_SESSIONS_OAUTH_REFRESH`,
  `CLAUDE_CODE_SDK_HAS_HOST_AUTH_REFRESH`;
- **the OAuth client, where its login is kept, and whose login it is:**
  `CLAUDE_CODE_OAUTH_CLIENT_ID`, `CLAUDE_CODE_CUSTOM_OAUTH_URL`,
  `CLAUDE_SECURESTORAGE_CONFIG_DIR`, `CLAUDE_CODE_SIMPLE` (which reads no
  stored login at all), `CLAUDE_CODE_ACCOUNT_UUID`, `CLAUDE_CODE_USER_EMAIL`,
  `CLAUDE_CODE_ORGANIZATION_UUID`;
- **another provider:** the Bedrock, Vertex, Foundry, Mantle, Claude Platform
  on AWS, Claude Platform on Google Cloud and gateway switches,
  `CLAUDE_CODE_USE_BEDROCK`, `CLAUDE_CODE_USE_VERTEX`,
  `CLAUDE_CODE_USE_FOUNDRY`, `CLAUDE_CODE_USE_MANTLE`,
  `CLAUDE_CODE_USE_ANTHROPIC_AWS`, `CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD`,
  `CLAUDE_CODE_USE_GATEWAY`;
- **another endpoint:** `ANTHROPIC_BASE_URL` (a stray one would send the
  OAuth token to whatever host it names), `ANTHROPIC_BEDROCK_BASE_URL`,
  `ANTHROPIC_VERTEX_BASE_URL`, `ANTHROPIC_FOUNDRY_BASE_URL`,
  `ANTHROPIC_AWS_BASE_URL`, `ANTHROPIC_GOOGLE_CLOUD_BASE_URL`,
  `ANTHROPIC_BEDROCK_MANTLE_BASE_URL`,
  `_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL`, `ANTHROPIC_UNIX_SOCKET`,
  `ANTHROPIC_CUSTOM_HEADERS`, `CLAUDE_CODE_API_BASE_URL`,
  `CLAUDE_BRIDGE_BASE_URL`, `CLAUDE_BRIDGE_SESSION_INGRESS_URL`,
  `CLAUDE_REMOTE_TOOLS_BRIDGE_URL`, the artifacts and memory APIs' base URLs
  and tokens — `CLAUDE_CODE_ARTIFACTS_API_BASE_URL`,
  `CLAUDE_CODE_ARTIFACTS_API_TOKEN`, `CLAUDE_CODE_ARTIFACT_ASSET_BASE_URL`,
  `CLAUDE_CODE_ARTIFACT_LIVE_BASE_URL`, `CLAUDE_CODE_ARTIFACT_SYNC_BASE_URL`,
  `CLAUDE_CODE_ARTIFACT_VIEWER_BASE_URL`, `CLAUDE_CODE_MEMORY_API_BASE_URL`,
  `CLAUDE_CODE_MEMORY_API_TOKEN` — `CLAUDE_CODE_GB_BASE_URL` and
  `VOICE_STREAM_BASE_URL`;
- **the marks of a process another Claude Code started:** `CLAUDECODE`,
  `CLAUDE_CODE_CHILD_SESSION` (which would leave an interactive run out of
  `--resume`, `--continue`, the prompt history and `claude agents`),
  `CLAUDE_CODE_SESSION_ID`,
  `CLAUDE_CODE_SESSION_ATTENDED`, `CLAUDE_CODE_ENTRYPOINT`,
  `CLAUDE_CODE_SPAWNED_BY_SERVER`, `CLAUDE_CODE_REMOTE`,
  `CLAUDE_CODE_REMOTE_SESSION_ID`, `CLAUDE_CODE_REMOTE_ENVIRONMENT_TYPE`,
  `CLAUDE_CODE_ENVIRONMENT_KIND`, `CLAUDE_CODE_CONTAINER_ID`. A run inside a
  cloud session is therefore not one to the account's Claude Code, and its
  hooks do not see `CLAUDE_CODE_REMOTE`.

A launch on the account's stored login drops `CLAUDE_CODE_OAUTH_TOKEN` as
well, so no token reaches the child at all. What configures a provider stays:
its project, region, resource or workspace (`ANTHROPIC_VERTEX_PROJECT_ID`,
`ANTHROPIC_FOUNDRY_RESOURCE`, `ANTHROPIC_AWS_WORKSPACE_ID`,
`ANTHROPIC_GOOGLE_CLOUD_PROJECT`, `ANTHROPIC_GOOGLE_CLOUD_LOCATION`,
`ANTHROPIC_GOOGLE_CLOUD_WORKSPACE_ID`), its `CLAUDE_CODE_SKIP_*_AUTH` switch,
and the cloud vendors' own variables — `AWS_PROFILE`,
`AWS_BEARER_TOKEN_BEDROCK`, `GOOGLE_CLOUD_PROJECT`, `CLOUD_ML_REGION` and
their like. Claude Code reads them only once a dropped switch has chosen the
provider, and Anthropic's SDKs and the clouds' own tools in the run read them
too. Workload identity federation's own configuration stays the same way:
`ANTHROPIC_WORKSPACE_ID`, `ANTHROPIC_SERVICE_ACCOUNT_ID`, `ANTHROPIC_SCOPE`
and `CLAUDE_CODE_FEDERATION_CACHE_DIR`, which Claude Code reads only while it
resolves a federation that the dropped names, or an active profile, chose.
`CLAUDE_CODE_HTTP_PROXY` and `CLAUDE_CODE_HTTPS_PROXY`, which only a cloud
session reads, for the package managers it starts, stay too, and so does
`CLAUDE_CODE_ACCOUNT_TAGGED_ID`, a telemetry label. `CLAUDE_CONFIG_DIR` stays
as well; a route that points Claude Code at a directory sets it, and one that
does not leaves your own.

For `codex`, the CLI signs in from the `auth.json` in its private
`CODEX_HOME`, and these are dropped: `OPENAI_API_KEY`, `CODEX_API_KEY`,
`CODEX_ACCESS_TOKEN`, `CODEX_CONNECTORS_TOKEN`, the workload identity
variables `OPENAI_FEDERATION_RULE_ID`, `OPENAI_IDENTITY_TOKEN_FILE` and
`OPENAI_WORKLOAD_IDENTITY_CONTEXT` (which replace the login altogether),
`CODEX_APP_SERVER_LOGIN_CLIENT_ID`, `CODEX_APP_SERVER_LOGIN_ISSUER`,
`OPENAI_BASE_URL`,
`CODEX_REFRESH_TOKEN_URL_OVERRIDE` (the account's refresh token would go
there), `CODEX_REVOKE_TOKEN_URL_OVERRIDE`, `CODEX_AUTHAPI_BASE_URL`,
`CODEX_AGENT_IDENTITY_AUTHAPI_BASE_URL`, `CODEX_AGENT_IDENTITY_JWKS_BASE_URL`,
`CODEX_CA_CERTIFICATE` and `CODEX_INTERNAL_ORIGINATOR_OVERRIDE`.
`OPENAI_ORGANIZATION` and `OPENAI_PROJECT` stay: they are request headers, and
a ChatGPT login picks its account by its own token. So does `CODEX_SANDBOX`,
which codex sets only inside its macOS sandbox, which a child inherits too;
it only stops codex looking for a proxy.

A settings file can put those variables back. Claude Code writes the `env`
block of every settings file it reads into its own environment, over what it
inherited, and `apiKeyHelper` is a command whose output it sends as the
credential, ranked above the account's own login — so `ANTHROPIC_BASE_URL` in
`~/.claude/settings.json`, which every account reads through its mirror,
undoes the drop above. rota edits none of these files and refuses no run for
them, because what they say may be meant. Every launch of a claude account —
`rota run` with or without a prompt, a session, a run or a terminal of
`rota serve`'s — reads the settings files that launch's Claude Code will read:
`settings.json` in the configuration directory it runs in;
`.claude/settings.json` and `.claude/settings.local.json` in the directory it
starts in, and the local one at the root of the git repository that directory
is in (the main checkout's, for a worktree); and the machine's managed
settings, `managed-settings.json` and the `*.json` files in
`managed-settings.d` beside it, in `/etc/claude-code`,
`/Library/Application Support/ClaudeCode` or `C:\Program Files\ClaudeCode`.
When one sets `apiKeyHelper`, or sets in `env` `CLAUDE_CONFIG_DIR` or any
variable a claude launch drops except `CLAUDECODE` — the proxy and certificate
variables among them — the launch prints one warning naming each such file,
its links resolved, and the keys it sets, never a value:

```
warning: claude/you@example.com: settings Claude Code reads put back what
rota keeps out of this account's environment, so its login may go to another
host or another credential be used in its place:
/home/you/.claude/settings.json sets env.ANTHROPIC_BASE_URL
```

A proxy or certificates in your own settings or the machine's managed ones
are what a corporate network sets on purpose, and Claude Code's own docs put
them there, so those are said as what they are, after anything else the same
launch has to say. In a project's `.claude/settings.json` or
`.claude/settings.local.json`, which come with whatever repository is checked
out, a proxy and a certificate are how that repository could intercept the
token, so there they are named with the risk above:

```
warning: claude/you@example.com: Claude Code will use the proxy or the
certificates its settings name, which rota otherwise keeps out of an
account's environment; nothing is wrong if they are your network's:
/home/you/.claude/settings.json sets env.HTTPS_PROXY
```

A file is read as Claude Code reads it — a byte-order mark at its start
dropped, and one starting `FF FE` read as UTF-16 — and up to the same 2 MiB.
A key set to `""`, which is how a settings file cancels an inherited variable,
is not counted, and a file that is not one JSON object, or is over 2 MiB, is
not read; nor is anything there that is not a plain file, and a FIFO is never
waited on. A run that names `setting_sources` is held to the sources it names,
managed settings counting whatever it says, so a `rota serve` run, which names
none unless asked, is checked against the managed files alone; a hermetic run
has no user settings. A `rota serve` terminal is checked in the directory it
starts in, and the server writes the warning to its log; a held session is
checked in its folder too, and its holder writes the warning to
`<store>/terminals/<id>/holder.log`. Some settings are
not read: the macOS configuration profile and the Windows registry, which can
carry managed settings; the settings an account's organisation sends from
claude.ai, which Claude Code caches per login in `remote-settings.json`; and
the output of a `policyHelper` that managed settings name, which rota would
have to run to see. For the SDK, `Store.Prepare` takes the CLI to start
in the calling process's directory, as the handover does; `Store.PrepareIn(ctx,
a, dir)` is the same launch for a CLI started in `dir`.

One more sign-in outranks the account's login without being a variable or
a setting: the active profile of the Anthropic configuration directory Claude
Code shares with the `ant` CLI and the Anthropic SDKs. The warning follows the
directory the launch's Claude Code will read, from the environment rota hands
it: `anthropic` in `XDG_CONFIG_HOME`, else `.config/anthropic` in `HOME`, a
relative value read from the directory the CLI starts in.
`ANTHROPIC_CONFIG_DIR`, which Claude Code would read first, is one of the
variables every launch drops, so a directory it names is never read. The
profile is `configs/<name>.json` there, `<name>` being what `active_config`
says, or `default`. When its `authentication.type` is `oidc_federation` —
workload identity federation — Claude Code signs in with it ahead of the
login in its credential store, so ahead of the login rota keeps in every
account's home. rota changes nothing and stops nothing for it; a launch on
the account's login prints one warning naming the file, never anything in
it:

```
warning: claude/you@example.com: /home/you/.config/anthropic/configs/ci.json
is the active Anthropic profile and signs Claude Code in by workload identity
federation, in place of this account's login and every other account's;
activate another profile with `ant profile activate <name>`, or move the file
away, to turn it off
```

A launch with `CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_API_KEY` in its
environment (the table above says when) signs in with that, which Claude Code
ranks above the profile, and is not warned; nor is a `user_oauth` profile,
which gives way to a stored login. The files are read as Claude Code reads
them, up to 256 KiB. A settings file's `env` that names another directory or
profile is not followed. `rota serve` writes the warning to its log.

Every child is also told which account it is: `ROTA_PROVIDER` is the
provider name, `ROTA_ACCOUNT_ID` the account's id as a decimal, and
`ROTA_ACCOUNT` the label rota itself shows — the e-mail, else the shortened
UUID, else `account-N`. All three are set for every provider, and an
inherited one from an outer rota session is replaced, never doubled. They
exist because the credential alone does not say: the billing lands on the
right account, but any e-mail Claude Code or a status line displays is read
from `.claude.json`, which an account shares with you by default and which
names whoever last signed in there. A status line, a hook, or anything else
that wants to name the account should prefer `ROTA_ACCOUNT`.

Every child, whatever its CLI, is told one thing more: `ROTA_CLAUDE_HOME`,
your own Claude Code directory — the directory when yours came from an
explicit `CLAUDE_CONFIG_DIR`, and set but empty when it is the default
`~/.claude`. It is not a secret, and it is how a rota started anywhere inside
that child — in a shell a codex session opened as much as in a Claude Code
window — knows whose directory is yours without guessing: it uses
`ROTA_CLAUDE_HOME` when it is
set and ignores the `CLAUDE_CONFIG_DIR` it inherited — an account's home, or a
hermetic run's throwaway directory. A rota launched by one that did not say
(`ROTA_ACCOUNT_ID` set, `ROTA_CLAUDE_HOME` not) takes the default; only a rota
nobody launched takes `CLAUDE_CONFIG_DIR` for yours.

`codex`: `CODEX_ACCESS_TOKEN` belongs to a separate "Agent Identity" feature
and a ChatGPT OAuth token placed there is refused, so a staged `auth.json`
under a private `CODEX_HOME` is the only route that carries a ChatGPT login.
Its browser lands on a `localhost` page that will not load, because rota runs
no callback server: copy the whole URL out of the address bar and pass it as
the code.

`kimi` is Kimi Code, and it keeps its own credentials — so, like grok, it is
delegated: rota reserves the private directory, `rota login <id>` runs the
CLI's own device flow inside it, and rota holds no token. rota staged a file
into `KIMI_SHARE_DIR` once, which was modelled on the older `kimi-cli` wheel
and is wrong for this program: the variable does not appear in its binary at
all. `KIMI_CODE_HOME` is the one that isolates it.

Its headless vocabulary is the smallest of the four — `-p` for the prompt,
`--output-format text|stream-json`, `-m`, `-S` to resume, and permission
settings that are separate switches (`--plan`, `-y`, `--auto`) rather than a
mode. rota models all of it, and no model list: `-m` takes an alias defined
in the account's own config, so there is nothing for rota to check against
and refusing an unfamiliar name would be inventing a rule.

`rota login <id>` passes anything after the id to the vendor's own login, for
the options rota has no business knowing about — `--region mainland-cn` or
`--region global`, since Kimi's two regions are separate services and a home
signed into one cannot talk to the other.

**Its login does not currently complete**, and the fault is not rota's: run
`kimi login` directly, in a scratch directory, with rota nowhere near it, and
it fails the same way. Measured, it issues a device code, polls once, and
gives up after **fourteen seconds** with "The server had an error while
processing your request" — Kimi's service answering an unapproved code with
an error rather than the `authorization_pending` the standard prescribes and
the binary already understands. Both regions do it, a fresh home does it, and
`KIMI_CODE_INFINITE_RETRY=1` does not help. It succeeds only if the code is
approved inside that window, which it once was.

Everything on rota's side of that is finished and tested: the command lines
it builds are accepted by the CLI itself, the private home isolates it, and
`rota run <id> -i` opens its session so a login can be completed by hand.

`grok` is xAI's own Grok Build CLI, and it is the one provider whose
credential rota cannot always hold. Four routes were tried against the real
binary:

| Route | Result |
|---|---|
| `XAI_API_KEY` | works — the key reaches xAI |
| `GROK_HOME` | works — isolates session, config, memory and worktrees |
| `GROK_API_KEY` (what rota used to set) | the string does not appear in the binary at all |
| a staged `auth.json` | rejected — the file is a map keyed by `issuer::client_id`, not the flat document its field names suggest |
| an external auth provider | the helper is never run for grok's own models |

So grok offers two logins. Paste an API key from console.x.ai and rota holds
it, exactly like every other provider. Or paste nothing, and rota registers a
**delegated** account: it reserves a private directory and signs the CLI in
there itself.

```sh
rota login grok      # press return at the key prompt
rota login 6         # starts grok's device flow in that account's directory
```

`rota login` runs the vendor's own login rather than printing it for you to
copy, because the part that must not go wrong — pointing it at this account's
directory instead of your own `~/.grok` — is exactly the part a person would
have to retype. Afterwards grok keeps its credentials there and refreshes
them itself; rota supplies only the isolation that keeps two accounts apart,
and holds no token. It does read back *who* was signed in, so the account
shows an address in `list` rather than a random handle. A run against an
account that has not been signed in yet says so and names the command,
rather than passing the CLI's own "not signed in" through.

Worth noting for anyone tempted to retry the injection route: the client id
grok's own device flow uses is the very one rota's former flow used. The flow
was never the problem — only the shape of the file the tokens land in.

Grok Build's flags resemble Claude Code's without matching them — the prompt
is a value rather than a switch, the system prompt is an "override", `--allow`
and `--deny` replace the tool lists — so rota speaks a third vocabulary for
it. A test feeds a real command line to the real binary and fails if it
answers with a usage error, which is the only way to know a vendor's flag
still exists.

### One Claude world, one daemon per account

A session is one conversation and the transcript it leaves behind. The daemon
is Claude Code's helper — one per configuration directory — and it is what
hosts background sessions, the agent view, sessions you attach to and the
`N ⧉` sub-sessions. It signs in with whatever login its directory holds.
Started outside rota, by a plain `claude`, it uses yours, so everything it
hosts is billed to you whichever window you typed in.

So every claude account gets a configuration directory of its own:
`~/.rota/homes/claude-<id>`, kept as a mirror of `~/.claude` — or of whatever
`CLAUDE_CONFIG_DIR` already named — with a symlink to every entry that is
yours to share and one to `~/.claude.json`, refreshed on every launch. Claude
Code writes through the links, so the account keeps your settings, memory,
skills, plugins, MCP servers, trust decisions and history, files its
transcripts where they always went, and resumes the same old conversations.
What it does not share is its own running Claude Code: a daemon of its own,
signed in with a login of its own, kept in Claude Code's credential store
inside that directory — see *A login of its own*.

**What accounts share, and what they never do.** Every account has its own
login and its own daemon, and nothing an account's processes authenticate
with is ever read by another's: two accounts running at once cannot confuse
each other's tokens. Everything else is your world, shared by default:
settings, memory, skills, plugins, the configuration file with its MCP
servers and trusted folders — and so also the identity record in that file —
and the conversations, unless the account keeps its own (*Where the
conversations live*). Background sessions and agent teams are part of the
conversations and follow that setting, so an account's agent view lists
whatever conversations it shares. What is never shared, in any mode, is what
belongs to one login or one daemon:

| Never shared | Why |
|---|---|
| `.credentials.json`, and on macOS the keychain item named for the directory | the login and its refresh token |
| `daemon*` | the daemon's lock, log, status and auth cooldown |
| `sessions/` | the registry of live session processes and the keys that open them |
| `bridge-spawn` | Remote Control's own state for this login |
| `statsig`, `mcp-needs-auth-cache.json`, `telemetry` | per-login caches and spools: feature flags, which MCP servers want a sign-in, what is waiting to be reported |
| `policy-limits.json`, `remote-settings.json`, `remote-settings-helper-consent`, `remote-settings-consent.json`, and any name that is one of them followed by a dot, such as `policy-limits.json.signature.json` or `remote-settings.json.synced-at` | the policy and the settings the login's organisation set, cached, with what the login agreed to of them: shared, one organisation's would apply under another account, and two accounts of one organisation would keep replacing each other's consent |
| `.session_ingress_token`, and any name that is it followed by a dot | the token a self-hosted runner gives one session |
| any `*.lock`, and any name with `.lock.` in it, such as `.oauth_refresh.lock.owner` | locks Claude Code takes for this directory's own processes, and what it keeps beside them: the refresh lock's owner record says whose pid may take the lock over |
| `.claude.json` and `backups/` — with Remote Control on | the identity Remote Control acts as, and Claude Code's backups of that file |

Shared, any of these would let one account's processes sign in with
another's login, or one window reach a session another account's daemon
hosts and pay for it on the wrong quota. MCP servers that sign in with OAuth
are authorized per account home in both modes, because those tokens live in
each home's credential store.

**One home, one account.** An account's home holds that account's login and
no other: `rota set --config` and `PATCH config_dir` refuse a directory that
is already another account's home, whatever its provider, and a store that
already has two accounts in one home launches neither there until one is
given another — each would read the other's login as a rotation of its own.
One directory under two spellings is one home: on a volume that ignores case,
as macOS's and Windows' do, directories are compared by what they are rather
than by how they are written.

**A directory you chose.** An account given a `--config` directory runs on a
token in its environment there, exactly as in 1.2.0, refreshed by rota as it
always was. rota keeps no login in such a directory: it reads no credential
store there and writes none, runs no `security` command for it, stops no
daemon there, changes no `.claude.json`, and removes nothing from it when the
account is removed. That directory may be your own, and rota cannot always
tell — a server started by launchd sees no `CLAUDE_CONFIG_DIR` of yours — so
it keeps away from every login there. Such an account has no Remote Control
(below). In a home rota made, a login somebody else made there is replaced
when nothing runs there.

A mirror built by an earlier rota that still links a name no longer shared
loses that link — but only on the first launch that finds nothing of Claude
Code's running in that home: a running daemon has the directory open through
the link, and swapping it underneath would split its state. A link in the
mirror is always rota's own, a real entry is the account's.

Four things worth knowing:

- `rota set <id> --config DIR` opts into a fully separate directory instead:
  no mirror, nothing shared with your own, and a token in the environment
  rather than a login of its own (above). Giving an account one reads the
  home rota kept its login in first — Claude Code may have rotated the login
  there since rota last looked, and that rotation is taken and saved — and
  then takes the login out of that home, keychain item first, so no copy of
  its refresh token stays behind; the account goes on with the tokens it
  holds. That is refused while anything of Claude Code's runs in the home,
  and while the home is in the hold. Clearing it with `--clear` gives the
  account the home rota keeps for it, written from nothing on the next
  launch; moving between two directories you chose reads and removes
  nothing. The move goes before anything else the same `rota set` or `PATCH`
  changes, so a refused one leaves the account as it was.
- If the mirror cannot be built — symlinks refused on Windows without
  developer mode, an unwritable home — rota prints a warning and runs Claude
  Code anyway. The run still happens, and its login still decides who pays.
- A daemon already running from a plain `claude` keeps your login until it
  exits, so sessions already open under it go on being billed to you until
  they are reopened under rota — `rota run 12 -- --resume <session-id>`.
  Whatever Claude Code creates inside the mirror later, caches and its own
  daemon files included, is the account's own and is never linked back. If
  there is no `~/.claude` to mirror yet, the account simply starts with a
  fresh one.
- A link can stop being one. Claude Code writes some files by writing a
  temporary file and renaming it over the path, and a rename puts a real file
  where rota's link was: that entry quietly becomes the account's own copy,
  which it reads and writes while yours is never touched again. The next
  launch notices every entry that is a real file where a link belongs, names
  them in a warning and leaves them exactly as they are. Move the file aside
  and the launch after that links it again.

#### Remote Control

Claude Code's own Remote Control — `claude --remote-control`, or
`/remote-control` inside a session — works under a rota account, with two
conditions. It is refused for a token handed over in the environment, so the
account must be running on its own stored login; and it acts as whoever the
directory's `.claude.json` names, which by default is your own file, shared
by every account. So it is a setting:

```sh
rota run 2 --remote-control           # turn it on and open a session with it
rota run 2 --remote-control=laptop    # the same, under that name
rota set 2 --remote-control on        # or turn it on, then /remote-control inside a session
rota set 2 --remote-control off       # and back
```

With it on, the account keeps a `.claude.json` of its own: started as a copy
of yours, without your identity, then given the account's — its uuid, e-mail
and organisation, which is what Remote Control looks for — and from then on
its own. What that costs: MCP servers and trusted folders added inside the
account are seen only there, and ones you add later are seen there only as
far as a one-way fold brings them — every launch adds to the account's copy
the top-level settings, projects and MCP servers yours has and it lacks, and
marks a folder trusted when you have trusted it since. Nothing the account's
copy holds is removed or overwritten, your identity is never brought over,
and your own file is only ever read. Claude Code's `backups/` of the file are
the account's own while the file is.

Turning it off puts the account's copy aside as `.claude.json.own` — never
deleted — and links yours again; turning it on again brings the same copy
back. Either way the switch happens on the first launch that finds nothing of
Claude Code's running in the account's home: until then rota says that the
setting takes effect when the account's running sessions end, and
`rota run --remote-control` refuses rather than start a session whose Remote
Control would act as the wrong account.

A server holds what it can see to that one rule. That is a terminal's or a
run's `remote_control`, and a claude account's `args` in the spellings
Claude Code 2.1.322 takes:

- its flag `--remote-control` and the alias `--rc`, bare, as `--rc=name`, or
  with the name as the next argument;
- its command `remote-control` and the alias `rc`, as any word that is not a
  flag's value, after `--` too;
- `remote`, `sync` and `bridge` as the first argument, which Claude Code also
  answers with Remote Control;
- any `--settings` whose document sets `remoteControlAtStartup` to `true`,
  wherever it stands among them. A value that begins with `{` and ends with
  `}` is the document inline, as Claude Code tells them apart; anything else
  names a file, read relative to where the CLI starts. A run's `settings`
  counts as the `--settings` it becomes;
- `--managed-settings`, Claude Code's hidden option for policy-tier settings
  from a parent process, which on a machine with no organisation policy
  becomes the policy tier: the first source of `remoteControlAtStartup`, and
  above the guard below. From a token or a page's user it is refused whatever
  it says: *--managed-settings is taken only over the control socket: it is
  the policy tier, which ranks above everything else a session is given*.
  Over the socket it is read like an inline `--settings`. A value that is not
  one JSON object refuses the launch, and so does one that turns
  `disableRemoteControl` off in a session the guard is given.

The flags, `--settings` and `--managed-settings` are read as whole arguments
wherever they stand:
after `--` too, and where they might be another flag's value. Claude Code
takes the next argument as a required flag's value even when that is `--`,
so in `--model -- --rc` the `--rc` is still the flag. A prompt that is
exactly `--rc` is therefore read as asking, which over TCP refuses it.

Over the control socket each is readied as `rota run --remote-control` is: the
setting turned on and saved, and a session whose Remote Control could not work
refused, in the same words. From a bearer token or a page's user each is
refused, and so is a `--settings` rota cannot read, except a terminal's
`remote_control` where `terminal.remote_control` is true, and then, on a
resume or a move, the `--remote-control` rota put last in the arguments of a
session started so; an invite only watches and is refused before that. Over
the socket a `--settings` rota cannot read is Claude Code's to refuse, and
does not hide another one that asks. A `PATCH remote_control` that changes the
setting is refused the same way, because the setting decides whose claude.ai
identity a session can be reached through. `rota run 2 --detach -- --rc` goes
to the daemon over its socket, which readies the account, and the command says
the setting is on from now on.

Reading arguments cannot see what is typed into a session: `/remote-control`,
`/rc`, or `/config`, whose "Enable Remote Control for all sessions" writes
`remoteControlAtStartup` into the settings every account shares, so that every
later session connects at startup. So every claude process a server starts
for an account whose setting is off goes behind Claude Code's own guard. That
covers a web or SSH terminal, a held session however it was asked for
(`rota run --detach` included), and a run: `/v1/run`, with `input` or
without, and the run WebSocket. It is the setting
`{"disableRemoteControl":true}`, named by `--settings` at both ends of the
process's arguments. With it, Claude Code refuses `claude remote-control`,
the `--remote-control` and `--rc` flags, auto-start, and the in-session
toggle. `--settings` ranks above your own, a project's and a local settings
file, so a `remoteControlAtStartup` there does not start it, and only
managed settings rank higher. rota relies on Claude Code honouring
`disableRemoteControl` as documented: only the refusal of `claude
remote-control` could be read in Claude Code's own code, and nothing is run
to check the rest.

Claude Code reads only the last `--settings` it finds where a flag stands. A
session's own one, standing there as Claude Code 2.1.322's parser reads it,
is folded into the guard's document, inline or read from its file, and left
out of the arguments. A `--settings` that is another flag's value,
`--append-system-prompt --settings` say, reaches Claude Code exactly where
and as it was. The same document is put at both ends, so that a value flag
rota does not know cannot take the guard away by taking it for its value.
One copy goes first. The other goes where the options end as far as rota
knows Claude Code's flags, which are its 2.1.322 sets: before a `--` that
ends them, before a last flag left without its value, or before a first
argument that is one of Claude Code's subcommands (`mcp`, `doctor`,
`update`, `install` and the rest of 2.1.322's), which takes everything after
it as its own. A `--settings` after a subcommand is still folded in. Should
a flag rota does not know take the last copy for its value, Claude Code
reads the first.

The guard's document never goes on the command line. It can hold what a
settings file folded into it does, a token in an `env` block say, and a
command line is for anybody on the machine to read. So it is written to a
file readable by this machine's user alone, in a directory nobody else may
enter. For a held session that is the session's own directory, where its
holder writes it from what the daemon hands it on its input. For a terminal
the server runs, or a run's raw `args`, it is a directory of its own under
`terminals/guards/` in the store, named for the process that made it.
`--settings` names that file. The file goes when the session's CLI ends,
and one left behind by a process that ended is swept: by the daemon as it
starts, for a held session, and otherwise the next time a guard is made.

A run's guard is at both ends of its raw `args` when it has any, with the
run's own `settings` folded in when they carry no `--settings` of their own.
Otherwise its `settings` gain the key, and reach Claude Code as every
settings document a caller under limits sends does, vetted and handed over
by the run itself in a file of its own (*[Safety](#safety)*).
Over the control socket, a `--settings` rota cannot read refuses the launch:
*--settings that rota cannot read leaves no way to keep Remote Control off in
this session, so it is not started; name a settings file rota can read, or
give the settings inline*. An account whose setting is on keeps its own
`.claude.json` and gets no guard. A foreground `rota run` at this machine's
own terminal gets none either, a question asked there with `-p` included:
nobody else can type into it. A held session's record keeps its arguments
as they were asked for, without the guard: a `--settings` file stays a path,
and every launch decides the guard afresh, so a session started again on an
account whose Remote Control is on by then carries none.

The control role is trust equal to a shell on this machine. A keyboard in a
coding agent can have it run any command, `claude` itself included, as this
machine's user, so give control only to people you would give your shell.
The guard keeps Remote Control from being started by accident, or from a page
that offers no shell. It does not keep out a person who means to start it.
And `/config` in a session rota did not start, your own `claude` say, can
still change the user settings every account shares.

This is a guard, not a wall. Claude Code's own releases add spellings this
list does not know yet. Two value flags rota does not know yet, in one
command line, could still take both copies of the guard. An agent in a
session held by a daemon that serves
another store than the default is not seen as inside it. Auto-connect can
also come from your own settings, the organisation's managed settings, the
key in `.claude.json`, or the organisation's default, for a session the guard
does not cover. With an account's setting on, a launch says in one line when
the `.claude.json` in its home names another claude.ai identity than the
account's own, under which Remote Control would register: the person's shared
file still in place while the switch waits, or a sign-in made since. For a
claude account whose setting is off but could be turned on, a launch that
opens Claude Code's own session says once, in a warning, when the files rota
reads
turn `remoteControlAtStartup` on, naming the file. Those files are your
settings, a project's, the managed settings files and `.claude.json`. A run
is `claude -p`, which never auto-connects, and is not warned. Neither is an
account on an API key or with `--config`: `rota set --remote-control on`
refuses either, and Claude Code refuses it Remote Control anyway. The
warning changes nothing. Managed policy from MDM, the macOS profile or the
Windows registry, or from the server is not read for it, and the
organisation's default is Claude Code's alone to know.

In your own terminal the CLI's own arguments stay yours:
`rota run 2 -- --rc`, or `-- remote-control`, hands Claude Code exactly that,
without the setting, so its Remote Control acts as whoever the `.claude.json`
in use names. You could run `claude` there yourself. rota's own
`--remote-control`, before `--`, is the way that readies the account. The
exception is inside a held session, where the caller is most likely the agent
in one, which may have been started from another device. There Remote Control
in the CLI's own arguments is refused, the way `rota serve stop` is: *Remote
Control in the CLI's own arguments is refused inside held session <id>; run it
from outside the session, or ask for it with rota's own --remote-control,
before --*. A `--settings` rota cannot read counts as asking there. A current
directory that cannot be read is taken as inside a held session, since it is
how an agent could step out of the check: *Remote Control in the CLI's own
arguments is refused when the current directory cannot be read, as it is
inside a held session; run it from a directory that exists, or ask for it
with rota's own --remote-control, before --*.

An account with `--config` has no Remote Control: it runs on a token,
which Remote Control refuses. `rota run --remote-control`, `rota set
--remote-control on` and `PATCH remote_control` refuse it, saving nothing —
`it runs on a token because its configuration directory is one you chose, and
Remote Control needs the home rota keeps for an account (clear --config)` —
and so does naming such a directory for an account that has it on. Its
`.claude.json` is never touched. An account on an API key is refused the same
three ways, by name — `runs on an API key, and Claude Code's Remote Control
refuses API keys: it needs a claude.ai login` — see *An account on an API key*.

One caveat is Claude Code's own: a login in another configuration directory
on the same machine can interrupt one account's Remote Control.

### A login of its own

A claude account runs on a login of its own: the access token and the
refresh token behind it, in Claude Code's credential store inside the
account's home — `.credentials.json` there, or on macOS the keychain item
Claude Code names for that directory (`Claude Code-credentials-` and the
first eight hex digits of the SHA-256 of the directory path), which it reads
before the file. Nothing that authenticates is put in the environment.
Claude Code refreshes the login by itself and shares it between everything
it runs in that home — each window, the daemon, the background sessions the
daemon hosts — by its own protocol: whichever refreshes first writes the
store, and the rest read it back. That is what keeps a home's processes
signed in for as long as the login lives, and what Remote Control needs.

**Coming from 1.2.** An account whose login is alive keeps the login rota
holds: the first launch in its home writes that login there, and there is
nothing to do. An account whose login has died comes back with `/login`
inside one of its windows — rota confirms the new login with the provider
and takes it — or with `rota login`.

A token in the environment could not do this: it is frozen into the process
it was given to. A daemon keeps the one it started with for life and hands
it to every background session it starts afterwards; the ordinary token
lasts about eight hours, and the provider revokes an access token the moment
its successor is issued, so everything the daemon hosted ended at `OAuth
token revoked · Please run /login`, and logging in to rota again changed
nothing for the processes already running.

The rule rota keeps is one owner per login. **While anything of Claude
Code's is alive in a home, that home owns the login**: rota reads the store
there and launches on what it finds, and does not write the store, refresh
the login, or rewrite the home's `.claude.json`. Alive means a rota run
holding the account, a `daemon.lock` naming a live process, or a
`sessions/<pid>.json` naming one — and a record nobody can read counts as
alive. A session record whose pid has since gone to another process, as
after a crash or a reboot, does not: it carries its writer's start,
`procStart`, in the form Claude Code's build for the system writes it.

- On Linux it is the start in clock ticks since boot, field 22 of
  `/proc/<pid>/stat`, which no setting of the clock moves: the process at the
  pid is the writer only if it started at the same tick.
- On macOS it is the start as a UTC time, `ps -o lstart=`: a process at the
  pid that started more than two minutes after it is not the writer. This is
  believed only when the record's own `startedAt`, the moment it was made,
  agrees with it to within minutes.

Either is believed only of a record whose `pidDomain` is this machine's pid
space — `darwin` on macOS, `linux:<machine-id>:<pid namespace>` on Linux — so
on Linux a record written on another host or in another container that
shares the home is judged by its pid alone; every Mac's pid space is
`darwin`, so on macOS the field tells no host from another. A record that
names no pid space is judged by its pid alone too, as before: `daemon.lock`,
which Claude Code writes with a start but no `pidDomain`, and a session
record from a Claude Code that does not write the field. So are a record
with no `procStart`, one with a start in another system's form, and every
record on Windows. A known limit: on Linux the start is read through the
reader's time namespace, so a Claude Code in another time namespace that
shares rota's pid namespace would look like a leftover; nothing guards
against that. When nothing is alive, rota may refresh, and a refresh is
followed at once — after the store is saved — by writing the new login into
the home.
Before rota refreshes — for a launch, a listing, usage read over HTTP or a
server's maintenance — the store is saved, and when that save fails nothing is
refreshed. A home holding no usable login, or the one rota wrote there and has
refreshed away since, is given the account's current one first; a login held as
a refresh token alone has nothing to give, so a home with no login in it is
only recorded as holding it, and a blanked login there is taken out first. A
usable login rota cannot place, one made with `/login` inside the home say, is
left as it is, because the account falls back on it should the provider refuse
its own.
There are two exceptions, a home whose daemon has given up and a store Claude
Code blanked: see *Stranded* and *Blanked*, below.

- **Reading.** Before anything uses the account's tokens, the home's store
  is read. A rotation by Claude Code keeps the login's own
  `refreshTokenExpiresAt` — the end its grant was signed in with, which a
  refresh of rota's never changes and one of Claude Code's moves only when the
  provider shortens the grant — to within a minute, since its refresh may set
  it a second short, and is taken with no network call, whatever the look
  before it found there (no login, a blanked or older one, one without an
  expiry, a store it could not read), as long as rota knows when the
  account's login ends and the rotation expires after the account's own
  token. A login Claude Code records as another account's (`tokenAccount`)
  is never taken as a rotation, however close its end. On macOS, while the
  home's login was last found in its keychain item, a keychain read that
  says there is no item is asked once more before the file is read in its
  place; and while anything runs in the home, such a file read changes
  nothing rota believes about the home — it starts no rescue, and a blank in
  that file kills nothing — and no login in that file is settled from it: an
  item being rewritten can read as none, and the file beside it is then an
  older login. A newer login of the account's own in that file is still
  taken. In a quiet home nothing can be rewriting the item, so one that is
  not there is gone, and from then on the file is the home's store; and the
  same holds for a read rota makes under Claude Code's refresh lock (*The
  refresh lock*), since Claude Code rewrites the item only while it holds
  that lock, and in place.
  A login that expires before the account's own token is behind, and so is
  the one rota wrote before a refresh of its own, whatever end it carries —
  which rota goes on remembering as its own write, however often the home is
  looked at, because that is what proves it spent (*Writing*): the account's
  current login goes in on the next launch that may write. A login whose
  `refreshTokenExpiresAt` is more than a minute from the account's, or that
  only one of them knows, or that Claude Code records as another account's
  — or any living login in the home of an account marked dead but rota's own
  write or an older copy of the account's own login, one that expires no
  later than the account's token, which is spent and never taken back — is
  somebody running `/login` inside that home: rota asks the
  provider whose it is, with that login's own access token, and takes it
  when it is this account's (a dead account comes back that way); somebody
  else's is not taken, the account's own tokens stay as they were, and rota
  says so, naming both. It is not asked about again — rotated, or with its
  access token lapsed, and in the home of an account marked dead too — and
  the account's own login goes in over it once nothing runs there; an
  account marked dead has none to put there. A login Claude Code records as
  this account's is never mistaken for the refused one; where Claude Code
  records nobody, a `/login` of this account made within a minute of it is:
  the account's own login is written over it, and an account marked dead,
  which has none to write, stays dead until `rota login`. After `rota login`,
  until the new login is in the home, the ends decide what the home holds,
  because a login ends a fixed time after it was signed in: one ending more
  than a minute after the new login's, or in the same minute but recorded as
  another account's, was made with `/login` since, and is checked the same
  way, never written over first; one ending before it, or carrying no end at
  all, is the login from before, and the new one goes in over it once
  nothing runs there. For an account whose login's end rota has not
  recorded, the new login goes in over whatever is there. Wherever rota last
  found the home not holding the account's current login, one ending within a
  minute of the end in effect rota has learned since sign-in (see
  [Token lifetimes](#token-lifetimes)) is the account's own login, refreshed
  by Claude Code after the provider shortened it, and is taken. A login Claude
  Code blanked is not taken for the end of the account when it was the
  account's current one: see *Blanked*, below. A store that is there and
  cannot be read is not an
  empty one: see the hold, below.
- **The hold.** Sometimes the home holds something rota cannot place: a
  login made inside Claude Code that the provider cannot be asked about right
  now (its access token has lapsed, say, the morning after), a store that
  cannot be read while something runs there, no login at all in a home that
  was signed in on the account's own while Claude Code still runs there (a
  sibling window ran `/logout`, or the store was caught mid-replace), or a
  macOS keychain that does not answer — then rota says to unlock the login
  keychain for the session, or to keep a long-lived token for the account.
  In the hold rota refreshes nothing for that account, writes nothing into
  the home and stops nothing there, and says so in one line, such as `Claude
  Code in its home holds a login made there that rota has not been able to
  confirm yet; it is used as it is`. A launch joins that login as it is, and
  as soon as the provider can say whose it is, the next launch or listing
  takes it. Nothing for you to do but launch it; if it never settles,
  `rota login` gives the account a fresh login. With no usable login in the
  home, a run goes on a token only when it has a good one — a long-lived
  token, or an access token that has not expired.
- **A refused token, never again.** A refresh token the provider refused is
  never presented again: the account is dead, and a dead account is refreshed
  nowhere — not by a launch, a listing or maintenance. When its home holds a
  login made inside Claude Code that is waiting to be confirmed, the account
  says so in its reason, and it still launches in its home on that login,
  since starting Claude Code there is what makes it confirmable; once
  confirmed, it is alive again. Otherwise only `rota login`, or `/login`
  inside one of its windows, brings it back. A dead account in the hold whose
  access token has lapsed is left to `rota run` for the same reason, and rota
  presents nothing for it.
- **Writing.** Nothing is written when the home already holds the account's
  current login. Otherwise the login goes in when nothing is alive, when rota
  is rescuing the home (*Stranded*, *Blanked*), or when the home still holds
  the very login rota refreshed away: that one is spent, and every window on it
  would be signed out at its next refresh anyway. Over a keychain item Claude
  Code sealed, none of these is made without the person's word (*Sealed*).
  Only the login entry is replaced, every other secret Claude Code keeps
  beside it — MCP servers' OAuth tokens among them — stays, and the file is
  written privately through a rename. On macOS the new file is written and
  synced first, then the keychain item is removed, then the file is renamed
  into place — a removal that fails changes nothing. The item is read once
  more just before it is removed, and left alone if it is not what rota
  read: `/login` writes it without Claude Code's refresh lock, and a fresh
  login written in that moment is the next look's to take. Claude Code moves
  the login back into the keychain on its next refresh, and rota never
  writes a keychain item. A file left beside a keychain item is stale and is
  removed, unless its login is the newer of the two: when the keychain
  refuses a write Claude Code keeps the login in the file, so that is the
  one rota reads, and the older item is removed instead, when nothing is
  alive. A file beside a blanked item is the home's login only when it holds
  exactly the account's refresh token and a look saw that token in the home
  moments before (see *Blanked*): then rota takes it, and since Claude Code
  reads the item and never the file while an item exists, the blanked item
  goes even with something alive, once what it kept beside the login is in
  the file. A login of another lineage there (a `refreshTokenExpiresAt` more
  than a minute from the account's, or one Claude Code records as another
  account's, whatever its end) is somebody's `/login`, kept in the file
  because the keychain refused it, and is read as the new login it is; so is
  a login later than the account's when the lineage of one or the other is
  not known, and neither is ever written over. A later login of the
  account's own lineage there is a rotation rota never saw, so rota's copy
  is spent, whatever the last look found: rota presents nothing, the file is
  not written over, and the account is dead with the reason *Blanked* gives.
  Any other file there — most likely rota's own earlier write, holding a
  token Claude Code has since spent — is left where it is, behind the item,
  and the home is as blanked as the item says. A blanked file never wins.
  Once rota holds Claude Code's rotation from the keychain item, the file
  rota last wrote beside it goes, even with something alive, under Claude
  Code's refresh lock, as long as it still holds exactly what rota wrote
  (rota keeps its fingerprint) and the item a usable, newer login whose
  `refreshTokenExpiresAt` is within a minute of the file's; a lock somebody
  holds leaves it to a later look. No end is ever compared to the
  millisecond: Claude Code's own refresh may set it up to a second short of
  the one rota wrote, and the login is still the account's. From the moment
  the provider answers a refresh of rota's, the home's login is spent, so a
  home that cannot then be read or written is an error naming the account. A
  write is tried a few times, under the refresh lock when there is one, what
  is owed is saved with the token, and the next look of any kind finishes it
  with no other refresh. When the store cannot save a login rota has just
  refreshed, for any look, the login goes into the home all the same, as the
  only copy left, and the next look reads it back from there as a rotation.
  Over a login rota cannot place it does not go: the error then says that
  the new login is held by that process alone. With Claude Code alive in the
  home, a launch joins the login that is there and rota says when the
  account's current one takes over — when those sessions end, or at once in
  one where you run `/login`; and when the home holds no usable login at all
  — windows from before this version, on tokens in their environment — the
  launch goes on a token too, without Remote Control, until they are closed.
  When that home was never on the account's stored login, its refresh token
  lives in rota's store alone, so an expired one is refreshed for that run,
  as it always was; when it was, a window there may still hold the token,
  and that is the hold. A launch never starts a Claude Code that is not
  signed in.
- **Sealed.** On macOS, when a home's keychain item would grow too large for
  one write, Claude Code may move its largest sections (MCP servers' sign-ins
  and their settings, plugin secrets, other grants of its own, and sometimes
  the login itself) into a second item, `<item>-overflow-a` or `-b`, sealed
  with a key only the first item holds, and leave a `keychainOverflow` pointer
  in the first item. rota does not open the second item, and it never writes a
  keychain item: its login goes into the file and the item is removed, and the
  slots must go with it, since nothing opens them once the item holding their
  key has gone. What was sealed there would then have to be signed in again
  inside Claude Code, so rota keeps the item unless the person agrees. When
  the first item no longer holds the login, the home is in the hold, with the
  reason *Claude Code keeps the login in its home in a second, sealed keychain
  item, which rota does not open, and signs the account in itself; /login
  inside Claude Code in its home (`rota run <id>`, then /login) signs it in
  again and keeps what is sealed there, and `rota login <id>` gives it rota's
  login instead, saying what that takes and asking first*: a launch joins the
  home as it is, rota refreshes, writes and deletes nothing there, and the
  account cannot be moved out of the home until it is signed in again. When
  the item still holds the login, rota does not refresh it for a listing, the
  server's sweeps, a launch or a run without the home, expired or near its
  end (*The lead*): a launch joins it, where Claude Code refreshes it itself,
  and a run without the home on an expired token is refused, unless the
  account has a long-lived token. Whatever else would write a login there or
  take the item away — a new sign-in, a rescue (*Stranded*, *Blanked*), a
  write rota owes the home, a login other than the account's in the item, a
  file standing in front of it — puts the home in the hold instead, with the
  reason *Claude Code keeps MCP server sign-ins and plugin secrets in its home
  in a second, sealed keychain item, which rota does not open and which would
  go with the login rota writes there, so rota writes nothing there;* and the
  same two ways out. Signing in with /login inside Claude Code in that home is
  the way that keeps everything: Claude Code writes its own item, overflow and
  all. Nothing is written or deleted in a held home, and a launch says why
  once. It joins the home as it is while the item holds a login Claude Code
  can sign in with. When the item's login is blanked, or is one rota has
  refreshed away, the launch runs on the account's own token instead, as a
  launch over a blanked store does, and an expired one is refreshed for that
  run, only while nothing at all is alive in the home, before Claude Code's
  refresh lock is taken and after, and under a rescue's rule (*Blanked*): the
  copy the home held only when a look saw it there moments before, never one
  a later login of its own there shows spent, never past the login's end, and
  otherwise the account's own token, which the home never held. Nothing goes
  into the home. When a file stands in front of the item, the launch runs on
  the account's own token too, but only while it is good: it is not
  refreshed. A launch that cannot run is refused with *Claude Code keeps MCP
  server sign-ins and plugin secrets in its home in a second, sealed keychain
  item, which rota does not open and which would go with the login rota
  writes there, so rota writes nothing there, and the account's own token has
  expired and may not be presented now; a long-lived token (`rota login
  --long`) lets `rota run <id>` start Claude Code in its home, where /login
  signs it in again and keeps what is sealed there, and `rota login <id>`
  gives it rota's login instead, saying what that takes and asking first*.
  `rota login <id>` says the cost before anything begins: *Claude Code keeps
  part of the credential store in account <id>'s home in a second, sealed
  keychain item, which rota does not open; writing rota's login there takes
  that item away, and the MCP server sign-ins and plugin secrets kept in it
  must then be signed in again inside Claude Code. /login inside Claude Code
  in that home (`rota run <id>`, then /login) signs it in again and keeps
  them*. At a terminal it then asks *Sign account <id> in with rota, and let
  them go? [y/N]*, with the store let go meanwhile, so other rota commands
  carry on; anything but `y` or `yes` signs nothing in and changes nothing.
  Off a terminal, with `--json`, or with its question nowhere a person reads
  it, nobody can be asked, and it is refused, ending *at a terminal `rota
  login <id>` asks first, and `rota login <id> --yes` goes ahead without
  asking*; `--yes` is that word given ahead, taken on every platform and
  changing nothing where no sealed item can exist. A sign-in begun on the
  word, however it is finished (`rota login <login-id> <code>` included),
  goes in as any login owed does: without the pointer, the item and both
  overflow slots deleted, and rota says once that the MCP server sign-ins and
  plugin secrets kept there need signing in again inside Claude Code. The
  word is for that sign-in's login, in the home the account had when it
  began, alone. A sign-in begun any other way — `rota login <provider>`, the
  TUI, `POST /v1/login`, a program built on rota — finishes as ever, says the
  hold's reason as it finishes, and its login waits in the hold; so does a
  home only recorded as holding none of the account's login, as an older rota
  records a sealed one.
  Removing the account, or moving it out of its home, deletes a sealed item and
  then both slots, in the order Claude Code deletes them; a home held only
  because rota would write over its sealed item moves as any home does. A
  file older than a sealed item is stale, and is removed as any is. An item
  without the pointer is handled exactly as before.
- **Refreshing.** Usage is read with the token the account has, while Claude
  Code runs or not; a 401 is read as a rotation and the home is read again
  before one more try. Only an expired token needs rota to refresh — a launch
  refreshes one a little sooner, see *The lead* — and that waits for a quiet
  home out of the hold; until then the account keeps its last reading.
  *Stranded* and *Blanked* come first, at every look, and have
  nothing to do with readings: a reading still fresh, or `--short`, does not
  put them off. A refresh the provider refuses as dead is not believed until
  the home has been read again — a sibling may have refreshed first, and its
  login, confirmed, is taken. That refusal is not forgotten all the same: rota
  presented a token the provider had already replaced, and a provider that
  detects reuse may revoke the home's login with it. rota says so on stderr,
  `rota presented a token the provider had already replaced; the home's login
  may have been revoked with it`, and the account keeps when, from which path
  and with which token's fingerprint, as `last_refusal`
  (`{"at":<ms>,"path":"<path>","fp":"<fingerprint>"}`), until a later rotation
  — Claude Code's, read from the home, or rota's own — or a new login shows the
  login lived. A home login that cannot be confirmed at once leaves the account
  dead in the hold, the refusal waiting beside it (`pending_refusal`), and the
  look that confirms that login keeps and says the refusal as if it had come
  at once. Should the account die meanwhile of Claude Code clearing its
  login, its reason ends `(rota had presented a replaced token at <HH:MM>
  UTC)`. A login past its end is presented to nobody (see
  [Token lifetimes](#token-lifetimes)), so nothing of this is kept or said
  for it. A store whose lock a run has released — the
  reading `--with quota` takes after a run — rotates nothing at all, and does
  not so much as try an account's claim. Before it asks, it reads the store's
  reading and wait again, and afterwards writes its reading, or the wait the
  provider asked for, into the store under the lock taken again for that one
  write, and nothing else of the account.
- **The lead.** Claude Code refreshes a login in the last five minutes of its
  access token, and every process it runs in a home that reaches those minutes
  together — a burst of headless runs started at once, say — is one more chance
  to lose the login. So a launch into a home where nothing runs, holding exactly
  the account's current login, refreshes that login first when its access token
  expires within thirty minutes, and Claude Code starts on a token good for
  about eight hours. It is a refresh like any other of rota's: under Claude
  Code's refresh lock, with the home read again once the lock is held and the
  question asked again, the store saved before the token goes out and after,
  and the new login in the home before the lock goes. Only a launch leads; a
  listing, a rescue, maintenance and a run without the home refresh what has
  expired, as ever. One lead is enough: the launch after it finds a fresh
  token, and one that starts while a run holds the account finds the home
  busy. A lead presents nothing a refresh in the last minutes would not: no
  login past its end, nor one that ends before its access token runs out. One
  that does not get through — Claude Code holding its refresh lock, a lock that
  cannot be made, a provider that fails or does not answer — changes nothing and
  says nothing beyond the journal: the launch goes ahead on the login the home
  holds. A store that cannot be saved first presents nothing either, and the
  launch's own save after it then refuses the launch, as it always has. A lead
  that got no answer, or could not be sent — a provider not answering, or
  answering with an error in place of a token, a network that is down — is not
  made again on that token: the account keeps the token's
  fingerprint, never the token, as `lead_missed`, and the refresh then comes
  when it falls due, as before. A provider that takes the request and never
  answers holds up one launch for the HTTP client's thirty seconds, then, not
  every launch in the half hour; the refresh is never cut short once sent,
  because its answer would be the only copy of the new token. A refusal is a
  refusal, as for a token that ran out: the home is read again, and otherwise
  the account is dead and the launch is refused, unless the account holds a
  long-lived token, which it then runs on. That stops the account up to the
  half hour its access token had left, because a Claude Code started there
  would present the refused token again at its own refresh. Of each token's
  eight hours a lead gives up at most the half hour it comes ahead.
- **Stranded.** Claude Code's daemon refreshes the login itself, and now and
  then the refresh fails, on a plain `~/.claude` as much as in a home of
  rota's. When the access token has run out by then, the daemon writes
  `{"status":"auth_required"}` into `daemon-auth-status.json` and the sessions
  it hosts say `Login expired · Please run /login`. It goes on retrying every
  thirty seconds without logging a failure, while rota, seeing something alive,
  waited for it to go away. The login can be alive all that time. So rota
  refreshes such a home although it is alive, writes the login into the store
  under whatever is running, and says so in one line. rota expects Claude Code
  to read the login from its store, as its code path suggests it does; no live
  daemon has been observed recovering this way. It takes all of this: rota
  keeps the login in that home, the account is alive and out of the hold, the
  home holds the account's own current login, the store's lock is held,
  something is alive there, the status file says `auth_required` about the
  token that ran out, and that token truly expired at least ten minutes ago.
  What else runs there does not matter: a window open for days, or a run
  holding the account, has had its chance by then. The status file outlives
  recovery, so on its own it means nothing, and one older than the token that
  ran out means nothing either. It is also all rota has to go on: where Claude
  Code does not write it, on its storage-v5 path say, a home is not found
  stranded. A launch heals it too: when the refresh does not get through it
  joins the home as it always did. A refusal goes as any refusal does: the home
  is read again first, a sibling's login is taken, and otherwise the account is
  dead. The token is presented only on the terms *Blanked* gives; a home found
  stranded holds exactly that token, so the look that finds it is the look in
  sync, except for a file beside a blanked keychain item, which counts only as
  *Writing* says.
- **Blanked.** When a refresh of its own comes back refused, Claude Code
  empties the login in its store, keeping everything else. That is its verdict,
  and it has been measured not to be final: a daemon reported no token for days
  on a login whose next refresh by rota worked. So when the login it blanked
  was the account's current one, and the account is not dead and holds its own
  refresh token, rota presents that token once before calling it dead, whether
  the home is alive or quiet — but only when a look found the home's store
  holding exactly that token no more than two watcher intervals (ten minutes)
  before the look that first found the home blanked, and the home shows no
  later login of the same lineage. Claude Code refreshes on its own around
  each token's expiry, every eight hours or so, and each refresh nobody saw
  spends rota's copy; presenting a spent one would revoke the whole login,
  under any window, terminal or other copy still holding its newest token. A
  copy seen that recently is current unless Claude Code's own refresh fell in
  between, followed by a blank before the next look: that one case still gets
  through, knowingly, because the measured recovery comes at the same moment.
  Every look that finds the home holding exactly the account's token says
  when, and which token by its fingerprint, never the token itself; a record
  less than a minute old is left as it is, so the store is not saved at every
  look, and so the ten minutes count from up to a minute before the last look
  in sync; a record about another token counts for nothing. A look records
  nothing while somebody else holds Claude Code's refresh lock — between its
  request and its write the store still shows the token it has just spent —
  nor when, with something running in the home, it reads the file only
  because the keychain item was not there although rota last found the login
  in the item: an item being rewritten can read as none, so such a read
  records no blank either. Under rota's own refresh lock it counts, as
  *Reading* says: nothing is rewriting the item then, so an item twice not
  there is not there, the look records the home in sync, and a blank it finds
  is a blank. Where rota last found the login in its own file —
  its write took the item away — one read finding no item is taken as it
  comes: a Claude Code that has since moved the login into an item no look
  has seen yet, and that is blanked within the ten minutes after such a read,
  has rota's own file put back in front of it. That case, too, is let
  through knowingly. A watched home
  (*Watched*) is looked at every five minutes. Otherwise rota presents nothing
  and the account is dead:
  `Claude Code's refresh was refused and rota's copy is older than the home's
  last look, so rota did not present it; rota login <id> makes a new login`.
  Once the home is blanked Claude Code holds no login to rotate, so a rescue
  that does not get through is made by a later look on the same terms, however
  much later. Nothing in the home is at risk, because the home
  holds no login any more, and no status file is needed. On success the login
  goes in; rota expects whatever is running there to find it, and no live
  process has been observed doing so. On a refusal the account is dead, says
  why, and the token is never presented again: the refusal is saved, tried
  again if the save fails, and kept by the process until it is. Any failure
  that is not a refusal — an error the provider answered with, or no answer at
  all — leaves the account alive and says so, and the next look tries again,
  as every refresh of rota's does; until then a launch goes on a
  token that is good or does not go, because Claude Code started there would
  not be signed in. A blanked login that is not the account's current one is a
  home with nothing usable in it, as ever. An account marked dead before it got
  this chance stays dead: `rota login`, or `/login` inside one of its windows.
- **Watched.** `rota run` with no prompt replaces itself with the CLI, so no
  rota is left to notice a home going stranded or blanked under a window open
  for days. Before that handover, on a claude account whose login lives in its
  home and whose launch took the stored route, it starts one watcher, `rota
  serve watch <id>`: in a session of its own, at `/`, with stdin, stdout and
  stderr on `/dev/null` and no other descriptor — the run's claim is still
  close-on-exec when it starts, so the watcher never holds it — and not the
  CLI's child, nor its parent. The CLI's process, terminal, signals,
  environment and arguments are what they were. Every five minutes the watcher
  takes the store's lock and, while anything is alive in the home (a daemon, a
  live session, a run holding the account), makes the same look `rota list`
  starts with, for that account alone: every rule above holds, and a healthy
  home is left to Claude Code. It goes when the home goes quiet, when the
  account is removed, dead, given another home or moved to the environment
  route, and on SIGTERM or SIGHUP — never in the middle of a look. One watcher
  per home: it holds `.rota-watch.lock` there, and a second goes at once. A
  store it cannot open is tried again next time. What it says goes to
  `watch.log` in the store, moved aside to `watch.log.1` at one MiB. `--share`
  starts the same watcher; a question, a hermetic run, the HTTP API and Windows
  start none, and `rota serve` maintains accounts as it always did beside it.
  A daemon (`rota serve start`) makes the same look for the claude accounts of
  the sessions it holds, as it starts and every five minutes after, whatever
  `refresh_every` says.
  No watcher has yet been seen rescuing a home under a live Claude Code.
- **The refresh lock.** Every refresh rota makes of a login kept in a home — a
  launch's, its lead included, a listing's, maintenance's, a run's on a token,
  and the rescues above — holds Claude Code's own refresh lock
  (`.oauth_refresh.lock` in the home), from reading the home again until the
  login is in it, and touches it every five seconds as Claude Code's own
  holders do, because Claude Code takes a lock for dead after a minute
  untouched. The rescues take it one account at
  a time. A listing takes the lock of each account it is going to refresh as it
  plans that refresh, and lets go of each once that account's login is in its
  home, so it may hold several homes' locks at once; it reads usage with the
  refreshed logins only after letting go. A Claude Code that starts meanwhile
  waits for the lock, and then finds the new login. Once the lock is held the
  home is read again and the question asked again: a rotation Claude Code
  finished a moment before is taken and nothing is presented, and anything
  alive there by then leaves the login to it. That read also comes before a
  token is presented again after a refresh whose answer never came — a failure
  on the provider's side, a timeout. A lock somebody holds is Claude Code
  refreshing right now, and leaves the look to them: no error, nothing marked
  dead, and the next look tries again; a run that needs a fresh token in its
  environment — a run on a token, a hermetic run — is told to try again in a
  moment. A lock that cannot be made at all, in a home rota may not write in or
  on a full disk, or opened once made, with no file descriptor free or
  something else at its name, is never taken for somebody's: the look says
  so, as for a home that cannot be read, leaves no lock of its own behind, and
  refreshes nothing there. A lock somebody took meanwhile is theirs. On Linux
  and macOS rota keeps the directory it made open while it holds the lock and
  touches only that one, so a lock made in its place is never touched; on
  Windows a beat that comes at that very moment can touch it once. Either way
  no beat takes it for rota's, and rota lets go by looking at the lock just
  before removing it, so only a lock made in the instant between the two can
  be removed.
- **The journal.** Every refresh rota's store makes, for any provider, leaves
  two lines in `refresh.log` in the store's directory — one as the token goes
  out, one for what came of it — and every change a look at a claude home
  finds there, and every login rota writes into a home, leaves one. A codex
  login's repair inside staging, which refreshes a login missing its
  `id_token` or access token, is not journalled. Each line is one JSON object
  (JSON Lines). The journal is a regular file, mode `0600`, made so again if
  it is found wider; a link or a pipe at its path is not written through, and
  nothing waits on it. At one MiB it is moved aside to `refresh.log.1`,
  replacing the one there: whichever process takes `refresh.log.lock` first
  moves it, and only while it is still full, so two rota processes at the cap
  never move a journal a moment old over the one just moved aside; a lock that
  cannot be taken at all does not stop it being moved. A line that cannot be
  written is lost and fails nothing. No token is ever written, only its
  fingerprint: the first sixteen hex digits of its SHA-256, the handle the
  account's `staged` keeps. The fields:
  - `ts`, when the line was written (UTC, RFC 3339 with milliseconds), `pid`,
    `version`, `account` (its id) and `provider`;
  - `path`, who refreshed or looked: `<who>.renew` for a refresh of a claude
    login kept in a home, or of another provider's login, where `<who>` is
    `launch` (a run), `serve` (a server's maintenance), `daemon` (a daemon's
    maintenance), `holder` (a held session being launched), `detach` (one
    `rota run --detach` asked for), `list` (`rota list`),
    `choose` (the rotation choosing an account: `rota run` with no id, an API
    run or terminal with no id), `api` (the server's `?refresh=1` and
    `?refresh=stale`), the name a program gives the store with
    `store.WithCaller`, or `refresh` when it gives none; `<who>.lead` for the
    refresh a launch makes ahead of time (*The lead*), `<who>` as for its
    renew; `rescue.blank` and `rescue.stranded` for the two exceptions;
    `token.env` for a claude login rota alone holds, on a token in the
    environment; `adopt` for a change a look found in the home; `seed` and
    `uncover` for a login rota wrote there;
  - `before` and `after`, the fingerprints of the account's refresh token
    before and after;
  - `home`, what rota's last read of the claude home found: `fp`, the
    fingerprint of the refresh token there (empty for none, or a blanked
    login), and `source` — `item` (the macOS keychain item), `file`, `none` or
    `unreadable`; absent for a token rota alone holds, and for another
    provider;
  - `staged_before` and `staged_after`, what the account recorded the home as
    holding, `-` being nothing of the account's;
  - `alive`, what was alive in the claude home (`daemon <pid>`, `session
    <pid>`, `another rota run`), absent when nothing was;
  - `lock`, whether rota held Claude Code's refresh lock;
  - `outcome`, always a code and never a message: for a refresh,
    `presenting` (the line written just before the request, so a process that
    dies waiting leaves word of what it presented), then `rotated`,
    `refused:<OAuth code>` (`unknown` for a refusal without one),
    `transient:<HTTP status | OAuth code | timeout | canceled | network |
    decode | error>`, `skipped:<why>` or `accepted-after-refusal` (refused,
    and the home's login taken by profile after it); for `adopt`, `rotation`,
    `new-login`, `blanked`, `demoted` or `accepted-after-refusal` (the login a
    refusal left waiting, confirmed); for `seed` and `uncover`, `written`. A
    blanked home is written once for as long as it stays as it is. A skip
    presents nothing, and its line is the only one: `not-due`,
    `no-refresh-token`, `cannot-refresh` (a provider that does not refresh),
    `refused-before` (refused earlier in this process), `login-ended` (a login
    past its end, see [Token lifetimes](#token-lifetimes)), `older-copy` (a
    rescue rota would not make, see *Blanked*), `caller-left` (whoever asked
    went away before the token went out), `lock-held` (Claude Code holds its
    refresh lock in the home: the look leaves the login to it), or, for a lock
    that could not be made at all, or opened once made, `lock-denied`,
    `lock-read-only`, `lock-no-space` or `lock-failed`. A lock line carries
    the path of the look it stopped: `seed` and `uncover` for the writes a
    look owed the home;
  - `exp_before` and `exp_after`, when the access token expires; a rescue or
    a lead, which presents its copy as expired whatever it says, still writes
    in `exp_before` when the copy truly expires, and when it did not get
    through, `exp_after` is the moment it was presented as;
  - `presented_at`, on a refresh's two lines, when the token went out.

  It is rota's own record: nothing is written into a home for it, and nothing
  a CLI sees changes. A refresh of a token rota alone holds that had nothing
  to do writes no line.
- **Changing route.** A launch remembers which route the account's last one
  in the home took, and decides its own before anything else. When it is
  another, and the home's daemon is running with nothing beside it but the
  sessions it hosts, that daemon was started on the other route and would go
  on serving its old credential to every background session, so it is
  stopped (`claude daemon stop --any`, with nothing authenticating in its
  environment), and rota says so. A daemon beside a window somebody has open
  is left alone: stopping it would not make the home quiet. No daemon in a
  directory you chose is ever stopped: rota keeps no login there, so no
  route of its own ever changed. When the launch goes onto the stored login
  while that daemon has to stay, rota says that background sessions started
  meanwhile use its old credential until the home goes quiet.
- **Runs without the home.** A hermetic run and `--stateless` take a
  throwaway directory, so they go on a token in the environment: the
  long-lived one when there is one, else the account's own access token. An
  expired one is refreshed while nothing runs in the home, or while what runs
  there holds no login of its own and the home was never on the account's
  stored login; while a Claude Code there holds the account's login, or in
  the hold, the run is refused and told that a long-lived token is what such
  runs are for. So is an expired one whose home's keychain item is sealed
  (*Sealed*), told that one run in the home lets Claude Code refresh it.
- **Removing.** `rota remove` first asks of every account it names whether
  it can go, and the asking changes nothing: a window open in a home rota
  made, a record nobody can read, or a run holding the account with no daemon
  alive that could be what holds it refuses, and then none of them is
  touched. Then, account by account, it stops the daemon in a home rota made,
  waits a few seconds for the home to go quiet, and refuses, naming what is
  still alive, if it does not or a run still holds the account; then the
  keychain item goes, and then the directory. A directory you chose loses
  nothing, and nothing running there is stopped.

Your own login — your Claude Code directory, and its keychain item — is
never read or written. Your directory is `~/.claude`, or the
`CLAUDE_CONFIG_DIR` rota was started with when nothing launched it (see
`ROTA_CLAUDE_HOME`). An account with `--config` — your own directory or any
other you chose — stays on a token in the environment, so no login in such a
directory is ever read or written. Two limits: Windows keeps the
environment route in every case, and on macOS a home rota makes whose path is
not plain ASCII — a store kept under such a path — cannot keep a login at
all, because the keychain item's name cannot be
worked out without Unicode normalisation and rota could not follow it — such
an account runs on a token, without Remote Control, and rota says so once per
launch.

#### Where the conversations live

Sharing the conversations is the useful default and not the only answer, so
it is a setting:

```sh
rota set 2 --sessions own          # this account's conversations are its own
rota set 2 --sessions ~/work/chats # or they live here — as may another account's
rota set 2 --sessions shared       # back to the default
```

| `--config` | `--sessions` | where the conversations are |
| --- | --- | --- |
| unset | unset | your own Claude Code directory, through the mirror's links: every account sees and resumes every conversation |
| unset | `own` | the account's own home, as real folders among the links — nobody else reads them |
| unset | a directory | that directory, linked into the mirror |
| set | unset or `own` | wherever that directory keeps them, which is Claude Code's own behaviour; rota touches nothing |
| set | a directory | that directory, linked inside the one you chose |

What moves is a fixed set of entries: `projects`, `file-history`, `todos`,
`session-env`, `tasks`, `jobs`, `teams`, `paste-cache`, `shell-snapshots`
and `history.jsonl`. Those are the things a conversation is keyed by or
derived from — transcripts alone would resume into a session whose edits and
todos had stayed behind — background sessions and agent teams among them.
Everything else in the directory is settings, memory, skills and plugins,
and goes on being shared whatever this says. Claude Code's own `sessions/` is
a different thing entirely: the registry of live processes and their socket
keys, never shared in any mode.

The setting can be changed at any time, and the next launch converges on it:
links are re-pointed, links the new mode does not want are removed, and a
directory the account was pointed at is created before anything is linked to
it. What is never touched is a real entry — conversations an account made
while keeping them to itself stay exactly where they are, and rota says so
rather than replacing them:

```
warning: claude/you@example.com holds its own projects in
/Users/you/.rota/homes/claude-2, where a link to /Users/you/.claude is
expected; the account reads these and not yours. Move them aside to share
again.
```

It is the same warning for anything else in the way, which is how a link that
a rename turned into a real file comes to light: `settings.json` written
through a temporary file and renamed over the link is a copy of its own from
then on, and the next launch names it among the rest rather than letting the
account read a fork nobody knows about. Nothing is moved or replaced either
way — move the entry aside yourself and the next launch links it again.

Give one directory to several accounts and those accounts share their
conversations with each other and with nobody else — a team of accounts on
one project, say, with your own `~/.claude` left out of it. `rota list
--sessions` reads such a folder once rather than filing the same
conversations under each account that names it.

One consequence worth stating: `rota remove <id>` deletes the home rota made
for an account, so an account with `--sessions own` loses its conversations
with it. The command says so as it goes. A directory you named is yours and
is left alone, as a `--config` directory is.

### One run at a time, where the CLI owns the credential

codex, grok and kimi are handed a private home and rewrite the credential file
in it as they go, rotating the refresh token in place. Two runs on one such
account are two processes each believing that home is theirs: the second
staging overwrites the token the first has already rotated to, and the next
adoption reads back a spent one. These providers refuse a spent refresh token
for good, so the account does not recover.

Which providers those are is asked as "does the CLI keep its credentials in
that home", which is two kinds of provider rather than one. A provider that
*adopts* does so because its CLI rewrites the file as it runs. A provider that
*delegates* hands the CLI the whole login, so the credential it obtains lives
there and nowhere else. Kimi is the second without being the first — rota holds
no token of its own for it, so there is nothing to adopt — and its access token
lasts fifteen minutes, which makes it the one whose file is rewritten most
often. Asking only the first question left it unguarded.

rota cannot make that safe — the CLIs assume the home is theirs — so such an
account runs one at a time. The rotation steps past one that is busy, so a
second request is answered by the next account rather than refused; only an
account named by id, or a rotation with nothing else free, is refused:

```
error: account is already running: codex/you@example.com keeps its own
credential file, and two runs would spend the same refresh token
```

Over HTTP that is `409`. It is a refusal rather than a wait, because waiting
would mean holding the account store while an agent runs, which would stop
every other command; and a caller's sensible answer is to name another account
or come back, not to queue.

Everything that writes into that home takes the same claim: a run, the
interactive handover, the maintenance below, and, for an account whose CLI keeps
its own credentials, `rota login <id>`, which hands the home to the vendor's own
login and is the one write certain to replace the credential file outright.
`rota remove` refuses while an account is running rather than deleting the
directory its agent is authenticating from — nothing there is undoable once
the files are gone, and for a delegated account that directory *is* the
credential. Removing several checks the whole set before deleting any of
them, so a refusal partway through cannot leave the earlier ones destroyed
on disk and still listed.

The handover is the awkward one. It replaces rota with the CLI through
`execve`, and Go opens every file close-on-exec, so the claim would be dropped
at exactly the moment it starts to matter. For a claude account the flag is
cleared for the handover alone, immediately before it, and the kernel releases
the claim when the CLI finally exits, however it exits. Kept across the exec,
the claim goes to what the CLI starts as well, unless the CLI closes it
first, and that is codex's trouble: Codex's app-server daemon, which its TUI
starts and leaves running, or on macOS a tool a codex agent left running in
the background, would keep the account busy long after the session ended. So
for a codex account — and any provider that drives Codex's CLI — immediately
before the exec the handover lends the claim to the claim helper,
`rota serve claim`: a process in a session of its own, at `/`, with stdin,
stdout and stderr on `/dev/null`, not the CLI's child nor its parent, holding
the claim close-on-exec and nothing else of the run's. It lets go the moment
the CLI exits, however it exits, which it learns from the kernel: a pidfd on
Linux, and kqueue on macOS and the BSDs. On a Linux kernel without pidfds it
reads `/proc` ten times a second instead, and believes a zombie there only
once it has stayed one for 50 ms, because an exec from a thread other than the
main one shows the process as a zombie for a moment. Nothing the CLI starts
holds the claim, and its process, pid, terminal, signals, job control and exit
status are what they were. If the exec fails the claim helper is told to let
go, and the run ends with the account free. The claim helper ignores SIGTERM,
SIGINT, SIGHUP and SIGQUIT, so `pkill rota` leaves it holding; only SIGKILL
makes it let go early, while the CLI still runs. Where no claim helper can be
started — another unix, or a failure, which is said along with why — a codex
account's claim is kept across the exec, as a claude account's is. A held
session's holder, `rota serve hold`, gives a claude CLI its claim the same way
and keeps a codex CLI's claim itself, for as long as the CLI lives. Unlike the
claim helper, it takes SIGTERM or SIGHUP as a stop that hangs its CLI up, so
`pkill rota` ends every held session. Everywhere rota stays the parent — a
run, an open session, a terminal of a foreground `rota serve`, `--share`, and
Windows, which has no exec — the claim keeps the flag and rota holds it until
the run ends, so a child started meanwhile, another account's CLI or a shell,
never inherits it and never keeps an account looking busy.

The same lock holds the background maintenance off. A running server renews
tokens and reads usage every two minutes, and both of those rotate a refresh
token: doing that under a CLI that is holding the old copy invalidates it, and
the next thing the CLI does with it is refused for good. Maintenance skips an
account while it runs and catches it on the next pass.

The lock lives in the home the CLI owns, so it holds across rota processes as
well as within one. Claude Code is the exception by design: it runs many
processes on one home and one login, so its runs take the claim *shared* —
any number at once, and the rotation never steps past a claude account
because it is running — and what that claim holds off is anything that would
write its login or refresh it: maintenance, a refresh, `rota remove`. Those
wait for the claim to be free *and* for nothing of Claude Code's to be alive
in the home; see *A login of its own*.

### Private homes, and who owns the token

Codex and Claude Code take credentials as a file, and kimi and a delegated
grok keep their own. rota stages those under `~/.rota/homes/<provider>-<id>/`,
never in the CLI's own config directory, so the account you are logged into
elsewhere is untouched. The directories
persist: they hold the CLI's session history, caches and — for codex — its
model entitlements, and more importantly these CLIs rotate the refresh token
in place. A rotated token thrown away leaves rota holding a spent one, which
providers reject permanently.

So before overwriting a staged file rota reads it back and asks one question:
*is this refresh token the one I wrote, or one the CLI rotated since?* It
remembers a fingerprint of what it staged; a file that differs from both the
store and that fingerprint was rotated by the CLI and is adopted, while a
file that merely lags behind a refresh rota did itself is overwritten. A
fresh login marks the old staged file as superseded, `remove` deletes the
home outright — when it is one rota made; a `--config` directory is the
person's own and is left alone — and a file naming a different ChatGPT
account is never adopted. Account ids are never reused, so a home cannot be
inherited.

A codex home can have a daemon of Codex's own in it. An interactive codex
session starts Codex's app-server daemon in its `CODEX_HOME` by default and
leaves it running when the session ends, and that daemon refreshes the login
itself when it falls due — five minutes before expiry, rota's margin too — and
writes the rotated tokens to `auth.json`. While Codex's record of it there
(`app-server-daemon/daemon.pid`) names a live process, the home owns the login:
rota reads back what the daemon wrote and keeps it, and refreshes nothing
itself, neither for a run nor in a server's maintenance, because the daemon
would then present a refresh token rota had already spent. A run stages the
login as ever, and the CLI refreshes a token that is due when it starts. An
`auth.json` that already holds the login rota would write is left as it is,
so what Codex adds to the file stays and a rotation the daemon has just
written is never written over. Once the daemon is gone the login is rota's to
refresh again. Before a run or a server's maintenance refreshes it, rota first
writes the login into the home and saves the store, and refreshes nothing, and
runs nothing, when that save fails. A login held as a refresh token alone has
no access token to write: an `auth.json` there that does not hold it is
removed instead. What it refreshes is saved at once and then
goes into the home, so a daemon started there later reads the token that is
still good; when that save fails it goes into the home all the same, where the
next run or sweep reads it back, and the run does not start. A
token read back from the home, or the store's own token found there, is
recorded as the one the home holds, the same as one rota wrote, so a file rota
has since refreshed past is never taken for a newer rotation and read back over
the good token. Every release up to 1.4.0-beta.5 read such a file back once
the server's maintenance had refreshed a token Codex rotated in the home, and
the account went to `re-auth needed`.

## Quota

Only claude publishes a usage endpoint, and only for a login: a claude
account on an API key has none, is never asked about, and shows `api key`
under USAGE. Readings are cached for **five
minutes** and refreshed on the first request past that age; `list -r` and
`?refresh=1` force one. A reading taken before one of its windows resets is
refreshed on the first request after the reset (five seconds after, for the
provider to roll the window over), however young it is. A reading taken
after the reset it reports is not: a provider slow to roll a window over is
asked again when the five minutes are up, not on every look. None of these
asks while the provider has asked rota to wait (*When the provider asks rota
to wait*, below). Both listings say when each account's limits were last
read, and distinguish *not read yet* from *this provider has no limits to
read*:

```
┌───┬────┬────────┬─────────────────┬──────────────────┬───────┬─────────┬────────┐
│ # │ ID │ CLI    │ ACCOUNT         │ USAGE            │ UNTIL │ CHECKED │ STATUS │
├───┼────┼────────┼─────────────────┼──────────────────┼───────┼─────────┼────────┤
│ 1 │ 1  │ claude │ you@example.com │ 5h 5% (1h 11m)   │ 100%  │ 2m ago  │ ok     │
│   │    │        │                 │ 7d 90% (11h 51m) │       │         │        │
├───┼────┼────────┼─────────────────┼──────────────────┼───────┼─────────┼────────┤
│ 2 │ 3  │ codex  │ you@example.com │ -                │ 100%  │ n/a     │ ok     │
└───┴────┴────────┴─────────────────┴──────────────────┴───────┴─────────┴────────┘
```

`#` is the account's place in the rotation, `-` when it is out of it. Each
usage window has a line of its own under USAGE, most important first; rows
that span lines are ruled apart, one-line rows (as in `--short`) are not.
A terminal narrower than the table gets wrapped cells: STATUS first, to 24
columns, and then ACCOUNT, to 16, an address breaking before its "@".
Narrower still, CHECKED and then UNTIL are left out whole; then STATUS wraps
on to 16 columns, and only then is CLI left out. `--short` leaves out CLI and
then CHECKED, once ACCOUNT is down to 16. Past that STATUS and ACCOUNT wrap
on to 10 columns, and only then is USAGE cut, to 8, between the words of a
reading, each line keeping its start and ending in one "…"; narrower yet,
STATUS and ACCOUNT and then USAGE go down to the width of their headers. A
header is never cut, and neither are `#` and ID. A note under the table names
every column left out, which a wider terminal or `rota list --json` shows.
The notes under the table wrap at their spaces too, and a pipe or a file gets
the table as it is, with nothing left out.
Widths are counted in the columns a character takes on screen, two for
Chinese, Japanese, Korean and most emoji, a flag or a family of several
characters among them, so a name in them lines up too.

A spent unscoped window shows as `limited`; a dead credential as `re-auth
needed`; an API key a run found out of credit as `out of credit` with how long
the rotation still passes it by, `limited` in JSON (see *An account on an API
key*). Model-scoped windows (a separate weekly Fable budget, say) are shown,
a line each under USAGE and `"scoped": true` in `--json`, but never make an
account `limited` or spent, because nobody knows which model a session will
use — except for a request that names its model, which passes by an account
whose window for that model is spent (*The rotation*).

A window is read only with its figure. One the usage endpoint leaves out,
or sends as `null`, is a limit the account does not have: an Ultra account
has no five-hour window, a Team seat no seven-day one. One it reports with
no figure — `{"utilization": null}`, or a model's row with no `percent` —
is left out too, as Claude Code leaves it out, and never read as 0%, which
would make a spent account look unspent, and the rotation would stop on it.
The windows that do have a figure are the reading, so a spent one still
counts. A reply that gives none of its windows a figure, or none of the
account's own (`five_hour`, `seven_day`) when it reports them, is no
reading at all — a model's row alone would read the account as 0% — so
the account keeps the reading it had, dated when that was taken (or
none, `-` and `never`, as before), and the usage endpoint is left alone for
the backoff below, as after a `429`, with its own reason: `the usage
endpoint gave no figure for the account as a whole`.

### When the provider asks rota to wait

A usage endpoint that turns a reading away — `429`, a `5xx` failure of
its own, or a reply with no figure in any window — is left alone until it
may be asked again: for at least as long
as its `Retry-After` says, in seconds or as a date, and for at least a
minute, twice that for each refusal in a row, whatever it says — a shorter
`Retry-After`, `0` or a date already past among them, gives way to that —
but never more than an hour. A refusal more than an hour after the last wait
ran out starts again at a minute. The wait is kept in the store beside the
reading, so every rota process honours it: `rota list`, `list -r`,
`?refresh=1`, `?refresh=stale`, a bare `rota run` choosing an account, the
server's sweep, and `--with quota` after a run, which reads the store again
first, so a wait recorded while the run went on holds it back too. A window
that resets during the wait is read once the wait is over, and the server
wakes then rather than at the reset. The next reading taken once the wait
has run out ends it, and so does logging the account in again.

Meanwhile the account keeps its last reading, and nothing else changes: a
refusal is never `re-auth needed`, never takes the account out of the
rotation, and never stops a run. Each reading that would have been taken
says why it was not, in one line on stderr (in `warnings` under `--json`),
with the reading's time — CHECKED shows its age:

```
warning: claude/you@example.com: usage is not asked again until 14:32:10: the provider asked rota to wait (http 429); the reading shown was taken at 14:02:10
```

`--json` and `GET /v1/accounts` carry `usage_wait_until` (RFC 3339) while a
wait runs. The server's sweep says the refusal once, in its log, and not
again for every sweep the wait spans.

## Token lifetimes

Measured, not assumed — from live accounts:

| Provider | Access token | Refresh token |
|---|---|---|
| `claude` | 8 hours | rotates occasionally; ends 30 days after sign-in; `invalid_grant` means dead |
| `codex` | 10 days | rotates on **every** refresh; a reused one is rejected permanently |
| `kimi` | **15 minutes** | not published |
| `grok` | never | n/a — it is an API key |
| `claude` on an API key | never | n/a — it is an API key |

rota refreshes a token within five minutes of expiry, and only while running
a command — and a claude login kept in its home only while nothing of Claude
Code's runs there, because then Claude Code refreshes it itself, unless that
home is stranded or blanked, and within thirty minutes when a launch is about
to start Claude Code there (*The lead*, under *A login of its own*); and a
codex login only while no daemon of Codex's is alive in its home, for the same
reason. An account rota holds a refresh token for and no access token counts
as expired, whatever its expiry says, and is refreshed by those same rules
before anything uses it; until then no credential file is written for it. A
refresh is never retried within one look: if the reply was lost, the retry
would reuse a rotated token and kill the lineage. Nor is one given up on
halfway. A refresh rota has sent goes on to
the provider's answer, the save and the write into the home even when whoever
asked has gone — a client hanging up on `?refresh=1` or on a run, a server
stopping, a cancelled context, an interrupt or a closed terminal during `rota
list` or `rota run` — for up to 35 seconds (the HTTP client's 30-second
ceiling and a margin), because by then the provider has replaced the token and
its answer is the only copy of the new one. Nothing is sent once whoever asked
has gone: what had not been sent is left for the next look, and `rota list` or
`rota run` — headless, `--input` or the handover alike — then exits with status
130 instead of going on, starting no CLI, after saying anything that went wrong
beside the interrupt, such as a save that failed. A server request does the
same. A run, open or not, or a terminal, left to the rotation, whose caller
hangs up while the rotation reads usage starts nothing and is not answered,
and nor does an open or a buffered run whose caller hangs up while its launch
refreshes the login; a server stopping meanwhile answers a run `503`, *this
server is stopping*, and a terminal `503`, *this server is stopping; start
the terminal again once it is back*, and lets a `/v1/ws` start left to the
rotation go with close code 1001, *the server is stopping*. A buffered run
the server stops once its CLI has started is killed and answered `504`,
*internal error*. Otherwise a `/v1/ws` start is the exception: its request
lasts as long as the socket, so a client that goes before its run starts is
seen only once the run has started. An interrupt once the CLI is running is
the CLI's, as it always was. Treat `re-auth needed` as normal rather than as
a fault. The refusal that ended the lineage is kept: `rota list` shows it in
parentheses after `re-auth needed` — `re-auth needed (invalid_grant: refresh
token reused)` — and JSON carries it as `deadReason`.

A claude login also has a hard end. Its refresh token works until a moment
the provider fixes at sign-in, thirty days later, and after that nobody can
refresh it, Claude Code included: only a new sign-in brings the account back.
rota records that end at `rota login`, from the token reply's
`refresh_token_expires_in` or as thirty days from then when the reply has
none, the way Claude Code reckons a sign-in of its own, and takes the one
Claude Code records in the home; that is the grant's own end. It goes into the
home with the login, as Claude Code's `refreshTokenExpiresAt`, and it is how a
rotation of the login there is told from a new one, so a refresh of rota's
never changes it. Claude Code's own refresh keeps the earlier of the end it
had and the end the reply gives. rota keeps the same earliest end beside the
grant's, the end in effect: the earliest of the sign-in's, each of its own
refreshes' replies and the home's. It never moves later until a new sign-in,
`rota login` or a `/login` rota takes from the home, starts a new grant, and it
never goes into the home. Once the end in effect has passed, nothing of
rota's presents the refresh token: no listing, rescue, maintenance, launch or
HTTP request. An access token still good runs until it expires, and the first
refresh due after that — or a rescue, which would present the token at once —
leaves the account `re-auth needed` with this reason, in place of any other a
look would give:

```
its login ended on 2026-11-06 23:57 UTC: a Claude login lasts 30 days from sign-in; rota login 13 makes a new one
```

An account whose end rota has never learned, one logged in by an older rota
and never refreshed since, say, is refreshed as before; the first refresh
whose reply says an end gives it an end in effect, and its home's login stays
as it was. `login_until` in `--json` and `GET /v1/accounts`, the STATUS cell
and the note under the listing all show the end in effect.

### A token that outlives the window

A claude account's windows and daemon no longer need one: they run on the
account's own login in its home, and Claude Code keeps it fresh for as long
as the login lives (*A login of its own*). What still takes a token in the
environment is everything without that home — a hermetic or `--stateless`
run, which gets a throwaway directory — and an account whose login has died.
A token given that way is frozen into the process: Claude Code refuses by
design to adopt another after a 401 on it, so an eight-hour one simply ends a
long run. For those, there is a second credential for the same account, good
for a year:

```sh
rota login --long             # prints a URL: approve in the browser AS THAT ACCOUNT,
                              # then paste the code it waits for
rota login <login-id> <code>  # ...or finish it later, or off a terminal
```

```
long-lived token stored for #12 claude/manager.ican@gmail.com, good until 2027-09-21; a run without the account's home, or on a dead login, uses it from now on.
```

Those runs then use it, and nothing else does. Usage, rotation and identity
stay with the ordinary login, which is the one that can read them: by the
provider's own design a long-lived token is inference-only, so it can drive
Claude Code and cannot read a profile or a usage endpoint — nor be used for
Remote Control. It is not a replacement for `rota login claude`; it is a
second key to the same door.

Because it is a credential of its own, a run that uses it does not refresh
first — a provider that refuses a spent refresh token no longer stops a run
that never needed it. That also softens the dead-account rule in one narrow
place: an account whose ordinary login has died still runs **when you name
it** — `rota run 12`, a handover, an HTTP request with an account id — on the
long token, and rota says once, on stderr or in the server log, that usage is
unknown, why the login died, and when the long token runs out. The rotation
still skips dead accounts: naming one is a decision, being handed one is not.
A login that dies on the refresh a launch makes falls back the same way.

Which account the token belongs to is never guessed. The exchange says who
approved, and that identity must match an account rota already holds;
approving as anybody else is refused and nothing is stored, as is a reply
that names no account at all. So log the account in normally first.

`rota list` says nothing about the token for eleven months, then one line
while it is within thirty days of expiry, and one more if it lapses — after
which those runs are back on the eight-hour token. It says the same about the
ordinary login in its last seven days, when its end is known (*Token
lifetimes*) — `login ends in 5d 12h (2026-11-10); rota login 13 before then`,
in hours alone in its last day, the date in UTC like the reason a login that
has ended gives. A week, because with several accounts there is one to sign
in again every few days, and three days' notice is too little to plan them.
The STATUS column says so too in the last three days, when Claude Code's own
warning starts — `ok (login ends in
1d)`, then `ok (login ended 3h ago)` once it is over, because sessions that
outlive a login stop making progress and cannot recover by themselves.
`--json` and `GET /v1/accounts` carry `long_until` and `login_until` (RFC
3339); the token itself is never printed, logged or sent anywhere.
`rota set <id> --long forget` throws it away, leaving the ordinary login
alone.

One risk, plainly: a year-long credential sitting in `~/.rota/accounts.json`
is worth far more to a thief than an eight-hour one. If that file ever
leaves your machine, revoke the token from the provider's account settings —
and treat the file the way you treat a private key.

The same token can be made by Claude Code itself, with `claude setup-token`,
and pasted instead of approved through rota:

```sh
claude setup-token            # Claude Code's own: prints a token, sk-ant-oat…
rota login 12 --token         # paste it; it is not shown as you type
```

It goes on the account you name, into exactly the field `rota login --long`
fills, good for a year counted from the moment you paste it. Such a token is
inference-only and cannot say whose it is or when it was made, so rota cannot
check either, and says so in one line when it stores it: a token from another
claude.ai account would bill that account, and one made months ago ends sooner
than rota shows. Name the account you approved as, and paste it when it is
new. It never creates an account, an account on an API key takes none, and
an API key pasted here is refused by name, from its prefix on this machine,
without being sent anywhere.

### An account on an API key

A key from the Claude Console makes a claude account of its own, billed per
token to that Console's API credit rather than to a plan:

```sh
rota login --key                    # paste it; it is not shown as you type
rota login --key --label "work credit"
echo "$KEY" | rota login --key      # or one line of standard input
```

```
Added claude account 7 (api key ...WXYZ): it runs on an API key, and every run on it is paid for from that key's credit.
It is out of the rotation, so it runs only by id (`rota 7 "..."`); `rota set 7 --order last` puts it in.
Claude Code asks once, the first time it opens on this account, whether to use the key: say yes.
```

The key is never taken from the command line, never printed, logged or put in
an error; `--label` names the account, and otherwise its last four characters
are the only part of it anything shows. `list --json` and the HTTP listing carry
raw fields only — `name`, `email`, `uuid`, never the table's display label — so
an unnamed key account has `"credential":"apikey"` and no name, and `api key
...` and the last four characters exist in the table alone. It is stored in
`accounts.json` beside every other credential, mode 0600. It is checked
once, at login, with one request to the API's model list: a `401` or `403`
refuses it, and nothing is stored; anything else — no network, a timeout, a
server error — takes it with a warning. A `claude setup-token` token starts
`sk-ant-oat`. Three kinds of Anthropic credential are neither a key Claude
Code runs on nor a setup token, and each is refused here and by `--token`,
without being sent anywhere: a refresh token, `sk-ant-ort…` (`this is a
refresh token, not a key or a setup token`), a claude.ai session cookie,
`sk-ant-sid…` (`this is a claude.ai session cookie, not a key or a setup
token`), and an Admin API key, `sk-ant-admin…` (`this is an Admin API key,
which cannot run Claude Code; use a Console API key`), whatever the case of
the letters after `sk-ant-`. A paste with `sk-ant-` in it twice, two
credentials run together, is refused the same way with `that holds two keys;
paste one`. Any other `sk-ant-…` is taken as a Console key, as Claude Code
itself takes it: Console personal and service-account keys are accepted as
well as `sk-ant-api…` ones. rota reads the prefix only to refuse the wrong
one with a sentence. The account is named by a fingerprint of the key, so
pasting the same key again is the same account — a new `--label` renames it,
and nothing else you chose about it changes.

**It starts out of the rotation** (order 0), because every run on it costs
money: it runs when you name it, and `rota set <id> --order <place>` puts it in
the queue like any other account. In the queue it is unmetered — no usage is
ever read for it, so it is never spent — and USAGE says `api key` rather than a
percentage nobody measured.

**When its credit runs out**, the API refuses every request with `Your credit
balance is too low to access the Anthropic API`, before any work and without
charging, and Claude Code ends the run on it: `rota run` prints Claude Code's
`Credit balance is too low` and exits as it did, and the server answers as for
any failed run — `502` for a buffered one, an error at the end of a streamed
one. Only Claude Code's own verdict counts, its error result saying exactly
that, never an answer that quotes it. rota writes down what that run said
once it has ended, never in the middle of one: for an hour the account is
**out of credit**, and the rotation passes it by, as it passes by a spent
window. `rota list` shows `out of credit (59m)` under STATUS and a note
saying what ends it; JSON says `"status":"limited"` with `no_credit_until`.
It still runs by id. The hour is over early when a run on it is answered by
the API — buy credit in the Console, under Billing, then `rota 7 "..."` — or
when the key is pasted again with `rota login --key`. After the hour it is
tried again like any account, and a run still refused starts another hour.
Only a run rota reads the end of counts: a question, `--input`, and both
over HTTP. A run handed to the CLI's own terminal — `rota run 7` with no
prompt, `-i`, `--`, `--share`, the web terminal — ends where rota cannot see
it, and says nothing about the credit.

It runs like any claude account, in its own home, with your settings and
conversations as the `--sessions` setting says, its own daemon, hermetic and
headless runs included — on the environment route, with the key in
`ANTHROPIC_API_KEY`, which Claude Code sends as `X-Api-Key`. Every other
credential variable — `CLAUDE_CODE_OAUTH_TOKEN`, `ANTHROPIC_AUTH_TOKEN`, the
Bedrock and Vertex switches, a base URL and the rest — is dropped, so the key
is the only one. No login is written into its home, nothing is refreshed, and
a long-lived token is never used for it.

What it cannot do:

- **Remote Control.** Claude Code refuses API keys for it, so `--remote-control`
  and `rota set --remote-control on` refuse such an account by name.
- **Usage.** There is no usage endpoint for a key; the Console shows what it
  spent.
- **A long-lived token.** That is a claude.ai login's, and this is not one.
- **claude.ai features** that need a login, such as claude.ai connectors.

The first time Claude Code opens interactively on such an account it asks
whether to use the key, once. Say yes. Claude Code records your answer in
`customApiKeyResponses` in `.claude.json`, keeping the key's last twenty
characters there, as it does for any key in `ANTHROPIC_API_KEY` — and a key
account's `.claude.json` is your own, shared with every account, like any
claude account's without Remote Control: rota makes nothing more of an account
private than its tokens and its daemon. So the approval is in your shared file,
and any account, or your own Claude Code, that is later handed the same key is
not asked again. `/config` has the toggle to change it. A headless run (`rota 7
"..."`) uses the key without asking. The agent the CLI starts can read its own
environment, key included, as it can read the token of any other account.

## Storage

By default `~/.rota/accounts.json`, mode 0600, written atomically, with an
exclusive lock held for the duration of each command so two rota processes
cannot overwrite each other's rotated tokens. `ROTA_HOME` moves the
directory. It holds live refresh tokens, and long-lived ones where an
account has one — treat it like a private key.

The rest of what persists is in that directory too, and nowhere else: the
private homes under `homes/` — a claude account's login among them, in
`.credentials.json` there or, on macOS, the keychain item Claude Code names
for that home — the server's own `server.toml`, the journal of every refresh
(`refresh.log`, with `refresh.log.lock` beside it, see *A login of its
own*), the socket a
run that stays open is reached through (`runs/<id>.sock`), and, where the
server holds terminals, `terminals/` — the share socket, any recordings
and, where the store has a daemon, its control socket, a directory for each
session it holds and, where it sends events, `sinks.json` (see *[Held
sessions and the daemon](#held-sessions-and-the-daemon)*), files mode `0600`
inside directories that are `0700` — beside the daemon's own `daemon.log`.
rota has no database.

On Windows rota builds, runs and locks: store and session state take real
exclusive locks through kernel32's LockFileEx, with the same one-writer
promise flock gives unix. The vendor CLI runs as a child rather than
replacing the process, which is why nothing there needs to survive an exec.
Claude Code stays on a token in its environment there, as it always has.
Two honest gaps remain: process discovery shells out to ps/lsof, which
Windows lacks — running CLIs are reported as unreadable rather than guessed
— and kimi's prompt rides its command line on every platform, because its
CLI offers no other door.

## Using the library

The core takes values and returns values. It stores nothing, so an
application can keep accounts in a database, a request body, or anywhere
else:

```go
import rota "github.com/professor93/rota/lib"

l, _ := rota.Begin(ctx, "claude")     // l.URL to approve, l.Kind how to finish
tok, _ := l.Complete(ctx, code)       // rota.ErrAuthPending: ask again
a := rota.NewAccount(1, "claude", tok)

changed, _ := rota.Refresh(ctx, a)    // in memory; persist if changed
q, _ := rota.Usage(ctx, a)            // nil when the provider publishes none

res, _ := rota.Run(ctx, a, home, nil, rota.Spec{Prompt: "hi", Model: "sonnet"}, nil, os.Stdout)
fmt.Println(res.Result, res.SessionID, res.CostUSD)
```

A credential somebody pasted needs no `Begin`. `Paste(ctx, "claude", s)` tells
the two kinds apart by shape and says which in `Token.Credential`, and refuses
a refresh token (`sk-ant-ort…`), a session cookie (`sk-ant-sid…`) and an Admin
API key (`sk-ant-admin…`) by their prefix, asking nobody. A Console API key
(`"apikey"`), any other `sk-ant-…`, is checked once against
`ClaudeModelsEndpoint` (within five seconds, or the context's own deadline
when that is sooner) and named by a fingerprint of the key; only the API's
`401`/`403` is an error, and any other failure to ask comes back as
`unverified` beside the token. `NewAccount` makes it an account whose
`APIKey()` is true, which `Usage` never asks about and which `Stage`
launches with `ANTHROPIC_API_KEY` alone. `Result.OutOfCredit()` says a run
on it ended because its credit is gone, and `Account.NoCreditUntil` is where
an application keeps until when that verdict stands: `Account.OutOfCredit()`
reads it, `Status()` is `limited` meanwhile, and a key pasted again clears
it. `rotation.Available` passes such an account by, and `store.Run` and
`store.Start` set it for `store.CreditPause`, an hour, when the run ends
that way, and clear it when a run on it is answered, after the CLI has ended
and under the store's lock, taken again. A session's end is written by a
goroutine, so a program about to exit calls `Store.Wait` after its last
session. A `claude setup-token` token (`"setup-token"`) comes back as the
one `BeginLong` would have obtained, good for a year from now, for
`Account.ApplyLong` on whichever account the caller knows it belongs to.
`PasteLong(provider, s)` takes that token alone, `sk-ant-oat…`, and refuses
anything else, each kind above and an API key by name, by its prefix, asking
nobody. Every other provider refuses both.

`Run` is one question and one answer. `Start` is the same request left open:
set `Spec.Input` alongside `Stream` and the CLI keeps its standard input, so
the run takes more messages after its first answer — the same process, the
same context, no resume. `Send` delivers one, `Steer` interrupts and then
sends so the message starts the next turn, `Interrupt` only stops what is
running, `Close` says there is nothing more, and `Wait` returns the `Result`
`Run` would have given. `Notices` reports what became of each: `accepted`
when a message has reached the CLI, `answered` when a turn carrying it has
finished, `interrupted` when the CLI acknowledges an interrupt, and `idle`
when nothing is waiting. `SendRaw` writes a line the caller composed in the
CLI's own input vocabulary, untracked. Claude Code is the only CLI with a
streaming input today, so every other one refuses `input` by name. On the
command line this is `--input` and `rota send`; over HTTP it is `"input": true`
and the `/v1/runs` endpoints; over a WebSocket it is the `/ws` routes — all in
"Talking to a running run".

Two things still touch the world, unavoidably: the network, and a
credential staged into the account's own directory — for codex, whose CLI
reads credentials only from a file, and for claude, whose login lives in
Claude Code's own credential store in that directory. `Stage` is the only
core verb that writes — and `StagePlan` is Stage without the disk: the
command plus the credential files as values, for an application that stores
files its own way, with `AdoptFrom` reading them back through any fs.FS.
Providers that pass their credential in the environment stage nothing either
way, and neither does claude given no home.

Claude Code's home is shared by many of its processes at once, and lib says
so: `SharedHome`, `StoresLogin` (whether a launch keeps the login in the
home) and `HoldsLogin` (whether a home's store holds one Claude Code can
use). Its planned store is the login alone — `MergeClaudeCredentials` puts
it into the store already there without touching the rest, and
`Account.StagedWritten` records the write — and it must only be written while
no Claude Code process is alive in that home, which lib cannot see and
`rota/store` can. A login somebody made inside the home comes back from
adoption as a `*NewLogin` for the application to check with the provider and
`Accept` or `Refuse`; nothing of it is taken before. A store that is there and
cannot be read is `ErrUnreadableLogin`, never an empty one. `ClaudeHomeSpent`
says whether a home still holds the login recorded as written there and
since refreshed away — certainly spent, so the account's current login may
go over it even while Claude Code runs there; adoption keeps that record
however often the home is read. `JoinHome` starts
the CLI on whatever login a home holds, writing nothing — for a login the
application must not touch yet. On macOS `Stage` and `Adopt` themselves keep
to the environment route, because Claude Code keeps the login in a keychain
item there that neither can read; the stored route on macOS goes through
`StagePlan` and `AdoptFrom`, with the application handing over the item's
content and removing the item before it writes, as `rota/store` does. A
hermetic run of a command staged on the stored route is given the account's
token on the way, since its throwaway directory holds no login.

Choosing which account to spend is **not** in the library. lib
authenticates accounts, builds command lines and runs them; it takes no view
on which account anyone ought to spend, because that is a policy an
application chooses — a different one might round-robin, or pick by price, or
ask a human. The rule rota itself uses lives in `rotation`, over the same
values:

```go
queue := rotation.Queue(accounts)     // Order >= 1, lowest first, ties by id
a, err := rotation.Pick(accounts)     // the first one not spent or dead
rotation.Sort(accounts)               // the same order, for a listing
rotation.Cutoff(a)                    // its threshold, or DefaultThreshold
a.Percent()                           // the fullest window covering the account
```

`Account.Order` and `Account.Threshold` stay in lib, carried and not
interpreted (and so does `Account.QuotaWait`, a usage endpoint's request to
be left alone, which `rota/store` keeps to): a store has to persist them,
and what an order of 0 or an unset threshold means is decided in `rotation`.
`Account.Percent` stays too — the fullest window covering an account is a
reading of the provider's own quota, not a rule about it.

`Pick` reads only what the caller already holds — it makes no network call,
because deciding which account to spend must not depend on a provider being
reachable. Refresh the quotas you want it to see first; `rotation.Choose`
does exactly that, honouring the five-minute cache. When it chooses (an id of
0), a caller whose ctx is done before `Choose` begins, or while it reads
usage, is handed no account, only ctx's error, so nothing is started for
nobody; a refresh already sent is still waited for and saved first, as the
store always does (see below). An account named by id is only looked up.

Writing a different rule means importing `rota/lib` and ignoring
`rota/rotation` — nothing in the SDK will argue.

Everything else about a request and its answer is a value too, so a transport
never has to invent shapes: `Spec` and `Result`, `wire.Account` (via
`Describe`) for listings, `Field` for generated forms, `Upload` plus
`StageUploads` for files travelling with a request, and `End` for the last
event of a stream.

### Verdicts are typed, not spelled

Every refusal carries a sentinel a program can match, so a transport maps
conditions rather than sentences. The message stays free to be reworded:

A provider's failing reply is an `*rota.HTTPError`, for `errors.As`: its
`Status`, its `Body`, and `RetryAfter`, the moment its `Retry-After` header
named, in seconds or as a date, or the zero time when it named none. lib
waits for nothing and remembers nothing; what a refusal costs is the
caller's to decide.

```go
switch {
case errors.Is(err, rota.ErrDangerous):      // asked to bypass a permission check
case errors.Is(err, rota.ErrOutsideRoots):   // a path outside what the caller allowed
case errors.Is(err, rota.ErrInvalidRequest): // an unknown model, a bad enum, no prompt
case errors.Is(err, rota.ErrReauth):         // the credential is finished
case errors.Is(err, rota.ErrAuthPending):    // a device login, not approved yet
case errors.Is(err, rota.ErrUnsupported):    // this provider cannot do that at all
}
```

### If you want persistence anyway

`rota/store` is an optional package — a separate import, so ignoring it
costs nothing — that adds the bookkeeping an application would otherwise
write itself: ids that are never reused, matching a login to the account it
belongs to, a lock so two processes cannot overwrite each other's rotated
tokens, and saving *before* a run starts rather than after it fails.

```go
import "github.com/professor93/rota/store"

s, _ := store.Open("")                        // the built-in FileBackend
s, _ := store.NewStore(myDatabaseBackend{})   // or your own bytes
defer s.Close()

l, _ := s.BeginLogin(ctx, "codex")            // parks the login for another process
l, _ = s.BeginLoginFor(ctx, 2)                // ...or one only account 2's approval finishes
a, added, _ := s.FinishLogin(ctx, l.ID, code)
errs := s.Refresh(ctx, false)                 // quota for metered providers, cached; a provider's wait kept
errs = s.Refresh(store.WithCaller(ctx, "mine"), false) // the same, journalled as mine.renew
res, _ := s.Run(ctx, a, rota.Spec{Prompt: "hi"}, nil, os.Stdout)
```

The store takes ctx as leave to start, never as a reason to drop a refresh
half done. A refresh that `Refresh`, `Rescue`, `Maintain` or a launch (`Run`,
`Start`, `Prepare`) has sent goes on to its answer, the save and the write into
the home after ctx is done, for up to `store.RefreshTimeout()` (the client's
ceiling and five seconds); nothing else is started after that, and `Refresh`,
`Rescue` and `Maintain` return one error saying what was left, which
`store.Left(err)` recognises, so a caller that went away on purpose can pass
over it and still show the rest. A process about to exit calls
`store.Settle(ctx)` first, which waits for every such refresh in the process,
as `rota serve` does. `Store.Preparing`, when set, is what `Run`, `Start`,
`Prepare` and `PrepareIn` make the launch inside, under a context of its own
that the launch heeds beside the caller's ctx — either one done stops the
launch from starting — while the CLI runs under the caller's alone: the
command line holds its signals there. `rota.Refresh` itself honours
ctx as every network verb does: an application calling it directly keeps the
answer the same way, with `context.WithoutCancel` and a timeout of its own.

```go
type Backend interface {
	Load() ([]byte, error)          // the whole accounts blob; (nil, nil) on a first run
	Save(blob []byte) error         // must be atomic
	Lock() (unlock func(), err error)
	HomeRoot() string               // where per-account CLI homes are staged
}
```

Keeping accounts as rows instead of a blob needs no `Backend` at all: use the
library verbs directly, with `rota.MatchIdentity` for the identity rule;
never-reused ids are a one-line rule your own store writes.

### Adding a provider

One file, one interface. The optional abilities are separate interfaces, so a
provider without them simply does not implement them:

```go
type Provider interface {
	Name() string
	Begin(ctx context.Context) (url string, state map[string]string, err error) // state["kind"]: code | device | apikey | delegated
	Complete(ctx context.Context, code string, state map[string]string) (*Token, error)
	Launch(a *Account, home string) (*Command, error)         // Command{Bin, Env, Drop}
}

type Refresher      interface{ Refresh(ctx context.Context, a *Account) (*Token, error) } // ErrDeadToken ends a lineage
type Identifier     interface{ Identify(ctx context.Context, accessToken string) (*Identity, error) }
type Meter          interface{ Quota(ctx context.Context, accessToken string) (*Quota, error) }
type Catalog        interface{ Models() []Model; Efforts() []string; Defaults() (model, effort string) }
type AccountCatalog interface{ ModelsFor(a *Account, home string) []Model }   // the plan decides the list
type Adopter        interface{ Adopt(a *Account, home string) error }         // the CLI rewrote its own file
type HomeSharer     interface{ StoresLogin(a *Account, home string) bool; HoldsLogin(fsys fs.FS) bool; Join(a *Account, home string) *Command } // many processes, one login
type Delegator      interface{ LoginPlan(a *Account, home string) LoginPlan } // the CLI keeps its own credential
```

Register it from `init()` with `rota.Register`. Quota normalizes to named
percentages, so a 5-hour window and a credit balance land in the same table.

## Performance

The paths a run actually touches are benchmarked, so a change that makes rota
slower or greedier shows up as a number
(`cd lib && go test -bench . -benchmem`):

| Path | Cost |
|---|---|
| building and checking a command line | ~13 µs, 66 allocations |
| merging the child environment | ~1.5 µs, **1 allocation** |
| reading a streamed run's events | **13 allocations** per 200 events |
| describing every field of every provider | ~9 µs |
| opening the store (per request) | ~116 µs |
| saving it (two fsyncs) | ~13 ms |

Everything above happens once or twice per run, against a run that lasts
seconds — so the only figure that governs anything is the third. The save is
the slowest and stays that way on purpose: it is two fsyncs, one for the file
and one for the rename, because a refresh token that reached the disk only
half way is an account lost. Building a command line
got slower on purpose: it now round-trips the request through JSON to find
which fields were set, which is what lets rota refuse a field the chosen CLI
cannot honour instead of dropping it silently.

The event reader is the one that matters — a long streaming session prints
thousands of lines and rota cares about a handful — so it copies through a
reused buffer and looks for an outcome type before deciding whether to decode
a line at all. Doing that took it from 3,417 allocations per 200 events to 13.

That prefilter is also the one place where being clever nearly cost
correctness: an early version matched `"type":` and then the value, which
silently dropped the entire result when a CLI emitted `{"type": "result"}`
with a space. It now looks for the outcome types anywhere in the line, which
no whitespace or field ordering can defeat, and errs toward decoding — a
needless unmarshal costs microseconds, a lost result costs the run.

## Layout

| File | What it holds |
|---|---|
| `lib/core.go` | The value-in, value-out verbs: Begin, Complete, Refresh, Usage, Stage |
| `lib/account.go`, `lib/accounts.go` | The `Account` model, identity matching, id allocation |
| `lib/provider.go` | The interfaces, `Command`, the registry |
| `lib/catalog.go` | Models, efforts and defaults, per provider and per account |
| `lib/run.go` | `Spec`, `Limits`, `Result`: building a command line and running it |
| `lib/flavors.go` | Which CLI understands which request field, and the refusal when one does not |
| `lib/errors.go` | The typed verdicts every refusal carries |
| `lib/jsonx.go` | How rota reads and writes JSON, and what it keeps from the package v2 replaced |
| `lib/bench_test.go` | What the paths a run touches actually cost |
| `lib/token.go` | `Token`, `Identity`, `Quota`, lenient timestamps, JWT reading |
| `lib/launch.go`, `lib/policy.go` | The child environment, staging adoption, quota rules |
| `lib/claude.go` … `lib/grok.go` | One provider each |
| `lib/claudehome.go` | Claude Code's two routes, reading and planning its stored login, and the credential-store merge |
| `store/` | The optional account store: `Backend`, `FileBackend`, locking, logins on disk, `Maintain`. Outside lib on purpose — an SDK does not need storage |
| `lib/oauth.go`, `lib/httpx.go` | OAuth verdicts, HTTP helpers, PKCE |
| `rotation/` | The queue: order, threshold, and which account a bare run takes. Outside lib on purpose — which account to spend is an application's policy |
| `wire/` | `Upload`, `End`, the account view, and the request vocabulary described for forms. Outside lib on purpose — a library has no opinion about JSON or labels |
| `message/` | Reading a finished answer: blocks, the normalized event vocabulary, `ask`. Outside lib on purpose — the SDK has no business knowing what markdown is |
| `sessions/` | What the vendor CLIs are doing: the runs rota started, the editors holding one open, and the conversations `--resume` could pick up |
| `store/mirror.go` | The Claude world each account gets: what is linked, what stays its own, and the warning for an entry that stopped being a link |
| `store/settings.go` | The warning at launch for a Claude Code settings file that sets back what the launch drops |
| `store/profile.go` | The warning at launch for an active Anthropic workload identity federation profile, which outranks the account's login |
| `store/claude.go` | A claude account's login in its home: what is alive there, reading, writing and refreshing it, the daemon, removal |
| `store/watch.go`, `cmd/rota/watch*.go` | The watcher an interactive run leaves: its looks, its lock, starting it in a session of its own, its log |
| `store/claudejson.go` | An account's own `.claude.json` for Remote Control: switching it, the identity in it, and the one-way fold |
| `internal/claudecode/` | The macOS keychain item and `claude daemon stop`, behind variables every test replaces |
| `internal/proc/` | Whether a process is still alive and when it started, for the session listing, the store and the daemon alike, and which process is at the other end of a unix socket |
| `internal/fakecli/` | The test binary standing in for a vendor CLI, on a pseudo-terminal too, so no test needs a real one or a shell; and the PATH every test binary runs with, which leaves out each directory holding a real vendor CLI, so no test can start one |
| `api/server.go`, `api/run.go` | Routing, the token, the rate limit, requests and streaming |
| `api/runs.go`, `api/ws.go` | The runs that stay open, and the WebSocket that carries one both ways |
| `api/principal.go` | Who is asking: the two roles, the route table, the middleware and the cross-site rule |
| `api/session.go`, `api/passwd.go` | Signing in on the page, invite links, health, and how a password is derived |
| `api/terminal.go`, `api/terminals.go` | The terminals this server holds: the pseudo-terminal, the scrollback, the keyboard, and the routes over them |
| `api/share.go`, `internal/share/` | A terminal offered from this machine, and the framing the two ends speak |
| `api/held*.go`, `api/adopt.go` | A terminal a holder keeps, on a daemon: the claim on the store, starting a holder, the link to it, sending into it, and taking up the holders a daemon finds and forgetting the stopped ones |
| `api/held_state.go` | The `state` frame: a held session's status, what it waits for, its title and its name, told to a viewer as it attaches and to every viewer when any of them changes |
| `api/held_change.go` | `PATCH /v1/terminals/{id}`: the body, resuming a stopped session under its own id, forgetting one, the claim that lets one change at a time, and the reading again once claimed |
| `api/held_move.go` | Moving a session's chat: its checks, what it costs and the confirm, and a stopped session's move |
| `api/held_handover.go` | A live session's move in place: the hang-up, the holder on the target under the same id, the `moved` frame, and refusing typing meanwhile |
| `api/events*.go`, `api/attention.go` | The events a server says: the ring and its stream, the test event, the daemon's own, the accounts', the sessions' and viewers', and what a held session wants |
| `api/config_events.go` | `[events]` and `[[events.sink]]` in `server.toml` |
| `internal/events/` | The one shape of an event, shared by the server and the program: its types, the patterns, the sentence, the stream's framing, and the ring that gives each its id |
| `internal/holdwire/` | What a holder and the daemon say to each other and keep on disk: the protocol, a session's request and record, the paths, the daemon's lock and pid file, the size bound, and stopping a holder from outside |
| `internal/holdwire/resume.go` | What a resume and a move carry over: the arguments rebuilt from Claude Code's own tables, the flags that pick a conversation, and what moving costs in words |
| `internal/vtscan/` | Reading a terminal's bytes without being one: the modes a CLI sets, its title, the answers to its queries, and a viewer's own answers taken out of its typing |
| `internal/ring/` | A terminal's scrollback, by absolute offset: the server's, and a holder's and its daemon's, counted by the same code |
| `internal/termenv/` | The environment a held CLI starts from, without the variables that describe another terminal or another CLI's session; the claude marks every claude route drops |
| `internal/pty/` | The pseudo-terminal itself, on Linux and macOS, and `Supported` everywhere else |
| `api/playground.html` | The page served at `/playground` |
| `api/terminal.html` | The page served at `/terminal` |
| `api/assets/page.css`, `api/assets/page.js` | What both pages are made of in common |
| `api/assets/xterm/` | The vendored terminal emulator, with its licences and its provenance |
| `api/assets/term/` | The terminal page's own script and styles, one file for each region of the page, loaded in the order `api/terminal.html` names them |
| `api/config.go` | `server.toml`: the schema, its defaults, what it validates, and `--print-config` |
| `internal/toml/` | The part of TOML that file uses, and a refusal by name for the rest |
| `docs/server.toml` | The whole schema at its defaults, kept honest by a test |
| `docs/releases/` | What each released version changed |
| `go.work`, `cmd/rota/go.mod` | The command as a module of its own, and the workspace that builds it against the packages beside it |
| `scripts/module.sh` | Checks the line between the two modules, tidies the command's against this checkout, and pins it to a root tag at a release |
| `cmd/rota/main.go` | The command |
| `cmd/rota/share.go` | `rota run --share`: the CLI on a pseudo-terminal, and the link to the server |
| `cmd/rota/serveauth.go` | `rota serve passwd`, `token` and `invite` |
| `cmd/rota/daemon*.go` | `rota serve start`, `stop` and `status` |
| `cmd/rota/unit*.go` | `rota serve install` and `uninstall`: the systemd unit and the launchd agent |
| `cmd/rota/ctlsock*.go` | The control socket, and who may use it |
| `cmd/rota/client/` | A client of the control socket, or of the API in the same process: listing the sessions, finding one by name, starting one, sending into one, stopping one, a session's terminal socket, reading the events and asking for a test |
| `cmd/rota/client/change.go` | Resuming, moving and forgetting a held session, and starting one on a conversation |
| `cmd/rota/notify/` | The sinks: reading the daemon's events, a queue for each sink that retries and drops, Telegram, the webhook and the command, the secrets kept out of what they say, and `sinks.json` |
| `cmd/rota/events_daemon.go` | The sinks in the daemon: starting them, letting them finish as it stops, and their lines in `rota serve status` and `--test` |
| `cmd/rota/detach.go` | `rota run --detach` |
| `cmd/rota/attach_cli.go` | `rota run --attach` |
| `cmd/rota/attach/` | One attach, for `rota run --attach`, SSH and the TUI alike: the chord, the copy of the session's screen it passes through or crops, the notes and the card, switching, the redial, the terminal given back, and the one line at the end |
| `cmd/rota/sshd/` | The SSH server: the keys it admits, the host key, the limits, what a channel may ask, and the commands `list`, `attach`, `watch` and `new` |
| `cmd/rota/sshwire.go` | The SSH server in the daemon and in foreground `rota serve`, and what `serve start` and `status` say of it |
| `cmd/rota/tui/` | The TUI, on Bubble Tea, Lip Gloss and Bubbles: the shell, its header, footer, help and toasts, the theme, the width ladder, the Accounts and Ask tabs, editing, the add and re-login flow, `⏎`, and the one Backend, over the HTTP API |
| `cmd/rota/tui/phase4_tabs.go` | The Sessions and Services tabs taking their places, 2 and 4 |
| `cmd/rota/tui/sessions_backend.go`, `cmd/rota/tui/sessions_client.go` | What the two tabs ask for, `SessionBackend` and `ServiceBackend`, and the sessions over the daemon's client |
| `cmd/rota/tui/sessions*.go` | Sessions: the list and its order, the ladder, the details, the keys, attach, watch, resume, stop, forget and copy (`sessions_act.go`), `n` (`sessions_new*.go`), and `m` with the offer when an account crosses its limit (`sessions_move*.go`) |
| `cmd/rota/tui/preview.go`, `cmd/rota/tui/preview_link.go` | The preview: a watch attach on the selected session, its screen cropped off the TUI's goroutine |
| `cmd/rota/tui/services*.go`, `cmd/rota/tui/invite_qr.go` | Services: the daemon, its addresses, viewers, sinks and audit tail, its keys, and an invite with its QR code (rsc.io/qr) |
| `cmd/rota/tui_entry.go`, `cmd/rota/tui_ssh.go` | Bare `rota` opening the TUI over the API served inside its own process, and a bare `ssh` opening it over the daemon's, as the key's person |
| `cmd/rota/tui_sessions.go` | Both TUIs' backends for Sessions and Services, locally and over SSH, a daemon started only for a new session, and the one attach every tab hands the terminal to |
| `cmd/rota/tui_services*.go` | Services' backend: the daemon's state from the store's files, `rota serve` run as a child, the editor, the invite's link and the audit tail |
| `cmd/rota/loginpage/` | The one-time page, for `rota login --web` and the TUI's `w`, on the standard library and rota's `wire`: the addresses it may listen on, the certificate made for one run, and the page |
| `cmd/rota/login_web.go` | `rota login --web` |
| `cmd/rota/held.go`, `cmd/rota/held_list.go` | `rota serve hold`, and the held sessions as read from their records alone, for `rota list --sessions`, a `rota send` with no daemon, and a busy account's error |
| `cmd/rota/hold/` | The holder: the pseudo-terminal, the screen it keeps with x/vt, the answers to the CLI's queries, Claude Code's record of the session, the link to the daemon and sending |
| `scripts/vt/` | How the screens x/vt keeps are checked against xterm's: the captures' goldens and the script that makes them |
