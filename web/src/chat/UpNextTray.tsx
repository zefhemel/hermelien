// The up next tray, above the composer: messages sent while the bot was busy,
// waiting in Hermes's queue (not chat bubbles until Hermes runs them). One
// shows with "Up next, after this reply"; several show the oldest and
// "+N more", and a tap lists them all. Each has a Steer pill (only when
// Hermes offers it) that hands it to the running reply, and a trash button
// that deletes it at once. Both need a connection, and a server copy: a send
// the server hasn't listed yet (still under its clientId) can't be touched.

import { useEffect, useRef, useState } from "preact/hooks";
import type { Message, QueueAction } from "../protocol";
import { queueAction, upNext } from "../store/chat";

export interface UpNextTrayProps {
  agentId: string;
  online: boolean;
  /** Steers or deletes; rejects with a message fit to show. Defaults to the store's. */
  onAction?: (m: Message, action: QueueAction) => Promise<void>;
}

const FALLBACK_ERROR = "That couldn't be sent.";
const ERROR_MS = 6000;
const STEER_HOLD_MS = 10_000;
const message = (e: unknown) => (e instanceof Error && e.message ? e.message : FALLBACK_ERROR);

/** A steer tapped here: the row's state then, and which tap it was. */
interface Hold {
  was: string;
  n: number;
}

/** Still the optimistic copy: the server hasn't acked or listed it. */
const unlisted = (m: Message) => !!m.clientId && m.id === m.clientId;

export function UpNextTray({ agentId, online, onAction = queueAction }: UpNextTrayProps) {
  const all = upNext(agentId).value;
  const [expanded, setExpanded] = useState(false);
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
  const [error, setError] = useState("");

  useEffect(() => {
    if (!error) return;
    const t = setTimeout(() => setError(""), ERROR_MS);
    return () => clearTimeout(t);
  }, [error]);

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
  // Down to one: the next batch starts folded again.
  useEffect(() => {
    if (expanded && list.length <= 1) setExpanded(false);
  }, [expanded, list.length]);

  if (list.length === 0 && !error) return null;
  const open = expanded && list.length > 1;
  const shown = open ? list : list.slice(0, 1);
  const more = list.length - 1;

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
    setError("");
    const n = ++nextHold.current;
    setSteering((s) => new Map(s).set(m.id, { was: m.state, n }));
    onAction(m, "steer").then(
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
      (e: unknown) => {
        unsteer(m.id, n);
        setError(message(e));
      },
    );
  };

  const remove = (m: Message) => {
    setError("");
    setDeleting((s) => new Set(s).add(m.id));
    onAction(m, "cancel").catch((e: unknown) => {
      setDeleting((s) => without(s, m.id));
      setError(message(e));
    });
  };

  // Tapping the tray's buttons keeps the keyboard up, as the send button does.
  const keepFocus = (e: MouseEvent) => e.preventDefault();

  return (
    <section class="upnext" aria-label="Up next">
      {shown.length > 0 && (
        <ul class="upnext-list">
          {shown.map((m, i) => {
            const isSteering = m.state === "steering" || steering.has(m.id);
            const pending = unlisted(m);
            const text = <span class="upnext-text">{m.text}</span>;
            const sub = i === 0 && (
              <span class="upnext-sub">
                Up next, after this reply
                {!open && more > 0 && <span class="upnext-more"> · +{more} more</span>}
              </span>
            );
            return (
              <li key={m.id} class={`upnext-row${isSteering ? " is-steering" : ""}${pending ? " is-pending" : ""}`}>
                <span class="upnext-icon" aria-hidden="true">
                  {i === 0 && <ClockIcon />}
                </span>
                {i === 0 && list.length > 1 ? (
                  <button
                    type="button"
                    class="upnext-main upnext-toggle"
                    aria-expanded={open}
                    onMouseDown={keepFocus}
                    onClick={() => setExpanded(!open)}
                  >
                    {text}
                    {sub}
                  </button>
                ) : (
                  <span class="upnext-main">
                    {text}
                    {sub}
                  </span>
                )}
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
      {error && (
        <p class="upnext-error" role="alert">
          {error}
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
