// The up next tray, above the composer: messages sent while the bot was busy,
// waiting in Hermes's queue (not chat bubbles until Hermes runs them). Every
// one is a row, oldest first; the first says "Up next, after this reply", and
// a long queue scrolls within the tray. Each has a Steer pill (only when
// Hermes offers it) that hands it to the running reply, and a trash button
// that deletes it at once. Both need a connection, and a server copy: a send
// the server hasn't listed yet (still under its clientId) can't be touched.

import { useContext, useEffect, useRef, useState } from "preact/hooks";
import type { Message, QueueAction } from "../protocol";
import { currentChatKey, upNext } from "../store/chat";
import { queueAction } from "../sync/cardActions";
import { ConnectionContext } from "./ConnectionContext";
import { useAction } from "./useAction";

export interface UpNextTrayProps {
  agentId: string;
  online: boolean;
  /** Steers or deletes; rejects with a SyncError (shown through errorCopy). Defaults to the connection's (sync/actions' queueAction). */
  onAction?: (m: Message, action: QueueAction) => Promise<void>;
}

const FALLBACK_ERROR = "That couldn't be sent.";
const ERROR_MS = 6000;
const STEER_HOLD_MS = 10_000;

/** A steer tapped here: the row's state then, and which tap it was. */
interface Hold {
  was: string;
  n: number;
}

/** Still the optimistic copy: the server hasn't acked or listed it. */
const unlisted = (m: Message) => !!m.clientId && m.id === m.clientId;

export function UpNextTray({ agentId, online, onAction }: UpNextTrayProps) {
  const conn = useContext(ConnectionContext);
  const act = onAction ?? ((m: Message, a: QueueAction) => queueAction(conn, m, a));
  const all = upNext(currentChatKey(agentId)).value;
  // Rows with a delete in flight (hidden until the server drops them), and
  // rows steered from here, by the state they had then (shown as steering
  // until the server's copy changes state or leaves, so the pill can't come
  // back between the ack and the upsert).
  const [deleting, setDeleting] = useState<ReadonlySet<string>>(new Set());
  const [steering, setSteering] = useState<ReadonlyMap<string, Hold>>(new Map());
  // Each hold's safety timer, by hold; cleared on unmount.
  const timers = useRef(new Map<number, ReturnType<typeof setTimeout>>());
  const nextHold = useRef(0);
  useEffect(() => {
    const t = timers.current;
    return () => {
      for (const id of t.values()) clearTimeout(id);
      t.clear();
    };
  }, []);
  // Only the error is used: rows show their own state, and several can be in flight.
  const { error, run } = useAction();
  // An error shows for ERROR_MS; the next steer or delete clears it.
  const [faded, setFaded] = useState(false);
  const shownError = faded ? null : error;
  useEffect(() => {
    if (!error || faded) return;
    const t = setTimeout(() => setFaded(true), ERROR_MS);
    return () => clearTimeout(t);
  }, [error, faded]);

  // Forget deletes whose row has left, and steers the server has taken over.
  useEffect(() => {
    if (deleting.size === 0) return;
    const ids = new Set(all.map((m) => m.id));
    if ([...deleting].some((id) => !ids.has(id))) setDeleting(new Set([...deleting].filter((id) => ids.has(id))));
  }, [all, deleting]);
  useEffect(() => {
    if (steering.size === 0) return;
    const state = new Map(all.map((m) => [m.id, m.state]));
    const held = [...steering].filter(([id, h]) => state.get(id) === h.was);
    if (held.length !== steering.size) setSteering(new Map(held));
  }, [all, steering]);

  const list = all.filter((m) => !deleting.has(m.id));
  if (list.length === 0 && !shownError) return null;

  const without = (s: ReadonlySet<string>, id: string) => new Set([...s].filter((x) => x !== id));
  /** Drops row id's hold, if it is still hold n (a later steer has its own). */
  const unsteer = (id: string, n: number) =>
    setSteering((s) => {
      if (s.get(id)?.n !== n) return s;
      const next = new Map(s);
      next.delete(id);
      return next;
    });

  const steer = (m: Message) => {
    setFaded(false);
    const n = ++nextHold.current;
    setSteering((s) => new Map(s).set(m.id, { was: m.state, n }));
    const done = act(m, "steer");
    done.then(
      // Accepted: the server's copy takes over when it changes; should it
      // never (nothing to report), don't hold the row forever.
      () => {
        timers.current.set(
          n,
          setTimeout(() => {
            timers.current.delete(n);
            unsteer(m.id, n);
          }, STEER_HOLD_MS),
        );
      },
      () => unsteer(m.id, n), // run shows the error
    );
    void run(m.id, () => done, FALLBACK_ERROR);
  };

  const remove = (m: Message) => {
    setFaded(false);
    setDeleting((s) => new Set(s).add(m.id));
    const done = act(m, "cancel");
    done.catch(() => setDeleting((s) => without(s, m.id))); // run shows the error
    void run(m.id, () => done, FALLBACK_ERROR);
  };

  // Tapping the tray's buttons keeps the keyboard up, as the send button does.
  const keepFocus = (e: MouseEvent) => e.preventDefault();

  return (
    <section class="upnext" aria-label="Up next">
      {list.length > 0 && (
        <ul class="upnext-list">
          {list.map((m, i) => {
            const isSteering = m.state === "steering" || steering.has(m.id);
            const pending = unlisted(m);
            return (
              <li key={m.id} class={`upnext-row${isSteering ? " is-steering" : ""}${pending ? " is-pending" : ""}`}>
                <span class="upnext-icon" aria-hidden="true">
                  {i === 0 && <ClockIcon />}
                </span>
                <span class="upnext-main">
                  <span class="upnext-text">{m.text}</span>
                  {i === 0 && <span class="upnext-sub">Up next, after this reply</span>}
                </span>
                {isSteering ? (
                  <span class="upnext-steering">Steering…</span>
                ) : (
                  <>
                    {m.canSteer && !pending && (
                      <button
                        type="button"
                        class="upnext-steer"
                        disabled={!online}
                        onMouseDown={keepFocus}
                        onClick={() => steer(m)}
                      >
                        Steer
                      </button>
                    )}
                    <button
                      type="button"
                      class="upnext-trash"
                      aria-label="Delete"
                      disabled={!online || pending}
                      onMouseDown={keepFocus}
                      onClick={() => remove(m)}
                    >
                      <TrashIcon />
                    </button>
                  </>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {shownError && (
        <p class="upnext-error" role="alert">
          {shownError}
        </p>
      )}
    </section>
  );
}

// Tabler icons "clock" and "trash" (outline, MIT).
function ClockIcon() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
      <path d="M3 12a9 9 0 1 0 18 0a9 9 0 0 0 -18 0" />
      <path d="M12 7v5l3 3" />
    </svg>
  );
}

function TrashIcon() {
  return (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M4 7l16 0" />
      <path d="M10 11l0 6" />
      <path d="M14 11l0 6" />
      <path d="M5 7l1 12a2 2 0 0 0 2 2h8a2 2 0 0 0 2 -2l1 -12" />
      <path d="M9 7v-3a1 1 0 0 1 1 -1h4a1 1 0 0 1 1 1v3" />
    </svg>
  );
}
