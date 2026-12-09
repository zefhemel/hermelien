// The task sheet: a background task's step log in plain words, its result,
// and (while it runs) a way to steer it with a new instruction or stop it.
// Stopping asks first. Both need a connection.

import { useContext, useState } from "preact/hooks";
import { isLiveTask } from "../model";
import type { Task, TaskAction } from "../protocol";
import { connection, tasks } from "../store/chat";
import { taskAction } from "../sync/cardActions";
import { ConnectionContext } from "./ConnectionContext";
import { Sheet } from "./Sheet";
import { STATE_WORD, TaskDot, elapsedText, stepText, useNow } from "./TaskCard";
import { useAction } from "./useAction";

export interface TaskSheetProps {
  task: Task;
  onClose: () => void;
  /** Defaults to the sync connection being online. */
  online?: boolean;
  /** Sends a stop or steer; rejects with a SyncError (shown through errorCopy). Defaults to the connection's (sync/actions' taskAction). */
  onAction?: (t: Task, action: TaskAction, text?: string) => Promise<void>;
}

/**
 * The sheet of the task ChatView has open, by chat key and id (Activity opens
 * other chats' tasks too), so it follows the task's updates. Nothing while
 * the task isn't in the store.
 */
export function OpenTask({ at: [chat, id], onClose }: { at: readonly [string, string]; onClose: () => void }) {
  const task = tasks(chat).value.find((t) => t.id === id);
  return task ? <TaskSheet task={task} onClose={onClose} /> : null;
}

const FALLBACK_ERROR = "Couldn't reach Hermes. Try again.";

export function TaskSheet({ task, onClose, online, onAction }: TaskSheetProps) {
  const conn = useContext(ConnectionContext);
  const act = onAction ?? ((t: Task, a: TaskAction, text?: string) => taskAction(conn, t, a, text));
  const isOnline = online ?? connection.value === "online";
  const live = isLiveTask(task);
  const now = useNow(live);
  const [confirming, setConfirming] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [draft, setDraft] = useState("");
  const [sent, setSent] = useState(false);
  const { isPending, error, run } = useAction();
  const sending = isPending("steer");

  // "Stopping…" stays once the stop is accepted, until the task ends.
  const stop = () => {
    setConfirming(false);
    setStopping(true);
    const done = act(task, "stop");
    done.catch(() => setStopping(false)); // run shows the error
    void run("stop", () => done, FALLBACK_ERROR);
  };

  const steer = () => {
    const text = draft.trim();
    if (!text || sending || !isOnline) return;
    setSent(false);
    const done = act(task, "steer", text);
    done.then(
      () => {
        setDraft("");
        setSent(true);
      },
      () => {}, // run shows the error
    );
    void run("steer", () => done, FALLBACK_ERROR);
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
