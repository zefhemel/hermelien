// The task sheet: a background task's step log in plain words, its result,
// and (while it runs) a way to steer it with a new instruction or stop it.
// Stopping asks first. Both need a connection.

import { useContext, useState } from "preact/hooks";
import type { Task, TaskAction } from "../protocol";
import { connection } from "../store/chat";
import { taskAction } from "../sync/actions";
import { ConnectionContext } from "./ConnectionContext";
import { errorCopy } from "./copy";
import { Sheet } from "./Sheet";
import { STATE_WORD, TaskDot, elapsedText, isLive, stepText, useNow } from "./TaskCard";

export interface TaskSheetProps {
  task: Task;
  onClose: () => void;
  /** Defaults to the sync connection being online. */
  online?: boolean;
  /** Sends a stop or steer; rejects with a message fit to show. Defaults to the store's. */
  onAction?: (t: Task, action: TaskAction, text?: string) => Promise<void>;
}

const FALLBACK_ERROR = "Couldn't reach Hermes. Try again.";
const message = (e: unknown) => errorCopy(e, FALLBACK_ERROR);

export function TaskSheet({ task, onClose, online, onAction }: TaskSheetProps) {
  const conn = useContext(ConnectionContext);
  const act = onAction ?? ((t: Task, a: TaskAction, text?: string) => taskAction(conn, t, a, text));
  const isOnline = online ?? connection.value === "online";
  const live = isLive(task);
  const now = useNow(live);
  const [confirming, setConfirming] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [draft, setDraft] = useState("");
  const [sending, setSending] = useState(false);
  const [sent, setSent] = useState(false);
  const [error, setError] = useState("");

  const stop = () => {
    setConfirming(false);
    setStopping(true);
    setError("");
    act(task, "stop").catch((e: unknown) => {
      setStopping(false);
      setError(message(e));
    });
  };

  const steer = () => {
    const text = draft.trim();
    if (!text || sending || !isOnline) return;
    setSending(true);
    setSent(false);
    setError("");
    act(task, "steer", text).then(
      () => {
        setSending(false);
        setDraft("");
        setSent(true);
      },
      (e: unknown) => {
        setSending(false);
        setError(message(e));
      },
    );
  };

  // A step still marked running when its task ended didn't get its own end.
  const steps = (task.steps ?? []).map((s) => (!live && s.state === "running" ? { ...s, state: "done" as const } : s));
  return (
    <Sheet title={task.title} onClose={onClose} class="task-sheet">
      <p class="task-status">
        <TaskDot state={task.state} />
        <span>{STATE_WORD[task.state]}</span>
        <span class="task-time">{elapsedText(task, now)}</span>
      </p>
      {!live && task.summary && task.summary !== STATE_WORD[task.state] && <p class="task-summary">{task.summary}</p>}
      {steps.length > 0 && (
        <ol class="task-steps">
          {steps.map((s) => (
            <li key={s.id} class={`is-${s.state}`}>
              <span class="task-step-mark" aria-hidden="true" />
              <span class="task-step-text">
                <span class="task-step-label">{stepText(s)}</span>
                {s.tool !== "todo" && s.detail && <code class="task-step-detail">{s.detail}</code>}
              </span>
            </li>
          ))}
        </ol>
      )}
      {live && task.canSteer && (
        <div class="task-steer">
          <textarea
            rows={2}
            maxLength={4000}
            placeholder="Tell it something…"
            aria-label="New instruction"
            value={draft}
            disabled={!isOnline || sending}
            onInput={(e) => {
              setDraft(e.currentTarget.value);
              setSent(false);
            }}
          />
          <div class="task-steer-row">
            {sent && <span class="task-note">Sent.</span>}
            <button
              type="button"
              class={`sheet-btn is-primary${sending ? " is-pending" : ""}`}
              disabled={!isOnline || sending || draft.trim() === ""}
              onClick={steer}
            >
              {sending && <span class="prompt-spinner" aria-hidden="true" />}
              Send
            </button>
          </div>
        </div>
      )}
      {live && task.canStop && (
        <div class="task-stop">
          {confirming ? (
            <div class="task-confirm" role="group" aria-label="Stop this?">
              <span>Stop this? It can't be picked up again.</span>
              <button type="button" class="sheet-btn" onClick={() => setConfirming(false)}>
                Keep going
              </button>
              <button type="button" class="sheet-btn is-quiet is-danger" disabled={!isOnline} onClick={stop}>
                Stop
              </button>
            </div>
          ) : stopping ? (
            <span class="task-note">Stopping…</span>
          ) : (
            <button type="button" class="sheet-btn is-quiet is-danger" disabled={!isOnline} onClick={() => setConfirming(true)}>
              Stop
            </button>
          )}
        </div>
      )}
      {live && (task.canSteer || task.canStop) && !isOnline && <p class="sheet-note">You're offline</p>}
      {error && (
        <p class="sheet-error" role="alert">
          {error}
        </p>
      )}
    </Sheet>
  );
}
