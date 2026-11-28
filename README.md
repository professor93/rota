# rota

Run several AI coding CLIs — **claude**, **codex**, **grok** —
across several accounts, without ever switching the account you are logged
into.

Register each account once, give it a place in the queue, and ask. rota
launches each vendor's own CLI with a credential you own, takes the first
account still under its usage threshold, and moves on to the next when one
is spent. It is not a proxy: nothing is intercepted, nothing impersonated,
and the SDK and the server packages have **zero third-party dependencies**;
the `rota` program uses Bubble Tea, Lip Gloss and Bubbles (with
colorprofile) for its TUI, rsc.io/qr v0.2.0 for an invite's QR code there,
x/vt (with ultraviolet and x/ansi), x/crypto/ssh, cancelreader and x/sys.

**The name.** A rota is a roster: the list that says whose turn it is.
This one is a rota of accounts — each takes its turn until it is spent,
and the next steps in.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/professor93/rota/main/install.sh | bash
```

macOS and Linux, arm64 and amd64. The script verifies the release checksum
and installs `rota` into `/usr/local/bin` (or `~/.local/bin` without sudo).
On Windows, take `rota-windows-amd64.exe` or `rota-windows-arm64.exe` from
the [releases page](https://github.com/professor93/rota/releases/latest) and
put it on your PATH.

From source instead (Go 1.27+):

```sh
go install github.com/professor93/rota/cmd/rota@latest
```

While 1.4.0 is in beta, `@latest` gives the newest beta: the program became a module of its own in 1.4.0-beta.2, and that module has only betas so far. The installer above stays on the last stable release; `@v1.3.0` builds that one from source.

## Use

```sh
rota                           # on a terminal: the TUI, every account at a glance
rota login                     # sign a Claude account in: prints a URL, then waits for the code
rota login codex               # ...or another provider: codex, grok
rota login <login-id> <code>   # finish one later, or one begun off a terminal
rota login --long              # ...a token for an account here that lasts a year
rota login --key               # an account on a Claude Console API key, pasted hidden; run by id
rota list                      # every account, in rotation order, with usage

rota "explain this repo"       # ask — the rotation picks the account
rota 2 "explain this repo"     # ...or name account 2 yourself
rota run 1 --stateless "2+2?"  # no session saved, no settings or memory read
rota run 1 "explain it" --with deltas  # stream each fragment as the model writes it
rota run 1 "explain it" --with blocks,ask  # JSON, with fences split and the question read
rota run 2 "start here" --input   # keep it open; type more lines, /interrupt, /close
rota send 7f3c1a5d "and the tests?"  # ...or send into that run from another terminal
rota run 2                     # open account 2's CLI interactively
rota run 2 --share             # ...and let a rota server's page watch it too
rota run 2 --remote-control    # ...with Claude Code's own Remote Control on
rota run 2 --detach --label api  # hand it to the daemon; it runs on with no terminal
rota send api "and the tests?" # ...and type into that held session once it is ready
rota set 2 --order first       # put account 2 first; the rest move down
rota set 2 --order before:5    # ...or right before account 5, or up, down, last, out
rota set 2 --threshold 80      # move on to the next account at 80% usage

rota serve 8787 --token=SECRET # the same over HTTP, with a web playground
rota serve start               # this store's daemon, which keeps held sessions running
```

Every answer prints to stdout; add `--json` anywhere for machine-readable
output. `rota list --sessions` shows what is running right now and which
conversations `--resume` could pick up.

Bare `rota` on a terminal, on Linux or macOS, opens a TUI: every account's
usage against its own threshold, the queue and every `rota set` setting,
adding an account or signing a dead one in again without another terminal,
Enter to open an account's CLI, an Ask tab, a Sessions tab that previews,
attaches to, resumes and moves the daemon's held sessions, and a Services
tab over the daemon itself. It is answered by rota's own API inside the
same process, which opens no port: only a one-time login page, when asked
for, listens on the address you pick. `ssh` to the daemon opens the same
TUI, allowed what the key's user may do. Anywhere else, bare `rota` prints
the usage, as it always has.

A Claude account runs on a login of its own, kept in Claude Code's own
credential store inside the account's private home: Claude Code refreshes it
there, every window and background session of that account shares it, and
Remote Control works. rota writes it there and reads back what Claude Code
rotated, and never writes or refreshes it while Claude Code runs in that
home. An account you give a directory of your own (`--config`) runs on a
token there, as before, without Remote Control, and rota reads, writes and
removes no login in it. Your own login — your Claude Code directory and its
keychain item — is never read or written. Every account has its own login and its own daemon, so two
accounts running at once never confuse each other's tokens; they share your
settings, memory, skills, plugins, MCP servers and, unless an account keeps
its own, your conversations.

A run with no home of its own — `--stateless` — still takes a token in its
environment, which lasts eight hours. `rota login --long` stores a second,
year-long credential for such runs; `rota set <id> --long forget` throws it
away.

## The HTTP API

`rota serve` exposes accounts at `/v1/accounts`, one-call runs at
`POST /v1/run` (the rotation picks) or `POST /v1/accounts/{id}/run`, and a
playground UI at `/playground`. Streaming is SSE, or NDJSON with
`Accept: application/x-ndjson`. A run started with `"input": true` stays open
for more messages: `/v1/runs/{id}/messages`, `interrupt` and `close` reach it
while it runs, and `/v1/runs/{id}/events` reattaches a reader that dropped.
Paths a request names can be confined with
`--root`; everything risky is refused unless the operator allows it.

Everything `rota serve` takes can be written down once in
`~/.rota/server.toml` — the address, TLS, which groups of routes to answer,
and the people and tokens that may sign in, each `control` (may run things)
or `watch` (may only look). `rota serve --print-config` prints what it would
serve with and where each value came from.

```sh
rota serve --config ~/.rota/server.toml
rota serve passwd alice --role control   # prints a [[users]] block to paste
```

With `[routes] terminal = true` the server also serves `/terminal`: an
account's CLI running on the server itself, kept when the browser tab
closes, watched by several people and typed into by one at a time. It is off
by default, and refuses an address off the loopback without TLS, because a
`control` sign-in on it runs commands as the user the server runs as.

The terminal — both the server's own and `rota run --share` — is Linux and
macOS only. A Windows build has everything else.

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
