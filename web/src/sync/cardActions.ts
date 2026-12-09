// The actions the cards chunk's components take (cards.ts): answer a prompt,
// act on a task, act on a waiting message, in the chat each belongs to
// (its sessionId; none for the Bot Chat). They take the connection, return
// typed results and fail with a SyncError (actions.ts); the words the user
// sees come from chat/copy.ts.

import type {
  AnswerFrame,
  AnswerResult,
  ApprovalChoice,
  Message,
  Prompt,
  QueueAction,
  QueueActionFrame,
  QuestionAnswer,
  Task,
  TaskAction,
  TaskActionFrame,
} from "../protocol";
import { keyOf } from "../model";
import { prompts, upsertPrompt } from "../store/chat";
import { newClientId, SyncError, type Requests } from "./actions";

const APPROVAL_SUMMARY: Record<ApprovalChoice, string> = {
  once: "Allowed once",
  always: "Always allowed",
  deny: "Not allowed",
};

/** The summary the server journals for an answer (see internal/translate). */
export function answerSummary(p: Prompt, a: { choice?: ApprovalChoice; answers?: QuestionAnswer[] }): string {
  if (a.choice) return APPROVAL_SUMMARY[a.choice];
  const byId = new Map((a.answers ?? []).map((x) => [x.questionId, x]));
  return (p.questions ?? [])
    .map((q) => {
      const x = byId.get(q.id);
      if (!x || x.skipped) return "skipped";
      const other = x.other?.trim() ?? "";
      // A single-choice question with free text sends Hermes the text only.
      if (!q.multi && other) return other;
      return [...(x.choices ?? []), ...(other ? [other] : [])].join(", ");
    })
    .join("; ");
}

/**
 * Answers a prompt. Resolves with Hermes's result once the server acks;
 * rejects with a SyncError, in which case the prompt stays open. Answers are
 * never queued while offline.
 */
export async function answerPrompt(
  conn: Requests,
  p: Prompt,
  a: { choice?: ApprovalChoice; answers?: QuestionAnswer[] },
): Promise<AnswerResult> {
  const frame: AnswerFrame = { t: "answer", clientId: newClientId(), promptId: p.id, agentId: p.agentId, sessionId: p.sessionId };
  if (a.choice) frame.choice = a.choice;
  else frame.answers = a.answers ?? [];
  const result = await conn.request(frame);
  // The journaled prompt usually arrives before the ack; if it hasn't, show
  // the outcome now (the journaled copy replaces this one when it comes).
  const cur = prompts(keyOf(p)).value.find((x) => x.id === p.id);
  if (cur && cur.state === "open") {
    upsertPrompt(
      result === "resolved"
        ? { ...cur, state: "answered", answer: answerSummary(cur, a) }
        : { ...cur, state: result === "expired" ? "expired" : "answered_elsewhere" },
    );
  }
  return result;
}

/** Stops or steers a task. Rejects with a SyncError. */
export async function taskAction(conn: Requests, t: Task, action: TaskAction, text?: string): Promise<void> {
  const frame: TaskActionFrame = { t: "task", clientId: newClientId(), taskId: t.id, agentId: t.agentId, sessionId: t.sessionId, action };
  if (action === "steer") frame.text = text ?? "";
  await conn.request(frame);
}

/**
 * Steers or cancels a waiting message. Rejects with a SyncError (code
 * "refused" and the result when Hermes refused). The state change arrives as
 * an ordinary message upsert; nothing is resent after a reconnect.
 */
export async function queueAction(conn: Requests, m: Message, action: QueueAction): Promise<void> {
  const frame: QueueActionFrame = {
    t: "queueAction",
    clientId: newClientId(),
    agentId: m.agentId,
    sessionId: m.sessionId,
    messageId: m.id,
    action,
  };
  const result = await conn.request(frame);
  // "gone": nothing to do any more. Hermes's refusals come as the ack's
  // result (the server's error frame follows, after it finds nothing to settle).
  if (result === "started" || result === "unavailable") throw new SyncError("refused", result, result);
}
