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

/**
 * "sending" is client-only (an optimistic message not yet acked); the server never sends it.
 * "queued", "steering" and "cancelled" are waiting messages (user messages only): held in
 * Hermes's queue until the current reply ends, not chat bubbles until they become "complete".
 */
export type MessageState = "sending" | "streaming" | "complete" | "failed" | "queued" | "steering" | "cancelled";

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
  /** A waiting message ("queued") Hermes can hand to the running reply. */
  canSteer?: boolean;
}

export type StepState = "running" | "done" | "failed" | "pending";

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

export type PromptKind = "approval" | "question" | "on_computer";
export type PromptState = "open" | "answered" | "answered_elsewhere" | "expired" | "cancelled";
/** Approval choices, in the order the buttons show them. */
export type ApprovalChoice = "once" | "always" | "deny";
/** Result of an answer, carried by its ack. */
export type AnswerResult = "resolved" | "already_resolved" | "expired";
/** Result of a queue action, carried by its ack. */
export type QueueResult = "done" | "started" | "gone" | "unavailable";

/** Something the agent is waiting on the owner for. */
export interface Prompt {
  id: string;
  agentId: string;
  kind: PromptKind;
  state: PromptState;
  /** RFC 3339 timestamp. */
  createdAt: string;
  /** RFC 3339 timestamp; absent when the agent waits indefinitely or it is unknown. */
  expiresAt?: string;
  /** The agent message the prompt belongs to; "" if unknown. */
  messageId: string;
  /** Plain-language sentence, e.g. "Hermes wants to delete a folder". */
  title: string;
  /** The command or an extra line; may be "". */
  detail: string;
  /** The agent's safety check advised against it. */
  cautious: boolean;
  /** Approvals: the choices offered, a subset of once|always|deny in that order. */
  choices?: ApprovalChoice[];
  /** Questions: the questions asked, in order. */
  questions?: Question[];
  /** Human summary of the answer once answered, else "". */
  answer: string;
}

export interface Question {
  id: string;
  text: string;
  /** Absent or empty: free text only. */
  choices?: string[];
  /** Index of the recommended choice, -1 for none. */
  recommended: number;
  /** Several choices may be picked. */
  multi: boolean;
}

export type TaskKind = "subagent" | "process" | "turn";
export type TaskState = "running" | "needs_you" | "done" | "failed" | "cancelled";

/** A piece of background work: a delegated subagent, a background process, or a long turn. */
export interface Task {
  id: string;
  agentId: string;
  kind: TaskKind;
  state: TaskState;
  title: string;
  summary: string;
  steps?: Step[];
  /** RFC 3339 timestamp. */
  startedAt: string;
  /** RFC 3339 timestamp; absent while running. */
  endedAt?: string;
  canSteer: boolean;
  canStop: boolean;
  /** The agent message the task belongs to; "" if unknown. */
  messageId: string;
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
export interface PromptUpsertedEvent extends EventBase {
  type: "prompt.upserted";
  data: Prompt;
}
export interface TaskUpsertedEvent extends EventBase {
  type: "task.upserted";
  data: Task;
}
export type Event =
  | AgentUpsertedEvent
  | MessageUpsertedEvent
  | AgentStatusEvent
  | PromptUpsertedEvent
  | TaskUpsertedEvent;
export type EventType = Event["type"];

/** Streaming text delta; never journaled. */
export interface Live {
  agentId: string;
  messageId: string;
  offset: number;
  delta: string;
}

/**
 * Latest state of every entity: at most the last 200 messages per agent, the
 * open prompts, and running tasks plus those that ended within 24 hours.
 */
export interface Snapshot {
  cursor: number;
  agents: Agent[];
  messages: Message[];
  prompts: Prompt[];
  tasks: Task[];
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
/** Answer to one question: picked choices, free text ("Other"), or skipped. */
export interface QuestionAnswer {
  questionId: string;
  choices?: string[];
  other?: string;
  skipped?: boolean;
}
/** Answers a prompt: `choice` for an approval, `answers` (one per question, in order) for questions. */
export interface AnswerFrame {
  t: "answer";
  clientId: string;
  promptId: string;
  agentId: string;
  choice?: ApprovalChoice;
  answers?: QuestionAnswer[];
}
export type TaskAction = "stop" | "steer";
/** Stops a task, or steers it with new instructions (`text`). */
export interface TaskActionFrame {
  t: "task";
  clientId: string;
  taskId: string;
  agentId: string;
  action: TaskAction;
  text?: string;
}
export type QueueAction = "steer" | "cancel";
/** Steers or cancels a waiting message (`messageId`, a user message in "queued"). */
export interface QueueActionFrame {
  t: "queueAction";
  clientId: string;
  agentId: string;
  messageId: string;
  action: QueueAction;
}
/** Asks the server for a pong: is this socket still alive? */
export interface PingFrame {
  t: "ping";
}
export type ClientFrame =
  | HelloFrame
  | SendFrame
  | HistoryFrame
  | AnswerFrame
  | TaskActionFrame
  | QueueActionFrame
  | PingFrame;

/** The most UTF-8 bytes a sent message may have (the server refuses more). */
export const MAX_SEND_BYTES = 64 * 1024;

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
/** Acks a send (`messageId` set), or an answer or queue action (`result` set, `messageId` ""). */
export interface AckFrame {
  t: "ack";
  clientId: string;
  messageId: string;
  result?: AnswerResult | QueueResult;
}
export interface ErrorFrame {
  t: "error";
  clientId?: string;
  message: string;
}
/** The answer to a ping. */
export interface PongFrame {
  t: "pong";
}
export type ServerFrame = EventsFrame | SnapshotFrame | LiveFrame | AckFrame | ErrorFrame | PongFrame;

export const CLIENT_FRAME_TYPES = [
  "hello",
  "send",
  "history",
  "answer",
  "task",
  "queueAction",
  "ping",
] as const satisfies readonly ClientFrame["t"][];
export const SERVER_FRAME_TYPES = [
  "events",
  "snapshot",
  "live",
  "ack",
  "error",
  "pong",
] as const satisfies readonly ServerFrame["t"][];

// ---- Runtime validation ----------------------------------------------------
// Frames arrive as untrusted JSON. The parsers check required fields and return
// null for anything malformed, so callers can narrow on `t` safely.

type Obj = Record<string, unknown>;
const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const isStr = (v: unknown): v is string => typeof v === "string";
const isNum = (v: unknown): v is number => typeof v === "number" && Number.isFinite(v);
const optStr = (v: unknown) => v === undefined || v === null || isStr(v);
const isBool = (v: unknown): v is boolean => typeof v === "boolean";
const isOneOf = (list: readonly string[], v: unknown): v is string => isStr(v) && list.includes(v);
const optArr = (v: unknown, ok: (x: unknown) => boolean) =>
  v === undefined || v === null || (Array.isArray(v) && v.every(ok));

const ROLES: readonly string[] = ["user", "agent"];
const STATES: readonly string[] = ["sending", "streaming", "complete", "failed", "queued", "steering", "cancelled"];
const STEP_STATES: readonly string[] = ["running", "done", "failed", "pending"];
const PROMPT_KINDS: readonly string[] = ["approval", "question", "on_computer"];
const PROMPT_STATES: readonly string[] = ["open", "answered", "answered_elsewhere", "expired", "cancelled"];
const APPROVAL_CHOICES: readonly string[] = ["once", "always", "deny"];
const ACK_RESULTS: readonly string[] = [
  "resolved",
  "already_resolved",
  "expired",
  "done",
  "started",
  "gone",
  "unavailable",
];
const TASK_KINDS: readonly string[] = ["subagent", "process", "turn"];
const TASK_STATES: readonly string[] = ["running", "needs_you", "done", "failed", "cancelled"];
const TASK_ACTIONS: readonly string[] = ["stop", "steer"];
const QUEUE_ACTIONS: readonly string[] = ["steer", "cancel"];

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
    (v.activity === undefined || v.activity === null || (Array.isArray(v.activity) && v.activity.every(isStep))) &&
    (v.canSteer === undefined || isBool(v.canSteer))
  );
}

export function isQuestion(v: unknown): v is Question {
  return (
    isObj(v) &&
    isStr(v.id) &&
    isStr(v.text) &&
    optArr(v.choices, isStr) &&
    isNum(v.recommended) &&
    isBool(v.multi)
  );
}

export function isPrompt(v: unknown): v is Prompt {
  return (
    isObj(v) &&
    isStr(v.id) &&
    isStr(v.agentId) &&
    isOneOf(PROMPT_KINDS, v.kind) &&
    isOneOf(PROMPT_STATES, v.state) &&
    isStr(v.createdAt) &&
    optStr(v.expiresAt) &&
    isStr(v.messageId) &&
    isStr(v.title) &&
    isStr(v.detail) &&
    isBool(v.cautious) &&
    optArr(v.choices, (c) => isOneOf(APPROVAL_CHOICES, c)) &&
    optArr(v.questions, isQuestion) &&
    isStr(v.answer)
  );
}

export function isTask(v: unknown): v is Task {
  return (
    isObj(v) &&
    isStr(v.id) &&
    isStr(v.agentId) &&
    isOneOf(TASK_KINDS, v.kind) &&
    isOneOf(TASK_STATES, v.state) &&
    isStr(v.title) &&
    isStr(v.summary) &&
    optArr(v.steps, isStep) &&
    isStr(v.startedAt) &&
    optStr(v.endedAt) &&
    isBool(v.canSteer) &&
    isBool(v.canStop) &&
    isStr(v.messageId)
  );
}

const isQuestionAnswer = (v: unknown): v is QuestionAnswer =>
  isObj(v) &&
  isStr(v.questionId) &&
  optArr(v.choices, isStr) &&
  optStr(v.other) &&
  (v.skipped === undefined || v.skipped === null || isBool(v.skipped));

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
    case "prompt.upserted":
      return isPrompt(v.data) ? (v as unknown as Event) : null;
    case "task.upserted":
      return isTask(v.data) ? (v as unknown as Event) : null;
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
        v.messages.every(isMessage) &&
        Array.isArray(v.prompts) &&
        v.prompts.every(isPrompt) &&
        Array.isArray(v.tasks) &&
        v.tasks.every(isTask)
        ? (v as unknown as SnapshotFrame)
        : null;
    case "live":
      return isLive(v) ? (v as unknown as LiveFrame) : null;
    case "ack":
      return isStr(v.clientId) &&
        isStr(v.messageId) &&
        (v.result === undefined || v.result === null || isOneOf(ACK_RESULTS, v.result))
        ? (v as unknown as AckFrame)
        : null;
    case "error":
      return isStr(v.message) && optStr(v.clientId) ? (v as unknown as ErrorFrame) : null;
    case "pong":
      return { t: "pong" };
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
    case "answer": {
      if (!isStr(v.clientId) || !isStr(v.promptId) || !isStr(v.agentId)) return null;
      const hasChoice = v.choice !== undefined && v.choice !== null;
      const hasAnswers = v.answers !== undefined && v.answers !== null;
      if (hasChoice === hasAnswers) return null; // exactly one of the two
      if (hasChoice && !isOneOf(APPROVAL_CHOICES, v.choice)) return null;
      if (hasAnswers && !(Array.isArray(v.answers) && v.answers.every(isQuestionAnswer))) return null;
      return v as unknown as AnswerFrame;
    }
    case "task":
      return isStr(v.clientId) &&
        isStr(v.taskId) &&
        isStr(v.agentId) &&
        isOneOf(TASK_ACTIONS, v.action) &&
        optStr(v.text) &&
        (v.action !== "steer" || (isStr(v.text) && v.text.trim() !== ""))
        ? (v as unknown as TaskActionFrame)
        : null;
    case "queueAction":
      return isStr(v.clientId) && isStr(v.agentId) && isStr(v.messageId) && isOneOf(QUEUE_ACTIONS, v.action)
        ? (v as unknown as QueueActionFrame)
        : null;
    case "ping":
      return { t: "ping" };
    default:
      return null;
  }
}
