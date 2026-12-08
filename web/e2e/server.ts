// Starts a Hermelien server (the Go binary built by global-setup.ts) for one
// test: a fake Hermes gateway replaying recordings, a fresh journal in a temp
// dir, and a free port. Every test gets its own server, because the fake
// gateway replays each recorded reply once per server.

import { spawn, type ChildProcess } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import path from "node:path";

export const WEB = path.resolve(import.meta.dirname, "..");
export const BIN = path.join(WEB, "e2e", ".bin", "hermelien");
export const RECORDINGS = path.resolve(WEB, "..", "internal", "hermes", "testdata", "recordings");
export const FIXTURES = path.join(WEB, "e2e", ".fixtures");
export const BUILDS = path.join(WEB, "e2e", ".builds");
/** The QA build (VITE_QA=1) tests serve by default, in BUILDS (global-setup.ts). */
export const QA_BUILD = "qa";

export interface ServerOptions {
  /** Recording files (absolute, or names in internal/hermes/testdata/recordings). */
  recordings?: string[];
  /** Directory of the built PWA. Default: the QA build, e2e/.builds/qa. */
  staticDir?: string;
  /** --seed-messages N. */
  seed?: number;
  /** --qa (default true). */
  qa?: boolean;
  /** --push-allow-endpoint: extra push endpoint URL prefixes (a fake push service). */
  pushAllow?: string;
}

export interface RunningServer {
  url: string;
  port: number;
  dbDir: string;
  stop(): Promise<void>;
  /** GET /debug/metrics/summary?scenario= */
  summary(scenario: string): Promise<MetricsSummary | undefined>;
  log(): string;
}

export interface MetricsSummary {
  samples: number;
  maxGapPx: number;
  maxScrollY: number;
  unexpectedJumps: number;
  layoutShift: number;
  longTasks: number;
  framesOver20ms: number;
  p95InputToPaintMs: number;
}

export async function freePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const s = createServer();
    s.unref();
    s.on("error", reject);
    s.listen(0, "127.0.0.1", () => {
      const a = s.address();
      const port = typeof a === "object" && a ? a.port : 0;
      s.close(() => resolve(port));
    });
  });
}

function recordingPath(r: string): string {
  return path.isAbsolute(r) ? r : path.join(RECORDINGS, r);
}

export async function startServer(o: ServerOptions = {}): Promise<RunningServer> {
  const port = await freePort();
  const dbDir = mkdtempSync(path.join(tmpdir(), "hermelien-e2e-"));
  const recs = (o.recordings ?? ["chat.jsonl"]).map(recordingPath);
  const args = [
    `--addr=127.0.0.1:${port}`,
    `--hermes=fake:${recs.join(",")}`,
    `--static=${o.staticDir ?? path.join(BUILDS, QA_BUILD)}`,
    `--db=${path.join(dbDir, "journal.db")}`,
  ];
  if (o.qa !== false) args.push("--qa");
  if (o.seed) args.push(`--seed-messages=${o.seed}`);
  if (o.pushAllow) args.push(`--push-allow-endpoint=${o.pushAllow}`);
  const child: ChildProcess = spawn(BIN, args, { stdio: ["ignore", "pipe", "pipe"] });
  let out = "";
  child.stdout!.on("data", (b) => (out += b));
  child.stderr!.on("data", (b) => (out += b));
  let exited = false;
  const exit = new Promise<void>((r) =>
    child.on("exit", () => {
      exited = true;
      r();
    }),
  );
  const url = `http://127.0.0.1:${port}`;
  const deadline = Date.now() + 30_000;
  for (;;) {
    if (exited) throw new Error(`hermelien exited during startup:\n${out}`);
    try {
      const res = await fetch(`${url}/version.json`);
      await res.arrayBuffer();
      break;
    } catch {
      if (Date.now() > deadline) {
        child.kill("SIGKILL");
        throw new Error(`hermelien did not start:\n${out}`);
      }
      await new Promise((r) => setTimeout(r, 50));
    }
  }
  return {
    url,
    port,
    dbDir,
    log: () => out,
    async stop() {
      if (!exited) {
        child.kill("SIGTERM");
        const t = setTimeout(() => child.kill("SIGKILL"), 5000);
        await exit;
        clearTimeout(t);
      }
      rmSync(dbDir, { recursive: true, force: true });
    },
    async summary(scenario) {
      const res = await fetch(`${url}/debug/metrics/summary?scenario=${encodeURIComponent(scenario)}`);
      const body = (await res.json()) as Record<string, MetricsSummary>;
      return body[scenario];
    },
  };
}
