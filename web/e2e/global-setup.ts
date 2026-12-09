// Runs once before the suite:
// - builds the Go server binary (e2e/.bin/hermelien), which every test starts
//   with its own fake gateway and journal (server.ts);
// - writes e2e/.fixtures/long20k.jsonl, the recorded long reply stretched to
//   over 20k characters for the streaming perf test, and the synthetic
//   scheduled job report scripts for rich.spec.ts and the chats scripts for
//   chats.spec.ts (synthetic.ts);
// - builds the PWA as a QA build (VITE_QA=1, so `?qa=1` runs src/qa/metrics.ts):
//   e2e/.builds/qa, which tests serve by default, and three times more
//   (e2e/.builds/a, b, c; VITE_BUILD_ID=a/b/c) for update.spec.ts.
//
// web/dist (a production build, without the QA chunk) is not used.

import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { BIN, BUILDS, FIXTURES, QA_BUILD, RECORDINGS, WEB } from "./server";
import { chatsAnswers, chatsScript, cronText, syntheticScript, type ChatsFlow } from "./synthetic";

export const UPDATE_BUILDS = ["a", "b", "c"] as const;
export const STREAM_CHARS = 20_000;
/** rich.spec.ts's scripts, in e2e/.fixtures. */
export const RICH_LIVE = "rich-live.jsonl";
export const RICH_HISTORY = "rich-history.jsonl";
export const RICH_REFS = "rich-refs.jsonl";
/** chats.spec.ts's scripts, in e2e/.fixtures: one per flow, and the answers every flow shares. */
export const chatsFixture = (flow: ChatsFlow) => `chats-${flow}.jsonl`;
export const CHATS_ANSWERS = "chats-answers.jsonl";
/** The live report's body: a heading and 30 list lines, far taller than the card's clamp. */
export const REPORT_BODY = ["## Garden", ...Array.from({ length: 30 }, (_, i) => `- bed ${i + 1}: watered`)].join("\n");

function buildServer(): void {
  mkdirSync(path.dirname(BIN), { recursive: true });
  execFileSync("go", ["build", "-o", BIN, "./cmd/hermelien"], { cwd: path.resolve(WEB, ".."), stdio: "inherit" });
}

interface Line {
  dir: string;
  t_ms: number;
  conn: number;
  frame: {
    method?: string;
    params?: { type?: string; seq?: number; payload?: Record<string, unknown> };
  };
}

/**
 * long.jsonl streams ~13k characters. Repeat its deltas (continuing the
 * offsets, renumbering the event seqs after them) until the reply is over
 * STREAM_CHARS, and make message.complete carry the whole text.
 */
function writeLongFixture(): void {
  const lines: Line[] = readFileSync(path.join(RECORDINGS, "long.jsonl"), "utf8")
    .split("\n")
    .filter(Boolean)
    .map((l) => JSON.parse(l));
  const isDelta = (l: Line) => l.frame.method === "event" && l.frame.params?.type === "message.delta";
  const deltas = lines.filter(isDelta);
  const lastDelta = lines.lastIndexOf(deltas[deltas.length - 1]);
  let text = deltas.map((d) => String(d.frame.params!.payload!.text ?? "")).join("");
  const extra: Line[] = [];
  const t = lines[lastDelta].t_ms;
  while (text.length < STREAM_CHARS) {
    for (const d of deltas) {
      const chunk = String(d.frame.params!.payload!.text ?? "");
      const copy: Line = structuredClone(d);
      copy.t_ms = t;
      copy.frame.params!.payload = { ...copy.frame.params!.payload, offset: text.length, text: chunk };
      extra.push(copy);
      text += chunk;
      if (text.length >= STREAM_CHARS) break;
    }
  }
  const out = [...lines.slice(0, lastDelta + 1), ...extra, ...lines.slice(lastDelta + 1)];
  // Renumber seqs after the original last delta so they stay monotonic.
  let seq = lines[lastDelta].frame.params!.seq!;
  for (let i = lastDelta + 1; i < out.length; i++) {
    const p = out[i].frame.params;
    if (out[i].frame.method === "event" && typeof p?.seq === "number" && out[i].conn === lines[lastDelta].conn) {
      p.seq = ++seq;
    }
    if (out[i].frame.method === "event" && p?.type === "message.complete") {
      out[i] = structuredClone(out[i]);
      const payload = out[i].frame.params!.payload!;
      payload.content = text;
      if (typeof payload.text === "string") payload.text = text;
    }
  }
  mkdirSync(FIXTURES, { recursive: true });
  writeFileSync(path.join(FIXTURES, "long20k.jsonl"), out.map((l) => JSON.stringify(l)).join("\n") + "\n");
}

/** The scheduled job report and ref chip scripts (rich.spec.ts). */
function writeRichFixtures(): void {
  mkdirSync(FIXTURES, { recursive: true });
  writeFileSync(path.join(FIXTURES, RICH_LIVE), syntheticScript({ pendingReport: { title: "Plant watering", body: REPORT_BODY } }));
  const at = Math.floor(Date.now() / 1000) - 120;
  writeFileSync(
    path.join(FIXTURES, RICH_HISTORY),
    syntheticScript({
      transcript: [
        { role: "user", text: cronText("Plant watering", "## Garden\n- tomatoes: dry"), timestamp: at, row_id: 41, display_kind: null },
        { role: "assistant", text: "Watered everything.", timestamp: at + 5, row_id: 42 },
      ],
    }),
  );
  writeFileSync(
    path.join(FIXTURES, RICH_REFS),
    syntheticScript({
      transcript: [
        { role: "user", text: "plan for @url:https://example.com/trip and `@file:/keep/me.txt`", timestamp: at, row_id: 51 },
        {
          role: "assistant",
          text:
            "Earlier we did this in @session:default/x1. Notes are in @file:/home/u/notes/today.md.\n\n" +
            "`@file:/not/a/chip.txt`",
          timestamp: at + 5,
          row_id: 52,
        },
      ],
      sessions: [{ id: "x1", title: "Trip planning" }],
    }),
  );
}

/** chats.spec.ts's scripts (synthetic.ts). */
function writeChatsFixtures(): void {
  mkdirSync(FIXTURES, { recursive: true });
  for (const flow of ["turn", "wake", "archive", "new"] as const) writeFileSync(path.join(FIXTURES, chatsFixture(flow)), chatsScript(flow));
  writeFileSync(path.join(FIXTURES, CHATS_ANSWERS), chatsAnswers());
}

/** A QA build (VITE_QA=1) into e2e/.builds/<dir>. */
function buildQA(dir: string, env: Record<string, string> = {}): void {
  const vite = path.join(WEB, "node_modules", ".bin", "vite");
  execFileSync(vite, ["build", "--logLevel", "warn", "--emptyOutDir", "--outDir", path.join(BUILDS, dir)], {
    cwd: WEB,
    env: { ...process.env, ...env, VITE_QA: "1" },
    stdio: ["ignore", "ignore", "inherit"],
  });
}

export default function globalSetup(): void {
  for (const r of ["chat.jsonl", "long.jsonl", "markdown.jsonl"]) {
    if (!existsSync(path.join(RECORDINGS, r))) {
      throw new Error(
        `Recording ${r} is missing. The recordings are not committed (they come from your own Hermes); ` +
          "record them with cmd/hermes-probe, see internal/hermes/testdata/recordings/README.md",
      );
    }
  }
  buildServer();
  writeLongFixture();
  writeRichFixtures();
  writeChatsFixtures();
  buildQA(QA_BUILD);
  for (const id of UPDATE_BUILDS) buildQA(id, { VITE_BUILD_ID: id });
}
