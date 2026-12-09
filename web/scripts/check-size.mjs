// Budget check: initial JS for the first screen must stay under 50 KB gzipped.
// Gzips the entry chunk of index.html plus all of its static imports (not
// dynamic imports, which load later) from dist/.vite/manifest.json.
// Also gzips the critical CSS inlined in dist/index.html: what the first
// screen paints with. Styles for lazy UI live in the lazy chunks' CSS
// (src/chat/cards.css, sheets.css, src/login.css), not here.
// Fails too when a src/chats/ module is in the entry's static graph.
// Usage: node scripts/check-size.mjs [distDir]   (run after `pnpm build`)
import { existsSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { gzipSync } from "node:zlib";

const BUDGET = 50 * 1024;
// The inline CSS after the lazy UI's styles moved out (4562 B gz), plus 5%.
const INLINE_CSS_BUDGET = Math.round(4562 * 1.05);
const dist = resolve(process.argv[2] ?? join(import.meta.dirname, "..", "dist"));
const manifestPath = join(dist, ".vite", "manifest.json");
if (!existsSync(manifestPath)) {
  console.error(`size: ${manifestPath} not found; run \`pnpm build\` first`);
  process.exit(2);
}
const manifest = JSON.parse(readFileSync(manifestPath, "utf8"));
const entryKey = Object.keys(manifest).find((k) => manifest[k].isEntry && k.endsWith("index.html"));
if (!entryKey) {
  console.error("size: no index.html entry in the Vite manifest");
  process.exit(2);
}

const files = new Set();
const keys = [];
const visit = (key) => {
  const chunk = manifest[key];
  if (!chunk || files.has(chunk.file)) return;
  files.add(chunk.file);
  keys.push(key);
  for (const imp of chunk.imports ?? []) visit(imp);
};
visit(entryKey);

// The chats UI (src/chats/) is a lazy chunk: never part of the first screen,
// neither as a chunk of its own (a manifest key) nor bundled into one
// (.vite/modules.json, from vite.config.ts).
const modulesPath = join(dist, ".vite", "modules.json");
if (!existsSync(modulesPath)) {
  console.error(`size: ${modulesPath} not found; run \`pnpm build\` first`);
  process.exit(2);
}
const modules = JSON.parse(readFileSync(modulesPath, "utf8"));
const chats = [...keys, ...[...files].flatMap((f) => modules[f] ?? [])].find((k) => k.startsWith("src/chats/"));
if (chats) {
  console.error(`size: chats/ module in the initial graph: ${chats}`);
  process.exit(1);
}

let total = 0;
for (const file of files) {
  const gz = gzipSync(readFileSync(join(dist, file)), { level: 9 }).length;
  total += gz;
  console.log(`  ${file.padEnd(40)} ${(gz / 1024).toFixed(2)} KB gz`);
}
const ok = total <= BUDGET;
console.log(`initial JS: ${(total / 1024).toFixed(2)} KB gzipped (budget ${BUDGET / 1024} KB) ${ok ? "OK" : "OVER BUDGET"}`);

const html = readFileSync(join(dist, "index.html"), "utf8");
const css = [...html.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/g)].map((m) => m[1]).join("");
const cssBytes = Buffer.byteLength(css);
const cssGz = gzipSync(css, { level: 9 }).length;
const cssOk = cssGz <= INLINE_CSS_BUDGET;
console.log(
  `inline CSS: ${cssBytes} B, ${cssGz} B gzipped (budget ${INLINE_CSS_BUDGET} B) ${cssOk ? "OK" : "OVER BUDGET"}`,
);
process.exit(ok && cssOk ? 0 : 1);
