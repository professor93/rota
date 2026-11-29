# rota

Run several AI coding CLIs — **claude**, **codex**, **grok** — across
several accounts, without ever switching the account you are logged into.

Register each account once, give it a place in the queue, and ask. rota
launches each vendor's own CLI with a credential you own, takes the first
account still under its usage threshold, and moves on to the next when one
is spent. Beside that rotation, a daemon of rota's holds CLI sessions that
outlive every terminal; bare `rota` opens a TUI over the accounts and those
sessions; `rota run --attach` and rota's own SSH server put a terminal on a
held session from here or from anywhere; a web page shows and types into
them from a browser or a phone; and the daemon tells a Telegram chat, a
webhook or a program when an account is spent or a session wants you.

It is not a proxy: nothing is intercepted, nothing impersonated. The SDK and
the server packages have **zero third-party dependencies**; the `rota`
program, a module of its own, uses Bubble Tea, Lip Gloss and Bubbles (with
colorprofile) for its TUI, rsc.io/qr for an invite's QR code there, x/vt
(with ultraviolet and x/ansi), x/crypto/ssh, cancelreader and x/sys.

**The name.** A rota is a roster: the list that says whose turn it is.
This one is a rota of accounts — each takes its turn until it is spent,
and the next steps in.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/professor93/rota/main/install.sh | bash
```

macOS and Linux, arm64 and amd64. The script verifies the release checksum
and installs `rota` into `/usr/local/bin` (or `~/.local/bin` without sudo).
It installs the latest stable release; betas are GitHub pre-releases, and
`ROTA_VERSION` names one: `curl … | ROTA_VERSION=1.4.0-beta.14 bash`. On
Windows, take `rota-windows-amd64.exe` or `rota-windows-arm64.exe` from the
[releases page](https://github.com/professor93/rota/releases) and put it on
your PATH.

From source (Go 1.27+):

```sh
go install github.com/professor93/rota/cmd/rota@v1.4.0-beta.14
```

The repository is two modules. `github.com/professor93/rota` is the SDK and
the server packages; the program is `github.com/professor93/rota/cmd/rota`,
a module of its own since 1.4.0-beta.2, tagged `cmd/rota/vX.Y.Z` beside each
root tag. That module has only betas so far, so `@latest` gives the newest
beta, and `@v1.3.0` builds the last stable release, from the root module.

## Use

```sh
rota login                     # sign a Claude account in: prints a URL, then waits for the code
rota login codex               # ...or another provider: codex, grok
rota login --key               # an account on a Claude Console API key, pasted hidden
rota login 2                   # sign account 2 in again; --web takes the code from a one-time page
rota list                      # every account, in rotation order, with usage
rota set 2 --order first       # put account 2 first; up, down, last, before:5, out
rota set 2 --threshold 80      # move on to the next account at 80% usage

rota "explain this repo"       # ask — the rotation picks the account
rota 2 "explain this repo"     # ...or name account 2 yourself
rota run 1 "explain it" --with deltas  # stream each fragment as the model writes it
rota run 2 "start here" --input        # keep it open; type more lines, /interrupt, /close
rota run 2                     # open account 2's CLI interactively, as it comes
```

Every answer prints to stdout; add `--json` anywhere for machine-readable
output.

**The TUI.** Bare `rota` on a terminal, on Linux or macOS, opens a screen of
four tabs: Accounts (each account's usage against its threshold, the queue,
every `rota set` setting, adding an account or signing a dead one in again),
Sessions (the daemon's held sessions and the conversations that could
resume: preview, attach, watch, resume, stop, forget, and move a chat to
another account), Ask, and Services (the daemon, its unit, its addresses,
viewers, event sinks and audit log). Anywhere else, bare `rota` prints the
usage.

**Held sessions.** A store has one daemon, which holds CLI sessions in
processes of their own, so stopping or upgrading the daemon ends none of
them. Linux and macOS:

```sh
rota run 2 --detach --label api   # hand account 2's CLI to the daemon, starting one if none runs
rota send api "and the tests?"    # type into it once it is ready
rota run --attach api             # this terminal on it; Ctrl-\ then d leaves it running
rota list --sessions              # what is running, held, and could be resumed
rota serve start                  # the daemon, with the port and SSH server.toml names
rota serve install                # run it under systemd or launchd, through a restart
```

**Over SSH.** With `[ssh] enabled = true` and a `[[users]]` entry holding
`ssh_keys` in `~/.rota/server.toml`, the daemon answers SSH with a key and
nothing else: `ssh -p 2222 me@desk` opens the TUI as that person, and
`list`, `attach <session>`, `watch <session>` and `new` are the commands.

**Events.** Each `[[events.sink]]` in `server.toml` — a Telegram chat, a
webhook or a program — is sent what happens: an account crossing its
threshold or needing a login, a session waiting on a permission or ending,
somebody attaching. `GET /v1/events` streams the same to anyone who asks.

A Claude account runs on a login of its own, kept in Claude Code's own
credential store inside the account's private home: Claude Code refreshes
it there, every window and background session of that account shares it,
and Remote Control works. Every account has its own login and its own
Claude Code daemon, so two accounts running at once never confuse each
other's tokens; they share your settings, memory, skills, plugins, MCP
servers and, unless an account keeps its own, your conversations. Your own
login — your Claude Code directory and its keychain item — is never read or
written.

## The HTTP API

`rota serve` exposes accounts at `/v1/accounts`, one-call runs at
`POST /v1/run` (the rotation picks) or `POST /v1/accounts/{id}/run`, and a
playground at `/playground`. Streaming is SSE, or NDJSON with
`Accept: application/x-ndjson`. A run started with `"input": true` stays
open for more messages over `/v1/runs/{id}` or a WebSocket. Paths a request
names can be confined with `--root`; everything risky is refused unless the
operator allows it.

Everything `rota serve` takes can be written down once in
`~/.rota/server.toml` — the address, TLS, which groups of routes to answer,
and the people and tokens that may sign in, each `control` (may run things)
or `watch` (may only look). `rota serve --print-config` prints what it would
serve with and where each value came from.

```sh
rota serve 8787 --token=SECRET           # the API and the playground
rota serve --config ~/.rota/server.toml
rota serve passwd alice --role control   # prints a [[users]] block to paste
```

With `[routes] terminal = true` the server also serves `/terminal`: the
held sessions, or on a foreground `rota serve` its own terminals, listed by
name and status, watched by several people and typed into by one at a time,
with a composer and quick keys for a phone. It is off by default, and
refuses an address off the loopback without TLS, because a `control`
sign-in on it runs commands as the user the server runs as.

## Use it as a library

The SDK lives at `github.com/professor93/rota/lib` (import name `rota`) and
depends on the Go standard library alone. It authenticates accounts,
refreshes tokens, reads quotas, and runs agents — values in, values out. It
stores nothing of yours, reads no environment, and makes no decision an
application could make: where accounts and tokens live is yours. The one
thing it writes is the credential a vendor CLI reads from its private home.

```go
import rota "github.com/professor93/rota/lib"

l, _ := rota.Begin(ctx, "claude")
tok, _ := l.Complete(ctx, code)
a := rota.NewAccount(1, "claude", tok)
res, _ := rota.Run(ctx, a, home, cmd, rota.Spec{Prompt: "hi"}, nil, os.Stdout)
```

The full manual — every command, field, endpoint, and design note — is in
[docs/reference.md](docs/reference.md).

## License

[MIT](LICENSE)
