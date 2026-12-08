// The wire protocol. Its types are generated from the Go package
// internal/protocol (protocol.gen.ts, `go generate ./internal/protocol`);
// this file adds what only the client has, and the runtime validation of
// what the server sends.

import { ENUMS, EVENT_DATA, SCHEMAS, SERVER_FRAMES } from "./protocol.gen";
import type { Event, Message as WireMessage, MessageState as WireMessageState, ServerFrame, Wire } from "./protocol.gen";

export * from "./protocol.gen";
/** A message as the server sends it (never "sending"). */
export type { WireMessage };

/**
 * Where a message is in its life. "sending" is client-only (an optimistic message
 * not yet acked); the server never sends it. "queued", "steering" and "cancelled"
 * are waiting messages (user messages only): held in Hermes's queue until the
 * current reply ends, not chat bubbles until they become "complete". "silent" is
 * an agent reply that ended with nothing to say: never a chat bubble.
 */
export type MessageState = WireMessageState | "sending";

/** One chat bubble, as the client keeps it (it may be "sending"). */
export interface Message extends Omit<WireMessage, "state"> {
  state: MessageState;
}

/** The most UTF-8 bytes a sent message may have (the server refuses more). */
export const MAX_SEND_BYTES = 64 * 1024;

// ---- Runtime validation ----------------------------------------------------
// Frames arrive as untrusted JSON. The generated specs (SCHEMAS) say what each
// type must hold; the parsers return null for anything malformed, so callers
// can narrow on `t` safely.

type Obj = Record<string, unknown>;
const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const isNum = (v: unknown): v is number => typeof v === "number" && Number.isFinite(v);
const own = <V,>(o: Readonly<Partial<Record<string, V>>>, k: string): V | undefined =>
  Object.hasOwn(o, k) ? o[k] : undefined;

/** Checks v against a spec (see protocol.gen.ts). */
function check(spec: string, v: unknown): boolean {
  if (spec.endsWith("?")) return v === undefined || v === null || check(spec.slice(0, -1), v);
  if (spec.includes("|")) return spec.split("|").some((s) => check(s, v));
  if (spec.endsWith("[]")) return Array.isArray(v) && v.every((x) => check(spec.slice(0, -2), x));
  if (spec === "number") return isNum(v);
  if (spec === "string" || spec === "boolean") return typeof v === spec;
  const values = own(ENUMS, spec);
  if (values) return typeof v === "string" && values.includes(v);
  const fields = own(SCHEMAS, spec);
  return !!fields && isObj(v) && Object.entries(fields).every(([k, s]) => check(s, v[k]));
}

/** Whether v is a well-formed `name` (one of the types a client receives). */
export const is = <K extends keyof Wire>(name: K, v: unknown): v is Wire[K] => check(name, v);

const isEvent = (v: unknown, data: keyof Wire): v is Event =>
  isObj(v) && isNum(v.seq) && typeof v.agentId === "string" && check(data, v.data);

/**
 * Parses one journal event. Returns `undefined` for an event type this client
 * does not know (newer server; skipped), `null` for a malformed known event.
 */
export function parseEvent(v: unknown): Event | null | undefined {
  if (!isObj(v) || !isNum(v.seq) || typeof v.type !== "string" || typeof v.agentId !== "string") return null;
  const data = own(EVENT_DATA, v.type);
  if (!data) return undefined;
  return isEvent(v, data) ? v : null;
}

export function parseServerFrame(v: unknown): ServerFrame | null {
  if (!isObj(v) || typeof v.t !== "string") return null;
  if (v.t === "events") {
    if (!isNum(v.cursor) || !Array.isArray(v.events)) return null;
    const events: Event[] = [];
    for (const raw of v.events) {
      const e = parseEvent(raw);
      if (e === null) return null;
      if (e) events.push(e);
    }
    return { t: "events", cursor: v.cursor, events };
  }
  const name = own(SERVER_FRAMES, v.t);
  return name && is(name, v) ? v : null;
}
