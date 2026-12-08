// Synthetic fake-gateway scripts (invented text, never copied from a real
// chat): one connection in the recordings' jsonl format (see
// internal/hermes/fakegw), answering Hermelien's start-up requests in the
// order it sends them (client.capabilities, session.list, session.resume,
// then the backfill's session.transcript). With `pendingReport`, a scheduled
// job's delivery runs right after the transcript answer: Hermes lists it as a
// started automation row, its turn opens and ends with a silent reply.

/** A transcript row as session.transcript answers it. */
export interface Row {
  role: "user" | "assistant" | "tool";
  text: string | null;
  /** Unix seconds. */
  timestamp: number;
  row_id: number | string;
  row_kind?: string;
  display_kind?: string | null;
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

export function syntheticScript(o: ScriptOptions): string {
  const lines: object[] = [];
  let t = 0;
  let id = 0;
  let seq = 0;
  const frame = (dir: "in" | "out", f: Record<string, unknown>) =>
    lines.push({ dir, t_ms: t++, conn: 1, frame: { jsonrpc: "2.0", ...f } });
  const call = (method: string, result: unknown) => {
    id++;
    frame("out", { id, method, params: {} });
    frame("in", { id, result });
  };
  const event = (type: string, payload: unknown, admission?: string) =>
    frame("in", {
      method: "event",
      params: { type, session_id: SESSION, seq: ++seq, ...(admission ? { admission_id: admission } : {}), payload },
    });

  frame("in", { method: "event", params: { type: "gateway.ready", payload: {} } });
  call("client.capabilities", {});
  call("session.list", {
    sessions: [
      { id: SESSION, session_id: SESSION, resolved_id: SESSION, title: "Bot Chat" },
      ...(o.sessions ?? []).map((s) => ({ id: s.id, session_id: s.id, resolved_id: s.id, title: s.title })),
    ],
  });
  call("session.resume", {
    session_id: SESSION,
    replay_epoch: "e1",
    last_sequence: 0,
    running: false,
    pending: [],
    prompts: [],
    open_requests: [],
  });
  call("session.transcript", { rows: o.transcript ?? [], next_cursor: "" });

  if (o.pendingReport) {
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
  return lines.map((l) => JSON.stringify(l)).join("\n") + "\n";
}
