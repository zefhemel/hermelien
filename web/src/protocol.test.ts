import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import {
  SERVER_FRAMES,
  is,
  parseServerFrame,
  type Agent,
  type ClientFrame,
  type Event,
  type Live,
  type Message,
  type Prompt,
  type Question,
  type QuestionAnswer,
  type ServerFrame,
  type Snapshot,
  type Status,
  type Step,
  type Task,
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
  message: ["sessionId", "clientId", "activity", "canSteer", "kind", "title", "taskId"],
  step: ["detail", "durationMs"],
  error: ["clientId"],
  prompt: ["sessionId", "expiresAt", "choices", "questions"],
  question: ["choices"],
  task: ["sessionId", "steps", "endedAt"],
  answer: ["sessionId", "choice", "answers"],
  questionAnswer: ["choices", "other", "skipped"],
  "task-action": ["sessionId", "text"],
  hello: ["features"],
  send: ["sessionId"],
  queueAction: ["sessionId"],
  view: ["sessionId"],
  live: ["sessionId"],
  status: ["sessionId"],
  ack: ["result"],
};
const FIELDS: Record<string, readonly string[]> = {
  agent: keys<Agent>()(["id", "name", "title", "avatar", "color", "shape", "status", "unread"]),
  message: keys<Message>()([
    "id",
    "agentId",
    "sessionId",
    "clientId",
    "role",
    "text",
    "state",
    "createdAt",
    "activity",
    "canSteer",
    "kind",
    "title",
    "taskId",
  ]),
  step: keys<Step>()(["id", "tool", "detail", "state", "durationMs"]),
  event: keys<Fields<Event>>()(["seq", "type", "agentId", "data"]),
  hello: keys<Extract<ClientFrame, { t: "hello" }>>()(["t", "cursor", "features"]),
  send: keys<Extract<ClientFrame, { t: "send" }>>()(["t", "clientId", "agentId", "sessionId", "text"]),
  answer: keys<Extract<ClientFrame, { t: "answer" }>>()(["t", "clientId", "promptId", "agentId", "sessionId", "choice", "answers"]),
  "task-action": keys<Extract<ClientFrame, { t: "task" }>>()(["t", "clientId", "taskId", "agentId", "sessionId", "action", "text"]),
  queueAction: keys<Extract<ClientFrame, { t: "queueAction" }>>()(["t", "clientId", "agentId", "sessionId", "messageId", "action"]),
  questionAnswer: keys<QuestionAnswer>()(["questionId", "choices", "other", "skipped"]),
  prompt: keys<Prompt>()([
    "id",
    "agentId",
    "sessionId",
    "kind",
    "state",
    "createdAt",
    "expiresAt",
    "messageId",
    "title",
    "detail",
    "cautious",
    "choices",
    "questions",
    "answer",
  ]),
  question: keys<Question>()(["id", "text", "choices", "recommended", "multi"]),
  task: keys<Task>()([
    "id",
    "agentId",
    "sessionId",
    "kind",
    "state",
    "title",
    "summary",
    "steps",
    "startedAt",
    "endedAt",
    "canSteer",
    "canStop",
    "messageId",
  ]),
  events: keys<Extract<ServerFrame, { t: "events" }>>()(["t", "events", "cursor"]),
  snapshot: keys<Snapshot & { t: "snapshot" }>()(["t", "cursor", "agents", "messages", "prompts", "tasks"]),
  live: keys<Live & { t: "live" }>()(["t", "agentId", "sessionId", "messageId", "offset", "delta"]),
  ack: keys<Extract<ServerFrame, { t: "ack" }>>()(["t", "clientId", "messageId", "result"]),
  error: keys<Extract<ServerFrame, { t: "error" }>>()(["t", "clientId", "message"]),
  ping: keys<Extract<ClientFrame, { t: "ping" }>>()(["t"]),
  visibility: keys<Extract<ClientFrame, { t: "visibility" }>>()(["t", "visible"]),
  pong: keys<Extract<ServerFrame, { t: "pong" }>>()(["t"]),
  view: keys<Extract<ClientFrame, { t: "view" }>>()(["t", "agentId", "sessionId"]),
  sessionsChanged: keys<Extract<ServerFrame, { t: "sessionsChanged" }>>()(["t", "agentId"]),
  chatClosed: keys<Extract<ServerFrame, { t: "chatClosed" }>>()(["t", "agentId", "sessionId", "reason"]),
  status: keys<Status>()(["status", "sessionId"]),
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
  type O = Record<string, unknown>;
  const t = raw.t as string;
  expectFields(t === "task" ? "task-action" : t, raw);
  for (const a of (raw.answers as O[] | undefined) ?? []) expectFields("questionAnswer", a);
  const msgs = [...((raw.messages as O[] | undefined) ?? [])];
  const agents = [...((raw.agents as O[] | undefined) ?? [])];
  const prompts = [...((raw.prompts as O[] | undefined) ?? [])];
  const tasks = [...((raw.tasks as O[] | undefined) ?? [])];
  for (const e of (raw.events as O[] | undefined) ?? []) {
    expectFields("event", e);
    const data = e.data as O;
    if (e.type === "agent.upserted") agents.push(data);
    else if (e.type === "message.upserted") msgs.push(data);
    else if (e.type === "prompt.upserted") prompts.push(data);
    else if (e.type === "task.upserted") tasks.push(data);
    else if (e.type === "agent.status") expectFields("status", data);
  }
  for (const a of agents) expectFields("agent", a);
  for (const m of msgs) {
    expectFields("message", m);
    for (const st of (m.activity as O[] | undefined) ?? []) expectFields("step", st);
  }
  for (const p of prompts) {
    expectFields("prompt", p);
    for (const q of (p.questions as O[] | undefined) ?? []) expectFields("question", q);
  }
  for (const k of tasks) {
    expectFields("task", k);
    for (const st of (k.steps as O[] | undefined) ?? []) expectFields("step", st);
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
      return `snapshot ${f.cursor} ${f.agents.length}/${f.messages.length}/${f.prompts.length}/${f.tasks.length}`;
    case "live":
      return `live ${f.messageId}@${f.offset}+${f.delta.length}`;
    case "ack":
      return `ack ${f.clientId}->${f.messageId} ${f.result ?? ""}`;
    case "error":
      return `error ${f.message}`;
    case "pong":
      return "pong";
    case "sessionsChanged":
      return `sessionsChanged ${f.agentId}`;
    case "chatClosed":
      return `chatClosed ${f.agentId}/${f.sessionId} ${f.reason}`;
  }
}

function describeClient(f: ClientFrame): string {
  switch (f.t) {
    case "hello":
      return `hello ${f.cursor}`;
    case "send":
      return `send ${f.clientId} ${f.agentId} ${f.text.length}`;
    case "answer":
      return `answer ${f.promptId} ${f.choice ?? ""} ${f.answers?.length ?? 0}`;
    case "task":
      return `task ${f.taskId} ${f.action}`;
    case "queueAction":
      return `queueAction ${f.messageId} ${f.action}`;
    case "ping":
      return "ping";
    case "visibility":
      return `visibility ${f.visible}`;
    case "view":
      return `view ${f.agentId} ${f.sessionId ?? ""}`;
  }
}

/** Every client frame tag (a missing or unknown one fails to compile). */
const CLIENT_TAGS: Record<ClientFrame["t"], true> = {
  hello: true,
  send: true,
  answer: true,
  task: true,
  queueAction: true,
  ping: true,
  visibility: true,
  view: true,
};

describe("protocol fixtures", () => {
  it("parses every Go fixture", () => {
    const frames = framesIn(JSON.parse(readFileSync(fixturesPath, "utf8")));
    expect(frames.length).toBeGreaterThan(0);
    const seen = new Set<string>();
    for (const raw of frames) {
      const t = raw.t as string;
      seen.add(t);
      expectExactShape(raw);
      if (Object.hasOwn(SERVER_FRAMES, t)) {
        const f = parseServerFrame(raw);
        expect(f, `server frame ${t}: ${JSON.stringify(raw)}`).not.toBeNull();
        expect(describeServer(f!)).toBeTypeOf("string");
      } else if (!Object.hasOwn(CLIENT_TAGS, t)) {
        // Client frames are validated by the server (internal/protocol's
        // Validate); here only their shape is checked, above.
        throw new Error(`fixture has unknown frame type ${t}`);
      }
    }
    for (const t of [...Object.keys(SERVER_FRAMES), ...Object.keys(CLIENT_TAGS)]) {
      expect(seen.has(t), `fixtures.json is missing a "${t}" frame`).toBe(true);
    }
    const eventTypes = new Set<string>();
    for (const raw of frames) {
      if (raw.t !== "events") continue;
      const f = parseServerFrame(raw);
      if (f?.t !== "events") throw new Error("expected events");
      for (const e of f.events) eventTypes.add(e.type);
    }
    for (const ty of ["agent.upserted", "message.upserted", "agent.status", "prompt.upserted", "task.upserted"]) {
      expect(eventTypes.has(ty), `fixtures.json has no "${ty}" event`).toBe(true);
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

  const prompt = {
    id: "p:1",
    agentId: "default",
    kind: "approval",
    state: "open",
    createdAt: "2026-12-08T09:00:00Z",
    expiresAt: "2026-12-08T09:05:00Z",
    messageId: "m1",
    title: "Hermes wants to delete a folder",
    detail: "rm -rf /tmp/x",
    cautious: true,
    choices: ["once", "deny"],
    answer: "",
  };
  const question = {
    ...prompt,
    id: "p:2",
    kind: "question",
    choices: undefined,
    cautious: false,
    questions: [
      { id: "q1", text: "Which?", choices: ["a", "b"], recommended: 1, multi: true },
      { id: "q2", text: "Why?", recommended: -1, multi: false },
    ],
  };
  const task = {
    id: "t:1",
    agentId: "default",
    kind: "subagent",
    state: "running",
    title: "Research",
    summary: "",
    steps: [{ id: "s1", tool: "web_search", state: "running" }],
    startedAt: "2026-12-08T09:00:00Z",
    canSteer: true,
    canStop: true,
    messageId: "",
  };

  it("validates prompts", () => {
    expect(is("Prompt", prompt)).toBe(true);
    expect(is("Prompt", question)).toBe(true);
    expect(is("Prompt", { ...prompt, kind: "on_computer", choices: undefined, expiresAt: undefined })).toBe(true);
    for (const state of ["open", "answered", "answered_elsewhere", "expired", "cancelled"]) {
      expect(is("Prompt", { ...prompt, state }), state).toBe(true);
    }
    for (const bad of [
      { ...prompt, kind: "sudo" },
      { ...prompt, state: "answering" },
      { ...prompt, choices: ["once", "session"] },
      { ...prompt, cautious: "yes" },
      { ...prompt, expiresAt: 5 },
      { ...prompt, title: undefined },
      { ...prompt, agentId: undefined },
      { ...question, questions: [{ id: "q1", text: "Which?", recommended: "0", multi: false }] },
      { ...question, questions: [{ id: "q1", text: "Which?", recommended: 0 }] },
      { ...question, questions: "q1" },
    ]) {
      expect(is("Prompt", bad), JSON.stringify(bad)).toBe(false);
    }
  });

  it("validates waiting messages", () => {
    const waiting = { ...message, role: "user", state: "queued", canSteer: true };
    for (const state of ["queued", "steering", "cancelled"]) {
      expect(is("Message", { ...waiting, state }), state).toBe(true);
    }
    expect(is("Message", { ...waiting, canSteer: undefined })).toBe(true);
    expect(is("Message", { ...waiting, canSteer: "yes" })).toBe(false);
    expect(is("Message", { ...waiting, state: "waiting" })).toBe(false);
  });

  it("validates tasks", () => {
    expect(is("Task", task)).toBe(true);
    expect(is("Task", { ...task, kind: "process", steps: undefined, endedAt: "2026-12-08T09:01:00Z" })).toBe(true);
    for (const state of ["running", "needs_you", "done", "failed", "cancelled"]) {
      expect(is("Task", { ...task, state }), state).toBe(true);
    }
    // A checklist's items not started yet.
    expect(is("Task", { ...task, kind: "turn", steps: [{ id: "1", tool: "todo", detail: "Run tests", state: "pending" }] })).toBe(true);
    for (const bad of [
      { ...task, kind: "cron" },
      { ...task, state: "paused" },
      { ...task, steps: [{ id: "s1" }] },
      { ...task, steps: [{ id: "s1", tool: "todo", state: "queued" }] },
      { ...task, canStop: undefined },
      { ...task, startedAt: undefined },
      { ...task, summary: null },
    ]) {
      expect(is("Task", bad), JSON.stringify(bad)).toBe(false);
    }
  });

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
      { t: "snapshot", cursor: 9, agents: [agent], messages: [message], prompts: [prompt], tasks: [task] },
      { t: "live", agentId: "default", messageId: "m1", offset: 0, delta: "po" },
      { t: "ack", clientId: "c1", messageId: "m0" },
      { t: "ack", clientId: "c2", messageId: "", result: "already_resolved" },
      { t: "ack", clientId: "c3", messageId: "", result: "done" },
      { t: "ack", clientId: "c4", messageId: "", result: "unavailable" },
      {
        t: "events",
        cursor: 5,
        events: [
          { seq: 4, type: "prompt.upserted", agentId: "default", data: prompt },
          { seq: 5, type: "task.upserted", agentId: "default", data: task },
        ],
      },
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

  it("types each client frame", () => {
    const frames: ClientFrame[] = [
      { t: "hello", cursor: 0 },
      { t: "send", clientId: "c1", agentId: "default", text: "hi" },
      { t: "answer", clientId: "c1", promptId: "p:1", agentId: "default", choice: "once" },
      {
        t: "answer",
        clientId: "c2",
        promptId: "p:2",
        agentId: "default",
        answers: [{ questionId: "q1", choices: ["a"], other: "x, \"y\"" }, { questionId: "q2", skipped: true }],
      },
      { t: "task", clientId: "c3", taskId: "t:1", agentId: "default", action: "stop" },
      { t: "task", clientId: "c4", taskId: "t:1", agentId: "default", action: "steer", text: "faster" },
      { t: "queueAction", clientId: "c5", agentId: "default", messageId: "u:c1", action: "steer" },
      { t: "queueAction", clientId: "c6", agentId: "default", messageId: "u:c1", action: "cancel" },
    ];
    expect(frames.map(describeClient)).toHaveLength(8);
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
      { t: "snapshot", cursor: 1, agents: [], messages: [], prompts: [{ id: "p" }], tasks: [] },
      { t: "snapshot", cursor: 1, agents: [], messages: [], prompts: [], tasks: [{ id: "t" }] },
      { t: "ack", clientId: "c", messageId: "", result: "maybe" },
      { t: "events", cursor: 1, events: [{ seq: 1, type: "prompt.upserted", agentId: "a", data: {} }] },
      { t: "events", cursor: 1, events: [{ seq: 1, type: "task.upserted", agentId: "a", data: {} }] },
    ]) {
      expect(parseServerFrame(raw), JSON.stringify(raw)).toBeNull();
    }
    // Malformed client frames are the server's to refuse: see
    // internal/protocol/validate_test.go.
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
