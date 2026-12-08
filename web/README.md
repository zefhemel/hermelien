# Hermelien web app

Preact + Vite PWA. The Go server (`cmd/hermelien`) serves `web/dist`.

```sh
pnpm install
pnpm dev        # dev server; never registers a service worker
pnpm test       # vitest
pnpm build      # type-check + production build into dist/ (with sw.js and version.json)
pnpm size       # fails if the first screen's JS is over 50 KB gzipped
pnpm icons      # regenerate public/icons/*.png
```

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
