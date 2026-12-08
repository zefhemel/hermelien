# Hermelien web app

Preact + Vite PWA. The Go server (`cmd/hermelien`) serves `web/dist`.

```sh
pnpm install
pnpm dev        # dev server; never registers a service worker
pnpm test       # vitest
pnpm build      # type-check + production build into dist/ (with sw.js and version.json)
pnpm size       # fails if the first screen's JS is over 50 KB gzipped
pnpm icons      # regenerate public/icons/*.png
pnpm e2e       # Playwright end-to-end tests (needs Go; see below)
```

## End-to-end tests

`pnpm e2e` (`playwright test`) runs `e2e/*.spec.ts` in Chromium, WebKit and
Firefox, plus an iPhone 15 profile (`mobile-webkit`) for `keyboard.spec.ts`.
`e2e/global-setup.ts` builds the Go server into `e2e/.bin/`, builds the app
as a QA build (`VITE_QA=1`, so `?qa=1` pages record metrics) into
`e2e/.builds/qa`, which tests serve, three more times as `e2e/.builds/{a,b,c}`
(`VITE_BUILD_ID=a|b|c`, also QA builds) for the update tests, and writes a 20k-character
streaming recording to `e2e/.fixtures/`. Every test starts its own server
(`e2e/server.ts`) with the fake Hermes gateway, a fresh journal and a free
port, so tests never share state.

- `chat.spec.ts`: send and reply, optimistic bubble within one frame, Enter
  and Shift+Enter.
- `offline.spec.ts`: cached launch offline within 300 ms of
  DOMContentLoaded, compose offline then send once on reconnect.
- `update.spec.ts`: the app-update requirements (U1–U12). `e2e/deploy.ts`
  "deploys" by atomically swapping a symlinked `live` directory between
  builds.
- `perf.spec.ts` (Chromium): no long task while scrolling 10,000 messages or
  while streaming a 20k-character reply at 4× CPU throttle, warm launch to
  cached chat under 300 ms. Read from `/debug/metrics/summary` (`--qa`).
- `keyboard.spec.ts` (mobile WebKit): focus never scrolls the document, the
  composer stays flush with the visual viewport bottom when it shrinks.

## Builds and updates

Every build gets a build ID (git short SHA + timestamp; set `VITE_BUILD_ID` to
override). It appears in `window.__hermelien.build`, the
`<meta name="hermelien-build">` tag, `sw.js` (ask the worker with
`{type: "GET_BUILD"}` on a `MessageChannel` port) and `dist/version.json`.

`src/update.ts` registers the service worker, checks for updates (launch,
return to foreground, sync reconnect, every 30 minutes) and applies a new
build only at a safe moment: right away on a fresh launch, when the app goes
to the background, or when the user is idle with an empty composer and no
reply streaming. Drafts and scroll position survive the reload.

## Emergency: service worker kill switch

If a broken service worker ever ships, replace it with the kill switch:

```sh
cp web/dist/sw-reset.js web/dist/sw.js
```

The next update check on each client installs `sw-reset.js`, which deletes
all caches, unregisters itself and reloads open pages from the network. Run
a normal `pnpm build` afterwards to bring back the real worker.
