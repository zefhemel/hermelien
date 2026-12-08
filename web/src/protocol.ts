// TS mirror of internal/protocol (the Go types are the source of truth).
// Names and camelCase fields match the Go JSON tags one-to-one.

export interface Agent {
  id: string;
  name: string;
  title: string;
  avatar: string;
  /** Tint, a CSS color; "" (or absent, in caches from before it existed) for the default. */
  color?: string;
  /** Face shape ("squircle", "cloud", …); "" or absent for the default. */
  shape?: string;
  status: string;
  unread: number;
}

export type Role = "user" | "agent";

/** "sending" is client-only (an optimistic message not yet acked); the server never sends it. */
export type MessageState = "sending" | "streaming" | "complete" | "failed";

export interface Message {
  id: string;
  agentId: string;
  /** Set on user messages sent from a client; may be empty or absent otherwise. */
  clientId?: string;
  role: Role;
  /** Markdown. */
  text: string;
  state: MessageState;
  /** RFC 3339 timestamp. */
  createdAt: string;
  /** What the agent did while working on this reply (tool calls), in order. */
  activity?: Step[];
}

export type StepState = "running" | "done" | "failed";

/** One thing an agent did while working on a reply: a tool call. */
export interface Step {
  id: string;
  /** The agent's tool name, e.g. "terminal". */
  tool: string;
  /** A short description of the call (e.g. the command run). */
  detail?: string;
  state: StepState;
  durationMs?: number;
}

export interface AgentStatus {
  status: string;
}

interface EventBase {
  seq: number;
  agentId: string;
}
export interface AgentUpsertedEvent extends EventBase {
  type: "agent.upserted";
  data: Agent;
}
export interface MessageUpsertedEvent extends EventBase {
  type: "message.upserted";
  data: Message;
}
export interface AgentStatusEvent extends EventBase {
  type: "agent.status";
  data: AgentStatus;
}
export type Event = AgentUpsertedEvent | MessageUpsertedEvent | AgentStatusEvent;
export type EventType = Event["type"];

/** Streaming text delta; never journaled. */
export interface Live {
  agentId: string;
  messageId: string;
  offset: number;
  delta: string;
}

/** Latest state of every entity; at most the last 200 messages per agent. */
export interface Snapshot {
  cursor: number;
  agents: Agent[];
  messages: Message[];
}

// Client → server frames.
export interface HelloFrame {
  t: "hello";
  cursor: number;
}
export interface SendFrame {
  t: "send";
  clientId: string;
  agentId: string;
  text: string;
}
export interface HistoryFrame {
  t: "history";
  agentId: string;
  before: string;
  limit: number;
}
export type ClientFrame = HelloFrame | SendFrame | HistoryFrame;

// Server → client frames.
export interface EventsFrame {
  t: "events";
  events: Event[];
  cursor: number;
}
export interface SnapshotFrame extends Snapshot {
  t: "snapshot";
}
export interface LiveFrame extends Live {
  t: "live";
}
export interface AckFrame {
  t: "ack";
  clientId: string;
  messageId: string;
}
export interface ErrorFrame {
  t: "error";
  clientId?: string;
  message: string;
}
export type ServerFrame = EventsFrame | SnapshotFrame | LiveFrame | AckFrame | ErrorFrame;

export const CLIENT_FRAME_TYPES = ["hello", "send", "history"] as const satisfies readonly ClientFrame["t"][];
export const SERVER_FRAME_TYPES = [
  "events",
  "snapshot",
  "live",
  "ack",
  "error",
] as const satisfies readonly ServerFrame["t"][];

// ---- Runtime validation ----------------------------------------------------
// Frames arrive as untrusted JSON. The parsers check required fields and return
// null for anything malformed, so callers can narrow on `t` safely.

type Obj = Record<string, unknown>;
const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const isStr = (v: unknown): v is string => typeof v === "string";
const isNum = (v: unknown): v is number => typeof v === "number" && Number.isFinite(v);
const optStr = (v: unknown) => v === undefined || v === null || isStr(v);

const ROLES: readonly string[] = ["user", "agent"];
const STATES: readonly string[] = ["sending", "streaming", "complete", "failed"];
const STEP_STATES: readonly string[] = ["running", "done", "failed"];

export function isStep(v: unknown): v is Step {
  return (
    isObj(v) &&
    isStr(v.id) &&
    isStr(v.tool) &&
    optStr(v.detail) &&
    isStr(v.state) &&
    STEP_STATES.includes(v.state) &&
    (v.durationMs === undefined || isNum(v.durationMs))
  );
}

export function isAgent(v: unknown): v is Agent {
  return (
    isObj(v) &&
    isStr(v.id) &&
    isStr(v.name) &&
    isStr(v.title) &&
    isStr(v.avatar) &&
    optStr(v.color) &&
    optStr(v.shape) &&
    isStr(v.status) &&
    isNum(v.unread)
  );
}

export function isMessage(v: unknown): v is Message {
  return (
    isObj(v) &&
    isStr(v.id) &&
    isStr(v.agentId) &&
    optStr(v.clientId) &&
    isStr(v.role) &&
    ROLES.includes(v.role) &&
    isStr(v.text) &&
    isStr(v.state) &&
    STATES.includes(v.state) &&
    isStr(v.createdAt) &&
    (v.activity === undefined || v.activity === null || (Array.isArray(v.activity) && v.activity.every(isStep)))
  );
}

const isLive = (v: Obj) => isStr(v.agentId) && isStr(v.messageId) && isNum(v.offset) && isStr(v.delta);

/**
 * Parses one journal event. Returns `undefined` for an event type this client
 * does not know (newer server; skipped), `null` for a malformed known event.
 */
export function parseEvent(v: unknown): Event | null | undefined {
  if (!isObj(v) || !isNum(v.seq) || !isStr(v.type) || !isStr(v.agentId)) return null;
  switch (v.type) {
    case "agent.upserted":
      return isAgent(v.data) ? (v as unknown as Event) : null;
    case "message.upserted":
      return isMessage(v.data) ? (v as unknown as Event) : null;
    case "agent.status":
      return isObj(v.data) && isStr(v.data.status) ? (v as unknown as Event) : null;
    default:
      return undefined;
  }
}

export function parseServerFrame(v: unknown): ServerFrame | null {
  if (!isObj(v) || !isStr(v.t)) return null;
  switch (v.t) {
    case "events": {
      if (!isNum(v.cursor) || !Array.isArray(v.events)) return null;
      const events: Event[] = [];
      for (const raw of v.events) {
        const e = parseEvent(raw);
        if (e === null) return null;
        if (e) events.push(e);
      }
      return { t: "events", cursor: v.cursor, events };
    }
    case "snapshot":
      return isNum(v.cursor) &&
        Array.isArray(v.agents) &&
        v.agents.every(isAgent) &&
        Array.isArray(v.messages) &&
        v.messages.every(isMessage)
        ? (v as unknown as SnapshotFrame)
        : null;
    case "live":
      return isLive(v) ? (v as unknown as LiveFrame) : null;
    case "ack":
      return isStr(v.clientId) && isStr(v.messageId) ? (v as unknown as AckFrame) : null;
    case "error":
      return isStr(v.message) && optStr(v.clientId) ? (v as unknown as ErrorFrame) : null;
    default:
      return null;
  }
}

export function parseClientFrame(v: unknown): ClientFrame | null {
  if (!isObj(v) || !isStr(v.t)) return null;
  switch (v.t) {
    case "hello":
      return isNum(v.cursor) ? (v as unknown as HelloFrame) : null;
    case "send":
      return isStr(v.clientId) && isStr(v.agentId) && isStr(v.text) ? (v as unknown as SendFrame) : null;
    case "history":
      return isStr(v.agentId) && isStr(v.before) && isNum(v.limit) ? (v as unknown as HistoryFrame) : null;
    default:
      return null;
  }
}
