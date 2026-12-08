import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import {
  CLIENT_FRAME_TYPES,
  SERVER_FRAME_TYPES,
  parseClientFrame,
  parseServerFrame,
  type Agent,
  type ClientFrame,
  type Event,
  type Live,
  type Message,
  type ServerFrame,
  type Snapshot,
  type Step,
} from "./protocol";

const fixturesPath = fileURLToPath(
  new URL("../../internal/protocol/testdata/fixtures.json", import.meta.url),
);

// Field lists of the TS types. `Exact` makes each list fail to compile unless
// it names every key of the type and nothing else, so the fixture key check
// below compares the Go JSON output against the TS interfaces themselves.
type Exact<T, K extends readonly PropertyKey[]> = [Exclude<keyof T, K[number]>] extends [never]
  ? [Exclude<K[number], keyof T>] extends [never]
    ? K
    : never
  : never;
const keys = <T,>() => <const K extends readonly (keyof T)[]>(k: K & Exact<T, K>) => k;
type Fields<T> = { [P in keyof T]: unknown };
const OPTIONAL: Record<string, readonly string[]> = {
  message: ["clientId", "activity"],
  step: ["detail", "durationMs"],
  error: ["clientId"],
};
const FIELDS: Record<string, readonly string[]> = {
  agent: keys<Agent>()(["id", "name", "title", "avatar", "color", "shape", "status", "unread"]),
  message: keys<Message>()(["id", "agentId", "clientId", "role", "text", "state", "createdAt", "activity"]),
  step: keys<Step>()(["id", "tool", "detail", "state", "durationMs"]),
  event: keys<Fields<Event>>()(["seq", "type", "agentId", "data"]),
  hello: keys<Extract<ClientFrame, { t: "hello" }>>()(["t", "cursor"]),
  send: keys<Extract<ClientFrame, { t: "send" }>>()(["t", "clientId", "agentId", "text"]),
  history: keys<Extract<ClientFrame, { t: "history" }>>()(["t", "agentId", "before", "limit"]),
  events: keys<Extract<ServerFrame, { t: "events" }>>()(["t", "events", "cursor"]),
  snapshot: keys<Snapshot & { t: "snapshot" }>()(["t", "cursor", "agents", "messages"]),
  live: keys<Live & { t: "live" }>()(["t", "agentId", "messageId", "offset", "delta"]),
  ack: keys<Extract<ServerFrame, { t: "ack" }>>()(["t", "clientId", "messageId"]),
  error: keys<Extract<ServerFrame, { t: "error" }>>()(["t", "clientId", "message"]),
};

/** Asserts obj has exactly the TS fields of `kind` (optional ones may be absent). */
function expectFields(kind: string, obj: Record<string, unknown>) {
  const want = FIELDS[kind];
  const optional = OPTIONAL[kind] ?? [];
  const got = Object.keys(obj);
  for (const k of got) expect(want, `${kind} has field "${k}" unknown to TS: ${JSON.stringify(obj)}`).toContain(k);
  for (const k of want) {
    if (!optional.includes(k)) expect(got, `${kind} lacks field "${k}": ${JSON.stringify(obj)}`).toContain(k);
  }
}

/** Checks the frame and every nested entity against the TS field lists. */
function expectExactShape(raw: Record<string, unknown>) {
  const t = raw.t as string;
  expectFields(t, raw);
  const msgs = (raw.messages as Record<string, unknown>[] | undefined) ?? [];
  const agents = (raw.agents as Record<string, unknown>[] | undefined) ?? [];
  for (const e of (raw.events as Record<string, unknown>[] | undefined) ?? []) {
    expectFields("event", e);
    const data = e.data as Record<string, unknown>;
    if (e.type === "agent.upserted") agents.push(data);
    else if (e.type === "message.upserted") msgs.push(data);
    else if (e.type === "agent.status") expect(Object.keys(data)).toEqual(["status"]);
  }
  for (const a of agents) expectFields("agent", a);
  for (const m of msgs) {
    expectFields("message", m);
    for (const st of (m.activity as Record<string, unknown>[] | undefined) ?? []) expectFields("step", st);
  }
}

/** Collects every object carrying a string `t` from the fixture file, whatever its outer shape. */
function framesIn(node: unknown, out: Record<string, unknown>[] = []): Record<string, unknown>[] {
  if (Array.isArray(node)) {
    for (const n of node) framesIn(n, out);
  } else if (node && typeof node === "object") {
    const o = node as Record<string, unknown>;
    if (typeof o.t === "string") out.push(o);
    else for (const v of Object.values(o)) framesIn(v, out);
  }
  return out;
}

/** Exhaustive switch: fails to compile if a frame type is added without handling. */
function describeServer(f: ServerFrame): string {
  switch (f.t) {
    case "events":
      return `${f.events.length} events to ${f.cursor}`;
    case "snapshot":
      return `snapshot ${f.cursor} ${f.agents.length}/${f.messages.length}`;
    case "live":
      return `live ${f.messageId}@${f.offset}+${f.delta.length}`;
    case "ack":
      return `ack ${f.clientId}->${f.messageId}`;
    case "error":
      return `error ${f.message}`;
  }
}

function describeClient(f: ClientFrame): string {
  switch (f.t) {
    case "hello":
      return `hello ${f.cursor}`;
    case "send":
      return `send ${f.clientId} ${f.agentId} ${f.text.length}`;
    case "history":
      return `history ${f.agentId} ${f.before} ${f.limit}`;
  }
}

describe("protocol fixtures", () => {
  it("parses every Go fixture", () => {
    const frames = framesIn(JSON.parse(readFileSync(fixturesPath, "utf8")));
    expect(frames.length).toBeGreaterThan(0);
    const seen = new Set<string>();
    for (const raw of frames) {
      const t = raw.t as string;
      seen.add(t);
      expectExactShape(raw);
      if ((SERVER_FRAME_TYPES as readonly string[]).includes(t)) {
        const f = parseServerFrame(raw);
        expect(f, `server frame ${t}: ${JSON.stringify(raw)}`).not.toBeNull();
        expect(describeServer(f!)).toBeTypeOf("string");
      } else if ((CLIENT_FRAME_TYPES as readonly string[]).includes(t)) {
        const f = parseClientFrame(raw);
        expect(f, `client frame ${t}: ${JSON.stringify(raw)}`).not.toBeNull();
        expect(describeClient(f!)).toBeTypeOf("string");
      } else {
        throw new Error(`fixture has unknown frame type ${t}`);
      }
    }
    for (const t of [...SERVER_FRAME_TYPES, ...CLIENT_FRAME_TYPES]) {
      expect(seen.has(t), `fixtures.json is missing a "${t}" frame`).toBe(true);
    }
  });
});

describe("frame parsing", () => {
  const message = {
    id: "m1",
    agentId: "default",
    clientId: "c1",
    role: "agent",
    text: "**pong**",
    state: "complete",
    createdAt: "2026-12-08T09:00:00Z",
  };
  const agent = {
    id: "default",
    name: "default",
    title: "Hermes",
    avatar: "",
    status: "",
    unread: 0,
  };

  it("accepts each well-formed server frame and narrows on t", () => {
    const frames = [
      {
        t: "events",
        cursor: 3,
        events: [
          { seq: 1, type: "agent.upserted", agentId: "default", data: agent },
          { seq: 2, type: "message.upserted", agentId: "default", data: message },
          { seq: 3, type: "agent.status", agentId: "default", data: { status: "Typing…" } },
        ],
      },
      { t: "snapshot", cursor: 9, agents: [agent], messages: [message] },
      { t: "live", agentId: "default", messageId: "m1", offset: 0, delta: "po" },
      { t: "ack", clientId: "c1", messageId: "m0" },
      { t: "error", message: "Couldn't reach Hermes. We'll keep trying." },
      { t: "error", clientId: "c1", message: "Couldn't reach Hermes. We'll keep trying." },
    ];
    for (const raw of frames) {
      const f = parseServerFrame(raw);
      expect(f).not.toBeNull();
      expect(f!.t).toBe(raw.t);
    }
    const ev = parseServerFrame(frames[0]);
    if (ev?.t !== "events") throw new Error("expected events");
    const [, m] = ev.events;
    if (m.type !== "message.upserted") throw new Error("expected message.upserted");
    expect(m.data.text).toBe("**pong**");
  });

  it("accepts each well-formed client frame", () => {
    for (const raw of [
      { t: "hello", cursor: 0 },
      { t: "send", clientId: "c1", agentId: "default", text: "hi" },
      { t: "history", agentId: "default", before: "m1", limit: 50 },
    ]) {
      expect(parseClientFrame(raw)?.t).toBe(raw.t);
    }
  });

  it("rejects malformed and unknown frames", () => {
    for (const raw of [
      null,
      42,
      "events",
      {},
      { t: "nope" },
      { t: "events", cursor: 1 },
      { t: "events", cursor: 1, events: [{ seq: 1, type: "message.upserted", agentId: "a", data: {} }] },
      { t: "live", agentId: "a", messageId: "m", offset: "0", delta: "x" },
      { t: "ack", clientId: "c" },
      { t: "error" },
      { t: "snapshot", cursor: 1, agents: [], messages: [{ id: "m" }] },
    ]) {
      expect(parseServerFrame(raw), JSON.stringify(raw)).toBeNull();
    }
    expect(parseClientFrame({ t: "send", clientId: "c", agentId: "a" })).toBeNull();
    expect(parseClientFrame({ t: "hello" })).toBeNull();
  });

  it("ignores events of unknown type instead of failing the frame", () => {
    const f = parseServerFrame({
      t: "events",
      cursor: 2,
      events: [
        { seq: 1, type: "future.thing", agentId: "a", data: {} },
        { seq: 2, type: "agent.status", agentId: "a", data: { status: "" } },
      ],
    });
    if (f?.t !== "events") throw new Error("expected events");
    expect(f.events.map((e) => e.type)).toEqual(["agent.status"]);
    expect(f.cursor).toBe(2);
  });
});
