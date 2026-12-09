// Synthetic fake-gateway scripts (invented text, never copied from a real
// chat): one connection in the recordings' jsonl format (see
// internal/hermes/fakegw), answering Hermelien's start-up requests in the
// order it sends them (client.capabilities, session.list, session.resume,
// then the backfill's session.transcript). With `pendingReport`, a scheduled
// job's delivery runs right after the transcript answer: Hermes lists it as a
// started automation row, its turn opens and ends with a silent reply.
//
// chatsScript and chatsAnswers are chats.spec.ts's: an agent with a second
// chat, "Trip notes" (t1, its own replay epoch e2), next to the Bot Chat.

/** A transcript row as session.transcript answers it. */
export interface Row {
  role: "user" | "assistant" | "tool";
  text: string | null;
  /** Unix seconds. */
  timestamp: number;
  row_id: number | string;
  row_kind?: string;
  display_kind?: string | null;
  /** A user row's submission_id (its sender's clientId when Hermelien sent it). */
  display_metadata?: { submission_id: string };
}

export interface ScriptOptions {
  /** A scheduled job's report delivered live (its job title and markdown body). */
  pendingReport?: { title: string; body: string };
  /** The rows session.transcript answers with (oldest first). */
  transcript?: Row[];
  /**
   * More sessions for session.list, after the Bot Chat (s1). The fake gateway
   * answers later session.list calls (title lookups for @session chips) with
   * the same list.
   */
  sessions?: { id: string; title: string }[];
}

/** The text Hermes delivers a scheduled job's output with. */
export function cronText(title: string, body: string): string {
  return (
    `[Cronjob "${title}" output — scheduled job, not the user. ` +
    "Review it, act on anything that needs action, and summarize for the chat.]\n\n" +
    body
  );
}

const SESSION = "s1";
const ADMISSION = "adm-r1";

/** Builds one connection's lines: requests (the fake gateway matches them in order, by method) and what follows each. */
function recorder() {
  const lines: object[] = [];
  let t = 0;
  let id = 0;
  const seqs = new Map<string, number>();
  const frame = (dir: "in" | "out", f: Record<string, unknown>) =>
    lines.push({ dir, t_ms: t++, conn: 1, frame: { jsonrpc: "2.0", ...f } });
  return {
    frame,
    /** A request and its answer: a result, or `{ error }`. */
    call(method: string, answer: unknown, params: Record<string, unknown> = {}) {
      id++;
      frame("out", { id, method, params });
      const a = answer as { error?: unknown } | null;
      frame("in", a && typeof a === "object" && "error" in a ? { id, error: a.error } : { id, result: answer });
    },
    /** An event of session sid, numbered from 1 per session; in its replay epoch when one is given. */
    event(sid: string, epoch: string | undefined, type: string, payload: unknown, admission?: string) {
      const seq = (seqs.get(sid) ?? 0) + 1;
      seqs.set(sid, seq);
      frame("in", {
        method: "event",
        params: {
          type,
          session_id: sid,
          seq,
          ...(epoch ? { replay_epoch: epoch } : {}),
          ...(admission ? { admission_id: admission } : {}),
          payload,
        },
      });
    },
    /** The global "the session list changed" event. */
    sessionsChanged() {
      frame("in", { method: "event", params: { type: "sessions.changed", session_id: "", payload: {} } });
    },
    text: () => lines.map((l) => JSON.stringify(l)).join("\n") + "\n",
  };
}

type Recorder = ReturnType<typeof recorder>;

/** gateway.ready and the answers to Hermelien's start-up requests: the Bot Chat (s1) with its transcript. */
function botChatSetup(r: Recorder, transcript: Row[], sessions: object[]): void {
  r.frame("in", { method: "event", params: { type: "gateway.ready", payload: {} } });
  r.call("client.capabilities", {});
  r.call("session.list", {
    sessions: [{ id: SESSION, session_id: SESSION, resolved_id: SESSION, title: "Bot Chat" }, ...sessions],
  });
  r.call("session.resume", {
    session_id: SESSION,
    replay_epoch: "e1",
    last_sequence: 0,
    running: false,
    pending: [],
    prompts: [],
    open_requests: [],
  });
  r.call("session.transcript", { rows: transcript, next_cursor: "" });
}

export function syntheticScript(o: ScriptOptions): string {
  const r = recorder();
  botChatSetup(
    r,
    o.transcript ?? [],
    (o.sessions ?? []).map((s) => ({ id: s.id, session_id: s.id, resolved_id: s.id, title: s.title })),
  );
  if (o.pendingReport) {
    const event = (type: string, payload: unknown, admission?: string) => r.event(SESSION, undefined, type, payload, admission);
    const { title, body } = o.pendingReport;
    event("session.info", {
      running: true,
      pending: [
        {
          admission_id: ADMISSION,
          status: "started",
          automation: true,
          display_kind: null,
          text: cronText(title, body),
        },
      ],
    });
    event("message.start", {}, ADMISSION);
    event("message.complete", { text: "NO_REPLY" }, ADMISSION);
    event("session.info", { running: false, pending: [] });
  }
  return r.text();
}

// ---- chats.spec.ts ----

/** The second chat, and another listed one. */
export const TRIP = { id: "t1", title: "Trip notes" };
export const GARDEN = { id: "g1", title: "Garden plan" };

/** The Bot Chat's history. */
export const BOT_ROWS = { user: "Good morning", reply: `Morning! Your notes are in @session:default/${TRIP.id}.` };
/** Trip notes' history. */
export const TRIP_ROWS = { user: "What should I pack for Lisbon?", reply: "Light layers and comfortable shoes." };
/** Trip notes' turn: text streamed before the approval, the command it asks for, and the final reply. */
export const TRIP_TURN = {
  first: "Checking the forecast first.",
  command: "cat ~/trips/lisbon-forecast.txt",
  last: "Pack a rain jacket too.",
};
/**
 * An exchange typed in Trip notes on another app after its turn: only the
 * transcript read after the turn has it, so it shows only if that answer
 * is the one served (chats.spec.ts).
 */
export const TRIP_LATER = { user: "Any museums open on Monday?", reply: "The tile museum is closed; the Gulbenkian is open." };
/** A Bot Chat message that comes after Trip notes' turn (the turn flow): its sync point on every device. */
export const BOT_AFTER = "Reminder: water the plants tonight.";
/** The reply of Trip notes' wake-up turn after its background command. */
export const WAKE_REPLY = "The photo archive is ready.";

/**
 * What runs in Trip notes after the Bot Chat is set up:
 * - turn: a turn for the next prompt.submit (into Trip notes), streaming
 *   text, then asking to approve a command; once approved, the rest, then
 *   a Bot Chat message (BOT_AFTER);
 * - wake: Trip notes' resume is followed by a wake-up turn after a
 *   background command finished;
 * - archive: archive (a revision conflict, then the retry), then unarchive
 *   (the same), then sessions.changed.
 */
export type ChatsFlow = "turn" | "wake" | "archive" | "new";

/** The chat a New chat makes (the new flow): Hermes titles it from its first message. */
export const NEW_CHAT = {
  id: "n1",
  title: "Weekend in Porto",
  first: "Plan a weekend in Porto",
  reply: "Day one: the Ribeira and a boat on the Douro. Day two: Serralves.",
};

const TRIP_EPOCH = "e2";
const PROC = "proc_5ca1ab1e";

function tripResume(): object {
  return {
    session_id: TRIP.id,
    replay_epoch: TRIP_EPOCH,
    last_sequence: 0,
    revision: 4,
    running: false,
    pending: [],
    prompts: [],
    open_requests: [],
    info: { title: TRIP.title, archived: false },
  };
}

function conflict(revision: number): object {
  return {
    error: {
      code: 4001,
      message: "revision_conflict",
      data: { reason: "revision_conflict", revision, execution_generation: 0 },
    },
  };
}

/** The Bot Chat's transcript (chats.spec.ts). */
const botRows = (now: number): Row[] => [
  { role: "user", text: BOT_ROWS.user, timestamp: now - 600, row_id: 1 },
  { role: "assistant", text: BOT_ROWS.reply, timestamp: now - 590, row_id: 2 },
];

/** Trip notes' transcript before its turn. */
const tripRows = (now: number): Row[] => [
  { role: "user", text: TRIP_ROWS.user, timestamp: now - 400, row_id: 11 },
  { role: "assistant", text: TRIP_ROWS.reply, timestamp: now - 390, row_id: 12 },
];

/** Trip notes' turn (the turn flow) as its transcript stores it, sent with submission id sub. */
const tripTurnRows = (now: number, sub: string): Row[] => [
  { role: "user", text: "Pack my bag for Lisbon", timestamp: now - 30, row_id: 13, display_metadata: { submission_id: sub } },
  { role: "assistant", text: TRIP_TURN.first, timestamp: now - 25, row_id: 14 },
  { role: "tool", text: null, timestamp: now - 24, row_id: 15 },
  { role: "assistant", text: TRIP_TURN.last, timestamp: now - 20, row_id: 16 },
];

/** Trip notes' exchange after its turn, typed in another app (TRIP_LATER). */
const tripLaterRows = (now: number): Row[] => [
  { role: "user", text: TRIP_LATER.user, timestamp: now - 15, row_id: 17 },
  { role: "assistant", text: TRIP_LATER.reply, timestamp: now - 12, row_id: 18 },
];

export function chatsScript(flow: ChatsFlow): string {
  const now = Math.floor(Date.now() / 1000);
  const r = recorder();
  const trip = (type: string, payload: unknown, admission?: string) => r.event(TRIP.id, TRIP_EPOCH, type, payload, admission);
  botChatSetup(
    r,
    botRows(now),
    [{ id: TRIP.id, session_id: TRIP.id, resolved_id: TRIP.id, title: TRIP.title, source: "desktop" }],
  );

  switch (flow) {
    case "turn": {
      const adm = "adm-t1";
      const sub = "sub-t1";
      const pending = (status: string, generation: number | null) => [
        { admission_id: adm, input_id: sub, status, automation: false, display_kind: null, execution_generation: generation, text: "(the prompt)" },
      ];
      r.call(
        "prompt.submit",
        { admission_id: adm, status: "queued", outcome: null, execution_generation: null, ref: { session_id: TRIP.id } },
        { session_id: TRIP.id, submission_id: sub },
      );
      trip("session.info", { pending: pending("queued", null), running: false, revision: 4, execution_generation: 0 });
      trip("message.start", {}, adm);
      trip("session.info", { pending: pending("started", 1), running: true, revision: 4, execution_generation: 1 }, adm);
      trip("message.delta", { offset: 0, segment: 0, text: "Checking " }, adm);
      trip("message.delta", { offset: 9, segment: 0, text: TRIP_TURN.first.slice(9) }, adm);
      const tool = { name: "terminal", tool_name: "terminal", tool_id: "call-t1", tool_call_id: "call-t1", args: { command: TRIP_TURN.command } };
      trip("tool.start", { ...tool, context: TRIP_TURN.command }, adm);
      trip(
        "approval.request",
        {
          kind: "approval",
          prompt_id: "pr-t1",
          choices: ["once", "deny", "always"],
          command: TRIP_TURN.command,
          description: "read a file outside the workspace",
          execution_generation: 1,
          timeout_s: 300,
        },
        adm,
      );
      r.sessionsChanged();

      r.call("approval.respond", { prompt_id: "pr-t1", status: "resolved" }, { session_id: TRIP.id, prompt_id: "pr-t1" });
      trip("approval.settled", { prompt_id: "pr-t1", execution_generation: 1 }, adm);
      trip("tool.complete", { ...tool, is_error: false, result: '{"output": "rain likely", "exit_code": 0}' }, adm);
      trip("message.delta", { offset: 0, segment: 1, text: TRIP_TURN.last }, adm);
      const text = `${TRIP_TURN.first}\n\n${TRIP_TURN.last}`;
      trip(
        "message.complete",
        { admission_id: adm, text, content: text, outcome: "completed", status: "complete", persisted_turn: { complete: true, submission_id: sub } },
        adm,
      );
      trip("session.info", { pending: [], running: false, revision: 5, execution_generation: 1 }, adm);
      r.sessionsChanged();
      // Then a message in the Bot Chat: every device shows it, after all of the turn above.
      const home = (type: string, payload: unknown) => r.event(SESSION, "e1", type, payload, "adm-b1");
      home("message.start", {});
      home("message.delta", { offset: 0, segment: 0, text: BOT_AFTER });
      home("message.complete", { admission_id: "adm-b1", text: BOT_AFTER, content: BOT_AFTER, outcome: "completed", status: "complete" });
      // That turn was not announced, so the server reads the Bot Chat's
      // transcript for a report (server/reports.go): the next read, as it
      // was. The two after it (back in Trip notes; or a second device
      // opening it, whose view reconciles the chat first) have Trip notes'
      // turn, its reply split around the tool call as Hermes stores it; the
      // fake gateway maps sub to the caller's submission id. Earlier and
      // later reads get chatsAnswers' transcript: the cursors recorded here
      // keep these answers out of the fake's fallbacks (they match in order
      // only).
      r.call("session.transcript", { rows: botRows(now), next_cursor: "" }, { session_id: SESSION, cursor: "reports" });
      for (let i = 0; i < 2; i++) {
        r.call(
          "session.transcript",
          { next_cursor: null, rows: [...tripRows(now), ...tripTurnRows(now, sub), ...tripLaterRows(now)] },
          { session_id: TRIP.id, cursor: "after-turn" },
        );
      }
      break;
    }
    case "wake": {
      const adm = "adm-w1";
      const text = `[IMPORTANT: Background process ${PROC} completed normally (exit code 0).\nCommand: zip -r photos.zip photos\n]`;
      const pending = (status: string, generation: number | null) => [
        { admission_id: adm, input_id: `["completion","${PROC}",1]`, client: null, status, automation: true, display_kind: null, execution_generation: generation, text },
      ];
      r.call("session.resume", tripResume(), { session_id: TRIP.id });
      trip("session.info", { pending: pending("queued", null), running: false, revision: 4, execution_generation: 0 });
      trip("message.start", { display_kind: "process_complete", display_text: "Background Process Finished: zip -r photos.zip photos", text }, adm);
      trip("session.info", { pending: pending("started", 1), running: true, revision: 4, execution_generation: 1 }, adm);
      trip("message.delta", { offset: 0, segment: 0, text: WAKE_REPLY }, adm);
      trip("message.complete", { admission_id: adm, text: WAKE_REPLY, content: WAKE_REPLY, outcome: "completed", status: "complete" }, adm);
      trip("session.info", { pending: [], running: false, revision: 5, execution_generation: 1 }, adm);
      break;
    }
    case "new": {
      // The first message of a New chat: the chat is created (untitled),
      // opened, and the message runs its turn there. Its replay epoch: e3.
      const adm = "adm-n1";
      const sub = "sub-n1";
      const chat = (type: string, payload: unknown, admission?: string) => r.event(NEW_CHAT.id, "e3", type, payload, admission);
      const pending = (status: string, generation: number | null) => [
        { admission_id: adm, input_id: sub, status, automation: false, display_kind: null, execution_generation: generation, text: "(the prompt)" },
      ];
      r.call("session.create", { session_id: "rt-n1", stored_session_id: NEW_CHAT.id }, { source: "gui" });
      r.call(
        "session.resume",
        { session_id: NEW_CHAT.id, replay_epoch: "e3", last_sequence: 0, revision: 1, running: false, pending: [], prompts: [], open_requests: [] },
        { session_id: NEW_CHAT.id },
      );
      r.call(
        "prompt.submit",
        { admission_id: adm, status: "queued", outcome: null, execution_generation: null, ref: { session_id: NEW_CHAT.id } },
        { session_id: NEW_CHAT.id, submission_id: sub },
      );
      chat("session.info", { pending: pending("queued", null), running: false, revision: 1, execution_generation: 0 });
      chat("message.start", {}, adm);
      chat("session.info", { pending: pending("started", 1), running: true, revision: 1, execution_generation: 1 }, adm);
      chat("message.delta", { offset: 0, segment: 0, text: "Day one: " }, adm);
      chat("message.delta", { offset: 9, segment: 0, text: NEW_CHAT.reply.slice(9) }, adm);
      chat(
        "message.complete",
        { admission_id: adm, text: NEW_CHAT.reply, content: NEW_CHAT.reply, outcome: "completed", status: "complete", persisted_turn: { complete: true, submission_id: sub } },
        adm,
      );
      chat("session.info", { pending: [], running: false, revision: 2, execution_generation: 1 }, adm);
      // Titled during the turn: the lists after it name the chat. Recorded
      // with a cursor of their own, so they match in order only: the lists
      // before (the fake's fallbacks, chatsAnswers) don't have it.
      r.sessionsChanged();
      const row = (id: string, title: string, source: string, ago: number, preview: string) => ({
        id,
        session_id: id,
        resolved_id: id,
        title,
        source,
        started_at: now - 86_400,
        last_active_at: now - ago,
        message_count: 2,
        preview,
        last_reply: null,
        running: false,
      });
      const live = [row(NEW_CHAT.id, NEW_CHAT.title, "gui", 0, NEW_CHAT.first)];
      const stored = [row(TRIP.id, TRIP.title, "desktop", 300, TRIP_ROWS.user), row(GARDEN.id, GARDEN.title, "desktop", 7200, "Tomatoes or beans?")];
      // Enough for every list after the turn: the menu refetches on each
      // sessionsChanged, and the title watch while the chat is untitled.
      // Past the last, a list falls back to the first recorded (no new chat).
      for (let i = 0; i < 12; i++) {
        r.call("session.list", { scope: "live", sessions: live }, { cursor: "after-new-chat" });
        r.call("session.list", { scope: "stored", next_cursor: null, sessions: stored }, { cursor: "after-new-chat" });
      }
      // Its transcript, whenever it's read (the open's reconcile, the
      // switch's history page): still empty then.
      r.call("session.transcript", { rows: [], next_cursor: null }, { session_id: NEW_CHAT.id });
      break;
    }
    case "archive": {
      const mutate = (archived: boolean) => ({ session_id: GARDEN.id, operation: "archive", payload: { archived } });
      r.call("session.mutate", conflict(7), mutate(true));
      r.call("session.mutate", { archived: true, revision: 8 }, mutate(true));
      r.call("session.mutate", conflict(8), mutate(false));
      r.call("session.mutate", { archived: false, revision: 9 }, mutate(false));
      r.sessionsChanged();
      break;
    }
  }
  return r.text();
}

/**
 * chats.spec.ts's second recording, one the server never connects to: the
 * fake gateway's answers to requests that come in any order (it picks them
 * by method and scope, query and session_id): the catalog's lists, opening
 * and reading Trip notes, and closing it.
 */
export function chatsAnswers(): string {
  const now = Math.floor(Date.now() / 1000);
  const r = recorder();
  const row = (s: { id: string; title: string }, ago: number, preview: string) => ({
    id: s.id,
    session_id: s.id,
    resolved_id: s.id,
    title: s.title,
    source: "desktop",
    started_at: now - 86_400,
    last_active_at: now - ago,
    message_count: 2,
    preview,
    last_reply: null,
    running: false,
  });
  const stored = { scope: "stored", next_cursor: null, sessions: [row(TRIP, 300, TRIP_ROWS.user), row(GARDEN, 7200, "Tomatoes or beans?")] };
  r.call("session.list", { scope: "live", sessions: [] }, { scope: "live", picker: true, limit: 200 });
  r.call("session.list", stored, { scope: "stored", picker: true, limit: 50 });
  r.call("session.list", { ...stored, sessions: [stored.sessions[0]] }, { scope: "stored", picker: true, limit: 50, query: TRIP.id });
  r.call("session.resume", tripResume(), { session_id: TRIP.id });
  r.call(
    "session.transcript",
    {
      next_cursor: null,
      rows: tripRows(now),
    },
    { session_id: TRIP.id },
  );
  r.call("session.detach", {}, { session_id: TRIP.id });
  return r.text();
}
