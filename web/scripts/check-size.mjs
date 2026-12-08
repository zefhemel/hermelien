// Budget check: initial JS for the first screen must stay under 50 KB gzipped.
// Gzips the entry chunk of index.html plus all of its static imports (not
// dynamic imports, which load later) from dist/.vite/manifest.json.
// Usage: node scripts/check-size.mjs [distDir]   (run after `pnpm build`)
import { existsSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { gzipSync } from "node:zlib";

const BUDGET = 50 * 1024;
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
const visit = (key) => {
  const chunk = manifest[key];
  if (!chunk || files.has(chunk.file)) return;
  files.add(chunk.file);
  for (const imp of chunk.imports ?? []) visit(imp);
};
visit(entryKey);

let total = 0;
for (const file of files) {
  const gz = gzipSync(readFileSync(join(dist, file)), { level: 9 }).length;
  total += gz;
  console.log(`  ${file.padEnd(40)} ${(gz / 1024).toFixed(2)} KB gz`);
}
const ok = total <= BUDGET;
console.log(`initial JS: ${(total / 1024).toFixed(2)} KB gzipped (budget ${BUDGET / 1024} KB) ${ok ? "OK" : "OVER BUDGET"}`);
process.exit(ok ? 0 : 1);
