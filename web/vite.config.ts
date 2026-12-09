/// <reference types="vitest/config" />
import { execSync } from "node:child_process";
import { readFileSync } from "node:fs";
import preact from "@preact/preset-vite";
import { defineConfig, type Plugin } from "vite";
import { VitePWA } from "vite-plugin-pwa";

// One ID per build, carried by the JS, index.html, sw.js and version.json.
// VITE_BUILD_ID overrides it (tests build "a", "b", ...).
function buildId(): string {
  if (process.env.VITE_BUILD_ID) return process.env.VITE_BUILD_ID;
  let sha = "nogit";
  try {
    sha = execSync("git rev-parse --short HEAD", { stdio: ["ignore", "pipe", "ignore"] })
      .toString()
      .trim();
  } catch {
    // Not a git checkout.
  }
  return `${sha}-${Date.now().toString(36)}`;
}

const BUILD_ID = buildId();

// index.html's critical CSS lives in src/shell/ (one file would pass 1000
// lines) and is inlined at %HERMELIEN_SHELL_CSS% before Vite reads the page,
// indented as if written there, so the built page is the same as inline CSS.
const SHELL_CSS = ["src/shell/chrome.css", "src/shell/content.css"];

function shellCssPlugin(): Plugin {
  const marker = /^( *)%HERMELIEN_SHELL_CSS%$/m;
  return {
    name: "hermelien-shell-css",
    transformIndexHtml: {
      order: "pre",
      handler(html) {
        return html.replace(marker, (_, indent: string) =>
          SHELL_CSS.map((f) => readFileSync(new URL(f, import.meta.url), "utf8").replace(/\n$/, ""))
            .join("\n")
            .split("\n")
            .map((line) => (line ? indent + line : line))
            .join("\n"),
        );
      },
    },
    handleHotUpdate({ file, server }) {
      if (SHELL_CSS.some((f) => file.endsWith(f))) server.ws.send({ type: "full-reload" });
    },
  };
}

function buildIdPlugin(): Plugin {
  return {
    name: "hermelien-build-id",
    transformIndexHtml(html) {
      return html.replace("%HERMELIEN_BUILD%", BUILD_ID);
    },
    generateBundle() {
      this.emitFile({
        type: "asset",
        fileName: "version.json",
        source: JSON.stringify({ build: BUILD_ID }) + "\n",
      });
    },
  };
}

// Which source modules each chunk holds, as .vite/modules.json next to Vite's
// manifest (which lists chunks only): scripts/check-size.mjs checks that no
// chats/ module is bundled into the first screen.
function moduleMapPlugin(): Plugin {
  let root = "";
  return {
    name: "hermelien-module-map",
    apply: "build",
    configResolved(config) {
      root = config.root + "/";
    },
    generateBundle(_, bundle) {
      const map: Record<string, string[]> = {};
      for (const chunk of Object.values(bundle)) {
        if (chunk.type === "chunk") map[chunk.fileName] = chunk.moduleIds.map((id) => id.replace(root, ""));
      }
      this.emitFile({ type: "asset", fileName: ".vite/modules.json", source: JSON.stringify(map) });
    },
  };
}

export default defineConfig({
  define: {
    __BUILD_ID__: JSON.stringify(BUILD_ID),
  },
  plugins: [
    preact(),
    shellCssPlugin(),
    buildIdPlugin(),
    moduleMapPlugin(),
    VitePWA({
      strategies: "injectManifest",
      srcDir: "src",
      filename: "sw.ts",
      injectRegister: false, // src/update.ts registers it
      manifest: false, // public/manifest.webmanifest
      injectManifest: {
        // Precache the app shell only. Never media (spec: media is never cached
        // here), never version.json (always fetched fresh), never the kill switch.
        globPatterns: ["**/*.{js,css,html,svg,png,webmanifest}"],
        globIgnores: ["**/sw-reset.js", "**/.vite/**", "**/media/**"],
      },
      devOptions: { enabled: false }, // `pnpm dev` never registers a service worker
    }),
  ],
  // `pnpm dev`: the API and the sync WebSocket go to a running Hermelien
  // server (HERMELIEN_DEV_SERVER, default http://127.0.0.1:8740). Host and
  // Origin stay the dev server's, so the server sees same-origin requests.
  server: {
    proxy: {
      "/api": { target: process.env.HERMELIEN_DEV_SERVER ?? "http://127.0.0.1:8740" },
      "/ws": { target: process.env.HERMELIEN_DEV_SERVER ?? "http://127.0.0.1:8740", ws: true },
    },
  },
  build: {
    manifest: true, // read by scripts/check-size.mjs
    target: "es2022",
    // Every browser that runs es2022 has modulepreload (and Vite's preload
    // helper falls back to rel=preload without it): the polyfill is dead weight.
    modulePreload: { polyfill: false },
    // Terser packs the first-screen JS ~0.25 KB gz smaller than the default
    // minifier (scripts/check-size.mjs budgets it).
    minify: "terser",
    terserOptions: { compress: { passes: 2 }, module: true, ecma: 2020 },
  },
  test: {
    include: ["src/**/*.test.ts", "src/**/*.test.tsx"],
  },
});
