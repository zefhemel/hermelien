# Hermelien

Hermelien is a chat app for your Hermes agent: a small server that runs next
to Hermes on the same machine and serves an installable web app (a PWA) you can use from your phone or any browser. It
talks to your default agent's Bot Chat, keeps a local journal so the app
syncs instantly and works offline, and lets you change the bot's name, look
and personality.

It is a single binary with the web app built in.

## Requirements

- Hermes installed and set up on the same machine, with a working `default`
  profile.
- Hermelien must run as **the same OS user as Hermes**. It connects by running
  the local `hermes` CLI (`hermes -p default gateway attach --json`), which
  hands it a short-lived ticket for the Hermes gateway (and starts or
  recovers the gateway when needed). So Hermelien needs no Hermes
  credentials or API keys, but it does need to be able to run `hermes` as you.
- Linux (amd64 or arm64) or macOS (Apple Silicon).

## Install

Download the latest `edge` build (built from every commit on `main`) for your
platform, check it, and make it executable:

```sh
os=$(uname -s | tr A-Z a-z); arch=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
mkdir -p ~/.local/bin && cd ~/.local/bin
curl -fLO "https://github.com/zefhemel/hermelien/releases/download/edge/hermelien-$os-$arch"
curl -fLO https://github.com/zefhemel/hermelien/releases/download/edge/checksums.txt
grep " hermelien-$os-$arch\$" checksums.txt | shasum -a 256 -c - && rm checksums.txt
mv "hermelien-$os-$arch" hermelien && chmod +x hermelien
hermelien --version
```

Builds exist for `linux-amd64`, `linux-arm64` and `darwin-arm64`.

On macOS, a file downloaded with `curl` is not quarantined and runs as is. If
you download it with a browser instead, Gatekeeper blocks it; clear the flag
with `xattr -d com.apple.quarantine hermelien`.

Put the binary in a directory your user can write to (like `~/.local/bin`) so
Hermelien can update itself (see [Updates](#updates)).

## Run

```sh
hermelien
```

Then open http://127.0.0.1:8740. On a phone, use "Add to Home Screen" to
install it as an app.

Every flag can also be set with an environment variable `HERMELIEN_<FLAG>`
(dashes become underscores, e.g. `--allow-origin` is `HERMELIEN_ALLOW_ORIGIN`).
A flag on the command line wins over the environment.

| Flag | Default | |
|---|---|---|
| `--addr` | `127.0.0.1:8740` | Listen address. |
| `--db` | `~/.hermelien/journal.db` | Journal database (also holds login sessions). The update control socket sits next to it. |
| `--hermes-bin` | `hermes` on `PATH`, else `~/.local/bin/hermes` | The Hermes CLI. |
| `--update-interval` | `6h` | How often to check for a newer edge build (also at startup). `0` turns checks off. |
| `--update-repo` | `zefhemel/hermelien` | GitHub repository with the edge release. |
| `--update-api` | `https://api.github.com` | GitHub API base URL. |
| `--allow-origin` | | Comma-separated extra hosts allowed to open `/ws` and call the API cross-origin. |
| `--allow-host` | | Comma-separated extra host names the server answers to. Loopback names, IP addresses and `*.ts.net` always work; requests for any other `Host` are refused (DNS rebinding). |
| `--static` | (built in) | Serve the web app from this directory instead (development). |
| `--qa` | `false` | Enable the QA endpoints (`/debug/*`) used by the performance tests. |
| `--hermes` | | `fake:<recording.jsonl>,…` replays recordings instead of using Hermes (tests). |
| `--seed-messages` | `0` | Journal N synthetic messages (performance tests; needs `--hermes=fake:…`). |
| `--version` | | Print the version and exit. |

Other environment variables: `HERMELIEN_USERNAME` and `HERMELIEN_PASSWORD`
(see [Login](#login)), and `GITHUB_TOKEN`, used for update checks if set (it
raises GitHub's API rate limit; it isn't needed).

### As a service on Linux (systemd user unit)

`~/.config/systemd/user/hermelien.service`:

```ini
[Unit]
Description=Hermelien
After=network-online.target

[Service]
ExecStart=%h/.local/bin/hermelien
# The hermes CLI must be findable; add its directory if it isn't on this PATH.
Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin
# Optional login:
# Environment=HERMELIEN_USERNAME=me
# EnvironmentFile=%h/.config/hermelien.env   # HERMELIEN_PASSWORD=...
Restart=on-failure

[Install]
WantedBy=default.target
```

```sh
systemctl --user daemon-reload
systemctl --user enable --now hermelien
loginctl enable-linger "$USER"   # keep it running when you're logged out
journalctl --user -u hermelien -f
```

### As a service on macOS (launchd agent)

`~/Library/LaunchAgents/dev.hermelien.plist` (replace `/Users/me`):

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>dev.hermelien</string>
  <key>ProgramArguments</key>
  <array><string>/Users/me/.local/bin/hermelien</string></array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key><string>/Users/me/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardErrorPath</key><string>/Users/me/Library/Logs/hermelien.log</string>
</dict>
</plist>
```

```sh
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/dev.hermelien.plist
tail -f ~/Library/Logs/hermelien.log
```

## Reaching it from your phone

Keep Hermelien on `127.0.0.1` and put [Tailscale](https://tailscale.com) in
front of it:

```sh
tailscale serve --bg 8740
```

The app is then at `https://<machine>.<tailnet>.ts.net/`, over HTTPS, for
devices on your tailnet only. HTTPS also matters for the app itself: browsers
only install it and keep its offline cache on a secure origin.

Don't expose Hermelien to the internet (no `tailscale funnel`, no public
port forwarding). Anyone who can open it can talk to your agent, and your
agent can act on your machine. If others share your tailnet, turn on the
login.

## Login

Set both `HERMELIEN_USERNAME` and `HERMELIEN_PASSWORD` to require a login.
Setting only one is an error; setting neither leaves the app open (the
default, fine for a private tailnet).

With the login on, everything except the app shell needs a session: the API,
the sync WebSocket and bot pictures. You log in once per browser; the session
cookie (HttpOnly, SameSite=Lax, and Secure when the request came over HTTPS,
directly or through a proxy that sets `X-Forwarded-Proto: https`) stays valid as long as you use the app at least every 30
days. Sessions are stored (hashed) in the journal database, so they survive
restarts and updates. Changing the username or password logs every browser
out. Repeated wrong passwords from one address are slowed down (after 5
failures, a lockout that doubles each time, up to 15 minutes). "Log out" is at
the bottom of the bot's settings (tap its face); it also clears the chat
cached on that device.

## Updates

Hermelien never installs anything on its own. It checks the `edge` release on
GitHub at startup and every 6 hours (`--update-interval`); when there's a
newer build, the app shows "Update available" under the bot's name. Tap it and
confirm to install. You can also update from a shell:

```sh
hermelien upgrade            # install the latest edge build
hermelien upgrade --check    # only say whether there is one
hermelien upgrade --force    # install it even if it isn't newer (e.g. on a dev build)
```

If a Hermelien server is running for the same `--db` (default
`~/.hermelien/journal.db`), `hermelien upgrade` asks that server to do it,
through a Unix socket next to the database (`~/.hermelien/control.sock`,
reachable only by your user); the server then restarts on the new version.
Otherwise it replaces the binary you ran.

An update downloads `hermelien-<os>-<arch>` and `checksums.txt` from the
release, checks the SHA-256, makes sure the new binary runs, and renames it
over the current executable (following symlinks). The server then shuts down
cleanly and re-executes itself in place: same process ID, so systemd and
launchd don't notice, and it works without a service manager too. The app
reconnects by itself, and picks up the new web app at the next safe moment.

The user running Hermelien must be able to write to the directory that holds
the binary (it writes a temp file there and renames it). If it can't, the
update fails with the path in the error, and nothing is changed; install the
binary somewhere your user owns, or update it by hand. Development builds
(`go build` without version stamps) are never offered updates.

## Building from source

You need Go (see `go.mod`), Node 24 and pnpm.

```sh
cd web && pnpm install && pnpm build && cd ..
scripts/build-release.sh               # dist/hermelien-<os>-<arch> for this machine
scripts/build-release.sh linux/amd64 linux/arm64 darwin/arm64
```

`scripts/build-release.sh` builds with `-tags embedui`, which embeds
`web/dist` in the binary and stamps the version (commit) and build time. A
plain `go build ./...` doesn't need the web app: without the tag nothing is
embedded, and the binary serves `--static`, or `./web/dist` when you run it
from the repository root. Release builds fail to compile without `web/dist`.

## Development

Run the server against your Hermes (or against a recording, see below) with
a scratch database, and the web app from the Vite dev server, which proxies
`/api` and `/ws` to it:

```sh
go run ./cmd/hermelien --db /tmp/hermelien-dev.db --addr 127.0.0.1:8740
cd web && pnpm dev     # HERMELIEN_DEV_SERVER=http://127.0.0.1:8740 by default
```

Or serve a production build straight from disk; the server re-reads files on
every request, so a `pnpm build` is live on the next reload:

```sh
go run ./cmd/hermelien --static web/dist --db /tmp/hermelien-dev.db
```

Tests:

```sh
go vet ./... && go test ./...
cd web
pnpm exec tsc --noEmit -p . && pnpm exec vitest run
pnpm build && pnpm e2e    # Playwright end-to-end tests (see web/README.md)
```

Many Go tests and the Playwright suite replay recorded Hermes gateway
sessions. The recordings hold private details of your own Hermes install, so
they are not in the repository; without them those tests skip. To record
your own, see
[internal/hermes/testdata/recordings/README.md](internal/hermes/testdata/recordings/README.md).
With a recording you can also run the whole app without Hermes:

```sh
go run ./cmd/hermelien --hermes=fake:internal/hermes/testdata/recordings/chat.jsonl --db /tmp/h.db
```

To try a development server on your phone, put Tailscale in front of it as
in [Reaching it from your phone](#reaching-it-from-your-phone):
`tailscale serve --bg 8740`.

### Contract tests

The contract tests talk to the real Hermes install on this machine, so they
sit behind the `contract` build tag and never run in a plain `go test`. They
use the `default` profile only and send it a few short prompts ("Reply with
exactly: pong"), which land in its Bot Chat like any other message. They
don't change models or config and delete nothing.

`internal/server`'s smoke test needs a running server attached to Hermes
(`HERMELIEN_URL`, default `http://127.0.0.1:8740`), so start one first:

```sh
go run ./cmd/hermelien --db /tmp/hermelien-contract.db &
go test -tags contract ./...
```

`HERMES_BIN` overrides the `hermes` CLI they run. To run one package:
`go test -tags contract ./internal/hermes -run Contract -v`.

### QA mode

`--qa` turns on the `/debug/metrics` endpoints the performance and
keyboard/viewport QA use. The QA instrumentation is only in a QA build, made
with `VITE_QA=1 pnpm build` (a normal build leaves it out). Open a QA build
with `?qa=1` and it records viewport, scroll, jump, layout-shift, long-task
and input-to-paint samples, labelled with the current scenario, and posts them
to the server every 500 ms:

```sh
(cd web && VITE_QA=1 pnpm build)
go run ./cmd/hermelien --qa --static web/dist --db /tmp/hermelien-qa.db
# open http://localhost:8740/?qa=1, then in the console:
#   window.__qa.setScenario("S1-safari-iphone")
curl -s 'http://127.0.0.1:8740/debug/metrics/summary?scenario=S1-safari-iphone'
```

The summary gives each scenario's pass/fail numbers (`maxGapPx`,
`maxScrollY`, `unexpectedJumps`, `layoutShift`, `p95InputToPaintMs`). The
iOS Simulator scenarios and their pass criteria are in
[qa/ios/scenarios.md](qa/ios/scenarios.md), the results in `qa/ios/results/`,
and the checklist for a real iPhone in
[qa/ios/device-checklist.md](qa/ios/device-checklist.md). Without `--qa`,
`/debug/*` is a 404.

`main` is published as the `edge` release by
[.github/workflows/edge.yml](.github/workflows/edge.yml) on every push.
