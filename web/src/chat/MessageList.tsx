// Virtualized, bottom-anchored message list. The list element is the only
// scroller. It renders the virtualizer's range between two spacer divs,
// measures rows with one shared ResizeObserver, and restores scrollTop in a
// layout effect (before paint) whenever heights, the item count or the
// viewport change.
//
// Heights. Rows not laid out yet use a content-aware estimate (estimate.ts),
// calibrated against real measurements. While idle, a background measurer lays
// out unmeasured messages off-screen, nearest the viewport first, so real
// heights are known before the user scrolls to them and the scrollbar settles.
// Measured heights are remembered per agent and width (heightCache.ts), so a
// returning launch is exact from the first frame.
//
// Momentum. Writing scrollTop during an iOS fling fights the momentum scroll.
// So while a touch scroll is in flight, a correction is applied as a transform
// on the content ("deviation") and folded into scrollTop in one frame once the
// scroll comes to rest.
//
// Following the bottom: while the user is at the bottom, content growth (a
// reply streaming in, a new message) is followed with a short eased scroll
// instead of a jump per line. Viewport changes (the keyboard opening) still
// snap instantly. Any user input cancels the follow. Sending pins the list back
// to the bottom, and "jump to latest" appears when the user has scrolled away.
//
// Rows are messages and prompt and task cards (timeline.ts); a card is placed
// after the message it belongs to and is measured like a message.

import { render } from "preact";
import { useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import { is, type Message, type Task } from "../protocol";
import { awaitingReply, connection, messages, prependHistory, prompts, status, tasks } from "../store/chat";
import { noteUnauthorized } from "../server";
import { answerPrompt } from "../sync/actions";
import { consumeRestoredAnchor, setUpdateHooks } from "../update";
import { ConnectionContext } from "./ConnectionContext";
import { Calibration, estimateHeight, estimatePromptHeight, estimateTaskHeight } from "./estimate";
import { loadHeights, saveHeights } from "./heightCache";
import { Message as MessageView, TYPING_ID_PREFIX } from "./Message";
import { cardModule, loadCards } from "./lazyCards";
import { buildTimeline, calibrationKey, isCardRow, isPromptRow, isTaskRow, lastShown, type Item } from "./timeline";
import { Virtualizer, type Range } from "./virtualizer";

const PAGE = 50;
const OVERSCAN_PX = 1000;
const RETRY_MS = 5000;
/** Page in older history this many viewports before reaching the top. */
const PREFETCH_VIEWPORTS = 4;
const NEAR_TOP_ITEMS = 30;
/** Time constant of the follow-the-bottom ease. */
const FOLLOW_TAU_MS = 70;
/** Scroll events this long after user input are the user's. */
const USER_SCROLL_MS = 300;
/** A gap between scroll events longer than this ends a momentum scroll. */
const MOMENTUM_GAP_MS = 150;
/** How far from the bottom before "jump to latest" shows. */
const AWAY_PX = 240;
/** A scroll with no new scroll event for this long has come to rest. */
const SCROLL_REST_MS = 140;
/** Background measuring: per-slice time budget and pause while scrolling. */
const MEASURE_SLICE_MS = 8;
const MEASURE_BATCH = 12;
/**
 * iOS scrolls asynchronously: a scrollTop write made before the previous one
 * has round-tripped to the scrolling thread is undone by that one's echo, and
 * the frame paints the old position (a bounce). Background measuring moves
 * scrollTop whenever rows above the viewport change height, so it waits this
 * long after any write.
 */
const SCROLL_WRITE_SETTLE_MS = 120;
const EMPTY: Message[] = [];
const NO_ITEMS: Item[] = [];
/** Performance mark set once, when the first messages are laid out (launch-to-paint tests). */
export const FIRST_MESSAGES_MARK = "hermelien:first-messages";
let firstMessagesMarked = false;

/** A scroll position saved before an update reload (see update.ts). */
export interface SavedAnchor {
  agentId: string;
  /** The message crossing the viewport bottom. */
  id: string;
  /** How far its bottom edge sits below the viewport bottom, px. */
  offset: number;
}

function isSavedAnchor(v: unknown): v is SavedAnchor {
  const a = v as SavedAnchor | null;
  return !!a && typeof a.agentId === "string" && typeof a.id === "string" && typeof a.offset === "number";
}

/** The anchor saved before the reload that started this page, read once. */
let restored: SavedAnchor | null | undefined;
function takeRestoredAnchor(agentId: string): SavedAnchor | null {
  if (restored === undefined) {
    const a = consumeRestoredAnchor();
    restored = isSavedAnchor(a) ? a : null;
  }
  if (!restored || restored.agentId !== agentId) return null;
  const a = restored;
  restored = null;
  return a;
}
/** Where "jump to chat" puts a card: this far below the list's top (clears the header). */
const JUMP_TOP_PX = 120;

/** How long the typing indicator holds on after the status goes quiet. */
const TYPING_HOLD_MS = 60_000;

export type FetchHistory = (agentId: string, before: string, limit: number) => Promise<Message[]>;

/** GET /api/history?agentId=&before=&limit= → Message[], oldest first. */
export const fetchHistory: FetchHistory = async (agentId, before, limit) => {
  const q = new URLSearchParams({ agentId, before, limit: String(limit) });
  const res = await fetch(`/api/history?${q}`, { headers: { Accept: "application/json" } });
  if (res.status === 401) noteUnauthorized();
  if (!res.ok) throw new Error(`history: HTTP ${res.status}`);
  const body: unknown = await res.json();
  return Array.isArray(body) ? body.filter((m) => is("Message", m)) : [];
};

export interface MessageListProps {
  agentId: string;
  /** Opens a task card's sheet. */
  onOpenTask?: (t: Task) => void;
  /** Scrolls to a card (a prompt or task id); a new `n` jumps again. */
  jumpTo?: { id: string; n: number };
  /** Overridable for tests. */
  loadHistory?: FetchHistory;
  /** Resends a failed user message ("Tap to retry"). */
  onRetry?: (msg: Message) => void;
}

/** smooth: ease to the bottom if pinned; snap: set now; auto: keep any running follow. */
type RestoreMode = "smooth" | "snap" | "auto";

interface ListState {
  agentId: string;
  v: Virtualizer;
  /** The rows the virtualizer's count was last synced to. */
  synced: Item[];
  /** Measured row heights by message id; survive re-indexing. */
  heights: Map<string, number>;
  /** Index of each message id in `synced`. */
  index: Map<string, number>;
  /** Range of the last render, to know when a re-render is needed. */
  rendered: Range;
  hasMore: boolean;
  loading: boolean;
  retryAt: number;
  /** A saved scroll position to restore once its message is in the list. */
  pendingAnchor: SavedAnchor | null;
  /** The last sync appended or replaced items at the end (not a first load or prepend). */
  grewAtEnd: boolean;
  /** A smooth restore was requested while a re-render was pending. */
  smoothPending: boolean;
  /** Content width of the list (px); estimates and the height cache depend on it. */
  width: number;
  /** Width key of the height cache (the scroller's clientWidth). */
  cacheWidth: number;
  calib: Calibration;
  /** Content offset applied as a transform while a touch scroll is in flight. */
  dev: number;
  touching: boolean;
  /** Mouse button down on the list (a scrollbar drag). */
  pointerDown: boolean;
  /** Scroll events before this time follow user input (wheel, touch, keys, momentum). */
  userUntil: number;
  /** The scroller's clientHeight the virtualizer last saw. */
  clientH: number;
  /** When the width last changed: row resizes then are re-wrapping, not new content. */
  widthChangedAt: number;
  lastScrollAt: number;
  /** When restore() last wrote scrollTop. */
  wroteAt: number;
  restTimer: ReturnType<typeof setTimeout> | undefined;
  measureTimer: ReturnType<typeof setTimeout> | undefined;
}

function newState(agentId: string): ListState {
  const s = {
    agentId,
    synced: NO_ITEMS,
    heights: new Map(),
    index: new Map(),
    rendered: { start: 0, end: 0, padTop: 0, padBottom: 0 },
    hasMore: true,
    loading: false,
    retryAt: 0,
    pendingAnchor: takeRestoredAnchor(agentId),
    grewAtEnd: false,
    smoothPending: false,
    width: 0,
    cacheWidth: 0,
    calib: new Calibration(),
    dev: 0,
    touching: false,
    pointerDown: false,
    userUntil: 0,
    clientH: 0,
    widthChangedAt: 0,
    // Not 0: now() counts from navigation, so 0 would read as "the user just
    // scrolled" for the first SCROLL_REST_MS of every launch and block restores.
    lastScrollAt: Number.NEGATIVE_INFINITY,
    wroteAt: Number.NEGATIVE_INFINITY,
    restTimer: undefined,
    measureTimer: undefined,
  } as Omit<ListState, "v"> as ListState;
  s.v = new Virtualizer({ estimate: (i) => estimateFor(s, i), overscanPx: OVERSCAN_PX });
  return s;
}

/**
 * Estimates by row object and width. Rows are immutable (a changed message is
 * a new object), so this stays valid; without it every list change
 * re-estimated every row's text (O(total text) per update: a long task with
 * thousands of messages, e.g. on each event of a streaming reply).
 */
const estimates = new WeakMap<Item, { w: number; h: number }>();

function rawEstimate(s: ListState, m: Item): number {
  const w = s.width > 0 ? s.width : 360;
  const hit = estimates.get(m);
  if (hit && hit.w === w) return hit.h;
  let h: number;
  if (isPromptRow(m)) h = estimatePromptHeight(m.prompt, w);
  else if (isTaskRow(m)) h = estimateTaskHeight(m.task);
  else h = estimateHeight(m, w);
  estimates.set(m, { w, h });
  return h;
}

function estimateFor(s: ListState, i: number): number {
  const m = s.synced[i];
  return m ? rawEstimate(s, m) * s.calib.factor(calibrationKey(m)) : 60;
}

const sameRange = (a: Range, b: Range) =>
  a.start === b.start && a.end === b.end && a.padTop === b.padTop && a.padBottom === b.padBottom;

const reducedMotion = () =>
  typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;

const now = () => performance.now();

/** Brings the virtualizer in step with a new row list. */
function syncCount(s: ListState, list: Item[]): void {
  if (list === s.synced) return;
  const old = s.synced;
  s.synced = list;
  // Older messages prepended: the previous first message moved down.
  let prepended = 0;
  if (old.length > 0 && list.length > old.length) {
    const at = list.findIndex((m) => m.id === old[0].id);
    if (at > 0) prepended = at;
  }
  s.grewAtEnd = old.length > 0 && prepended === 0;
  s.index = new Map(list.map((m, i) => [m.id, i]));
  const v = s.v;
  // The user just sent from here: bring them back to the bottom to see it.
  const known = new Set(old.map((m) => m.id));
  const sentNow = list.some((m) => m.role === "user" && m.state === "sending" && !known.has(m.id));
  v.batch(() => {
    v.setCount(list.length, { prepended });
    // Indexes can shift for reasons other than a prepend (an optimistic copy
    // replaced by the server's): re-apply known heights by id.
    for (let i = 0; i < list.length; i++) {
      const h = s.heights.get(list[i].id);
      if (h === undefined) v.clearMeasured(i);
      else v.setMeasured(i, h);
    }
    if (sentNow && old.length > 0) v.pinToBottom();
  });
  // Restore the position saved before an update reload, once the cache is in.
  const a = s.pendingAnchor;
  if (a && list.length > 0) {
    s.pendingAnchor = null;
    const i = s.index.get(a.id);
    if (i !== undefined) v.setAnchor(i, a.offset);
  }
}

/** The list's scroll position for an update reload, or null at the bottom. */
function savedAnchor(s: ListState): SavedAnchor | null {
  if (s.v.stickToBottom) return null;
  const a = s.v.anchor();
  const m = s.synced[a.index];
  return m ? { agentId: s.agentId, id: m.id, offset: a.offsetFromViewportBottom } : null;
}

/**
 * Marks the scroller data-pinned="1" while the list sticks to the bottom
 * (also while easing to it), so QA metrics can tell following new content
 * from a jump.
 */
function markPinned(el: HTMLElement, s: ListState): void {
  const v = s.v.stickToBottom ? "1" : "0";
  if (el.dataset.pinned !== v) el.dataset.pinned = v;
}

function recordHeight(s: ListState, id: string, h: number): void {
  const i = s.index.get(id);
  const m = i === undefined ? undefined : s.synced[i];
  if (m && !s.heights.has(id) && !id.startsWith(TYPING_ID_PREFIX) && m.state !== "streaming") {
    if (s.calib.observe(calibrationKey(m), rawEstimate(s, m), h)) s.v.estimatesChanged();
  }
  s.heights.set(id, h);
  // A reply streaming in grows at its end: if the user has scrolled up into
  // it, its top (what they are reading) stays put (S11).
  const growing = !!m && (m.state === "streaming" || id.startsWith(TYPING_ID_PREFIX));
  if (i !== undefined) s.v.setMeasured(i, h, { grewAtEnd: growing });
}

/** Horizontal and vertical padding of the scroller, which is outside the virtualizer's coordinates. */
function paddings(el: HTMLElement): { x: number; y: number; left: string; right: string } {
  const cs = getComputedStyle(el);
  return {
    x: (parseFloat(cs.paddingLeft) || 0) + (parseFloat(cs.paddingRight) || 0),
    y: (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0),
    left: cs.paddingLeft,
    right: cs.paddingRight,
  };
}

/** The placeholder row shown after the user's message until the reply starts. */
function typingRow(agentId: string, after: Message): Message {
  return {
    id: TYPING_ID_PREFIX + agentId,
    agentId,
    role: "agent",
    text: "",
    state: "streaming",
    createdAt: after.createdAt,
  };
}

const noOpen = () => {};

function Row({ m, onRetry, onOpenTask }: { m: Item; onRetry?: (msg: Message) => void; onOpenTask?: (t: Task) => void }) {
  const conn = useContext(ConnectionContext);
  if (isTaskRow(m)) {
    const t = m.task;
    const mod = cardModule.value;
    if (!mod) void loadCards().catch(() => {});
    const open = onOpenTask ? () => onOpenTask(t) : noOpen;
    return (
      <div class="row row-card" data-id={m.id}>
        {mod ? (
          <mod.TaskCard task={t} onOpen={open} />
        ) : (
          <button type="button" class="task-card" onClick={open}>
            <span class="task-head">
              <span class="task-title">{t.title}</span>
            </span>
          </button>
        )}
      </div>
    );
  }
  if (isPromptRow(m)) {
    const p = m.prompt;
    const mod = cardModule.value;
    if (!mod) void loadCards().catch(() => {});
    return (
      <div class="row row-card" data-id={m.id}>
        {mod ? (
          <mod.PromptCard prompt={p} online={connection.value === "online"} onAnswer={(a) => answerPrompt(conn, p, a)} />
        ) : (
          <div class="prompt-card">
            <p class="prompt-title">{p.title}</p>
          </div>
        )}
      </div>
    );
  }
  return (
    <div class={`row row-${m.role}`} data-id={m.id}>
      <MessageView msg={m} onRetry={onRetry} />
    </div>
  );
}

export function MessageList({ agentId, loadHistory = fetchHistory, onRetry, onOpenTask, jumpTo }: MessageListProps) {
  const base = messages.value.get(agentId) ?? EMPTY;
  // A waiting message is in the tray, not the chat: the typing row follows
  // the newest message the chat shows.
  const last = lastShown(base);
  const waiting =
    !!last &&
    last.role === "user" &&
    last.state !== "failed" &&
    (awaitingReply.value.has(agentId) || (status.value.get(agentId) ?? "") !== "");
  // Once shown for a message, the indicator stays until the reply arrives (or
  // a minute passes), so a flickering status can't add and remove a row.
  const typingFor = useRef<{ id: string; since: number } | null>(null);
  if (waiting && typingFor.current?.id !== last.id) typingFor.current = { id: last.id, since: Date.now() };
  const showTyping =
    !!last &&
    last.role === "user" &&
    last.state !== "failed" &&
    typingFor.current?.id === last.id &&
    (waiting || Date.now() - typingFor.current.since < TYPING_HOLD_MS);
  const cards = prompts(agentId).value;
  const work = tasks(agentId).value;
  const timeline = useMemo(() => buildTimeline(base, cards, work), [base, cards, work]);
  const list = useMemo<Item[]>(
    () => (showTyping ? [...timeline, typingRow(agentId, last)] : timeline),
    [timeline, showTyping, agentId, last],
  );

  const stateRef = useRef<ListState | null>(null);
  if (!stateRef.current || stateRef.current.agentId !== agentId) {
    stateRef.current = newState(agentId);
  }
  const s = stateRef.current;
  const scroller = useRef<HTMLElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const measureBox = useRef<HTMLDivElement>(null);
  const observer = useRef<ResizeObserver | null>(null);
  const observed = useRef(new Map<Element, string>());
  const follow = useRef({ active: false, raf: 0, last: 0 });
  const [, setTick] = useState(0);
  const rerender = useCallback(() => setTick((t) => t + 1), []);
  const [away, setAway] = useState(false);
  const [unread, setUnread] = useState(false);

  syncCount(s, list);
  const r = s.v.range();
  s.rendered = r;

  // Update reloads save the scroll position (update.ts) and restore it here.
  useEffect(() => {
    setUpdateHooks({ scrollAnchor: () => (stateRef.current ? savedAnchor(stateRef.current) : null) });
    return () => setUpdateHooks({ scrollAnchor: () => null });
  }, []);

  const applyDev = useCallback(() => {
    const st = stateRef.current;
    const c = content.current;
    if (!st || !c) return;
    c.style.transform = st.dev ? `translate3d(0, ${-st.dev}px, 0)` : "";
  }, []);

  /**
   * A touch drag or its momentum is in flight: the user's scroll events are
   * still arriving (lastScrollAt is only set for those, and at touchend).
   */
  const touchScrolling = useCallback(() => {
    const st = stateRef.current;
    return !!st && (st.touching || now() - st.lastScrollAt < SCROLL_REST_MS);
  }, []);

  const stopFollow = useCallback((snapToTarget: boolean) => {
    const f = follow.current;
    if (!f.active) return;
    f.active = false;
    f.last = 0;
    if (f.raf) cancelAnimationFrame(f.raf);
    f.raf = 0;
    // Land exactly on the bottom, so the scroll event that follows keeps the
    // list pinned (a tap mid-follow must not unpin it).
    const st = stateRef.current;
    const el = scroller.current;
    if (snapToTarget && st && el && st.v.stickToBottom) el.scrollTop = st.v.scrollTopToRestore();
  }, []);

  const followTick = useCallback((t: number) => {
    const f = follow.current;
    f.raf = 0;
    const st = stateRef.current;
    const el = scroller.current;
    if (!f.active || !st || !el) return;
    if (!st.v.stickToBottom) {
      f.active = false;
      return;
    }
    const target = st.v.scrollTopToRestore();
    const cur = el.scrollTop;
    const dt = f.last ? Math.min(64, t - f.last) : 1000 / 60;
    f.last = t;
    let next = cur + (target - cur) * (1 - Math.exp(-dt / FOLLOW_TAU_MS));
    // WebKit keeps scrollTop in whole px: a step under 1 px is truncated
    // away and the ease never arrives (S5: it stalled 2-4 px short of the
    // bottom). Land on the target instead.
    if (Math.abs(target - next) < 0.75 || Math.abs(next - cur) < 1) next = target;
    el.scrollTop = next;
    if (next === target || Math.abs(el.scrollTop - target) < 0.75) {
      f.active = false;
      f.last = 0;
    } else {
      f.raf = requestAnimationFrame(followTick);
    }
  }, []);

  /**
   * Applies the virtualizer's scroll position. If the range moved, the DOM is
   * out of date (spacer sizes), so re-render first and restore after it.
   */
  const restore = useCallback(
    (mode: RestoreMode = "auto") => {
      const st = stateRef.current;
      const el = scroller.current;
      if (!st || !el) return;
      markPinned(el, st);
      if (!sameRange(st.v.range(), st.rendered)) {
        if (mode === "smooth") st.smoothPending = true;
        rerender();
        return;
      }
      const f = follow.current;
      // The user's finger (or its momentum, or a scrollbar drag) is moving
      // the list while it is still pinned: following the bottom now would
      // fight their scroll and swallow it (S11). Their scroll decides whether
      // the list stays pinned; once it rests, the list catches up.
      if (mode !== "snap" && st.v.stickToBottom && (touchScrolling() || st.pointerDown)) {
        stopFollow(false);
        return;
      }
      const top = st.v.scrollTopToRestore();
      if (st.v.stickToBottom && st.dev === 0 && (mode === "smooth" || (mode === "auto" && f.active)) && !reducedMotion()) {
        const delta = top - el.scrollTop;
        if (delta <= 0.75) return;
        // Far away (sent while scrolled up, "jump to latest"): jump close, ease the rest.
        if (delta > el.clientHeight) el.scrollTop = top - Math.min(el.clientHeight / 2, 240);
        if (!f.active) {
          f.active = true;
          f.raf = requestAnimationFrame(followTick);
        }
        return;
      }
      stopFollow(false);
      // Mid-fling: shift the content, not the scroll position.
      if (mode !== "snap" && !st.v.stickToBottom && touchScrolling()) {
        const delta = top - (el.scrollTop + st.dev);
        if (Math.abs(delta) >= 0.5) {
          st.dev += delta;
          applyDev();
          // Fold it in once the scroll comes to rest.
          (el as HTMLElement & { __settle?: () => void }).__settle?.();
        }
        return;
      }
      if (st.dev !== 0) {
        st.dev = 0;
        applyDev();
      }
      if (Math.abs(el.scrollTop - top) >= 1) {
        el.scrollTop = top;
        st.wroteAt = now();
      }
    },
    [rerender, followTick, stopFollow, touchScrolling, applyDev],
  );

  const persist = useCallback(() => {
    const st = stateRef.current;
    if (!st) return;
    saveHeights(
      st.agentId,
      st.cacheWidth,
      st.synced.map((m) => m.id),
      st.heights,
    );
  }, []);

  /**
   * Background measuring: lays out unmeasured messages off-screen in small
   * slices, nearest the viewport first (upward first), pausing while the user
   * scrolls and after each scrollTop write (SCROLL_WRITE_SETTLE_MS).
   */
  const scheduleMeasure = useCallback(
    (delay = 120) => {
      const st = stateRef.current;
      if (!st || st.measureTimer !== undefined) return;
      st.measureTimer = setTimeout(() => {
        st.measureTimer = undefined;
        const el = scroller.current;
        const box = measureBox.current;
        if (!el || !box || stateRef.current !== st) return;
        if (st.touching || now() - st.lastScrollAt < 250) {
          scheduleMeasure(250);
          return;
        }
        const settle = st.wroteAt + SCROLL_WRITE_SETTLE_MS - now();
        if (settle > 0) {
          scheduleMeasure(settle);
          return;
        }
        const t0 = now();
        let did = 0;
        while (now() - t0 < MEASURE_SLICE_MS) {
          const batch = nextUnmeasured(st, MEASURE_BATCH);
          if (batch.length === 0) break;
          render(
            <>
              {batch.map((m) => (
                <Row key={m.id} m={m} />
              ))}
            </>,
            box,
          );
          const rows = box.querySelectorAll<HTMLElement>(":scope > [data-id]");
          st.v.batch(() => {
            for (const row of rows) recordHeight(st, row.dataset.id!, row.getBoundingClientRect().height);
          });
          render(null, box);
          did += batch.length;
        }
        if (did > 0) {
          restore("auto");
          persist();
          scheduleMeasure(0);
        }
      }, delay);
    },
    [restore, persist],
  );

  /** Width changed (rotation, resize, first layout): re-key heights and reload the cache. Restores the scroll position unless `restoreAfter` is false. */
  const onWidth = useCallback(
    (el: HTMLElement, restoreAfter = true) => {
      const st = stateRef.current;
      if (!st) return;
      const pad = paddings(el);
      const width = el.clientWidth - pad.x;
      if (width === st.width && el.clientWidth === st.cacheWidth) return;
      const hadWidth = st.width > 0;
      st.width = width;
      st.widthChangedAt = now();
      st.cacheWidth = el.clientWidth;
      const box = measureBox.current;
      if (box) {
        box.style.width = `${el.clientWidth}px`;
        box.style.paddingLeft = pad.left;
        box.style.paddingRight = pad.right;
      }
      const agent = st.agentId;
      const cacheWidth = st.cacheWidth;
      st.v.batch(() => {
        if (hadWidth) {
          // Off-screen heights are for the old width; on-screen rows re-measure themselves.
          st.heights.clear();
          for (let i = 0; i < st.synced.length; i++) st.v.clearMeasured(i);
        }
        st.v.estimatesChanged();
      });
      if (restoreAfter) restore("snap");
      void loadHeights(agent, cacheWidth).then((cached) => {
        if (stateRef.current !== st || st.cacheWidth !== cacheWidth || cached.size === 0) return;
        st.v.batch(() => {
          for (const [id, h] of cached) {
            if (st.heights.has(id)) continue;
            st.heights.set(id, h);
            const i = st.index.get(id);
            if (i !== undefined) st.v.setMeasured(i, h);
          }
        });
        restore("auto");
      });
      scheduleMeasure(300);
    },
    [restore, scheduleMeasure],
  );

  const maybeLoadOlder = useCallback(() => {
    const st = stateRef.current;
    const el = scroller.current;
    if (!st || !el || st.loading || !st.hasMore || Date.now() < st.retryAt) return;
    const cur = messages.value.get(st.agentId) ?? EMPTY;
    if (cur.length === 0) return; // nothing to page back from yet; sync fills it
    if (!sameRange(st.v.range(), st.rendered)) return;
    // Well before the top, so older messages are in (and measured) before the user gets there.
    if (st.v.scrollTopToRestore() > el.clientHeight * PREFETCH_VIEWPORTS && st.rendered.start > NEAR_TOP_ITEMS) return;
    st.loading = true;
    loadHistory(st.agentId, cur[0].id, PAGE).then(
      (older) => {
        st.loading = false;
        const before = (messages.value.get(st.agentId) ?? EMPTY).length;
        prependHistory(st.agentId, older);
        const added = (messages.value.get(st.agentId) ?? EMPTY).length - before;
        if (older.length === 0 || added === 0) st.hasMore = false;
      },
      () => {
        st.loading = false;
        st.retryAt = Date.now() + RETRY_MS;
      },
    );
  }, [loadHistory]);

  // One shared ResizeObserver: the scroller (viewport height) and every row.
  useLayoutEffect(() => {
    const el = scroller.current!;
    const ro = new ResizeObserver((entries) => {
      const st = stateRef.current;
      if (!st) return;
      let viewportChanged = false;
      let lastGrew = false;
      const lastId = st.synced[st.synced.length - 1]?.id;
      st.v.batch(() => {
        // A new width first: it drops the heights measured at the old width,
        // so the rows measured below (at the new width, in this same
        // callback) must come after it. The other way round, a rotation
        // painted every row at its estimate until the height cache loaded.
        if (entries.some((e) => e.target === el)) {
          viewportChanged = true;
          st.clientH = el.clientHeight;
          st.v.setViewport(el.clientHeight - paddings(el).y);
          onWidth(el, false);
        }
        for (const e of entries) {
          const box = e.borderBoxSize?.[0];
          if (e.target === el) continue;
          const id = observed.current.get(e.target);
          if (id === undefined) continue;
          const h = box ? box.blockSize : (e.target as HTMLElement).getBoundingClientRect().height;
          if (id === lastId && h > (st.heights.get(id) ?? 0)) lastGrew = true;
          recordHeight(st, id, h);
        }
      });
      // Ease only for a growing last message (a reply streaming in). The
      // keyboard opening, a resize re-wrapping rows, or rows above changing
      // snap: easing those reads as the content bobbing.
      const rewrapping = now() - st.widthChangedAt < 400;
      // Re-wrapped rows can leave the anchor out of view (a rotation): anchor
      // on the row now at the bottom, which stays where it is.
      if (viewportChanged || rewrapping) st.v.keepAnchorInView();
      // Mid-fling (the keyboard's late viewport resize after a flick closed
      // it) a scrollTop write is overwritten by the momentum on the next
      // frame: absorb the change as a deviation instead ("auto").
      const snap = (viewportChanged || rewrapping) && !touchScrolling();
      restore(snap ? "snap" : lastGrew ? "smooth" : "auto");
      persist();
    });
    observer.current = ro;
    ro.observe(el);
    if (stateRef.current) stateRef.current.clientH = el.clientHeight;
    stateRef.current?.v.setViewport(el.clientHeight - paddings(el).y);
    onWidth(el);

    const st0 = stateRef.current!;
    const settleLater = () => {
      clearTimeout(st0.restTimer);
      st0.restTimer = setTimeout(() => {
        if (st0.touching) return;
        if (st0.dev !== 0) restore("snap"); // fold the deviation into scrollTop
        else if (st0.v.stickToBottom) restore("smooth"); // catch up with growth held back while scrolling
      }, SCROLL_REST_MS);
    };
    // Any user input takes over from the follow, and marks the scroll events
    // that follow as the user's (only those may move or unpin the list).
    const markUser = () => {
      st0.userUntil = now() + USER_SCROLL_MS;
    };
    const cancel = () => {
      markUser();
      stopFollow(true);
    };
    const onTouchStart = () => {
      cancel();
      st0.touching = true;
    };
    const onTouchEnd = () => {
      st0.touching = false;
      st0.lastScrollAt = now();
      markUser();
      settleLater();
    };
    const onPointerDown = () => {
      cancel();
      st0.pointerDown = true;
    };
    const onPointerUp = () => {
      if (!st0.pointerDown) return;
      st0.pointerDown = false;
      markUser();
    };
    const opts = { passive: true } as const;
    el.addEventListener("wheel", cancel, opts);
    el.addEventListener("touchstart", onTouchStart, opts);
    el.addEventListener("touchmove", markUser, opts);
    el.addEventListener("touchend", onTouchEnd, opts);
    el.addEventListener("touchcancel", onTouchEnd, opts);
    el.addEventListener("pointerdown", onPointerDown, opts);
    window.addEventListener("pointerup", onPointerUp, opts);
    window.addEventListener("pointercancel", onPointerUp, opts);
    el.addEventListener("keydown", cancel);
    (el as HTMLElement & { __settle?: () => void }).__settle = settleLater;
    return () => {
      ro.disconnect();
      observer.current = null;
      observed.current.clear();
      el.removeEventListener("wheel", cancel);
      el.removeEventListener("touchstart", onTouchStart);
      el.removeEventListener("touchmove", markUser);
      el.removeEventListener("touchend", onTouchEnd);
      el.removeEventListener("touchcancel", onTouchEnd);
      el.removeEventListener("pointerdown", onPointerDown);
      window.removeEventListener("pointerup", onPointerUp);
      window.removeEventListener("pointercancel", onPointerUp);
      el.removeEventListener("keydown", cancel);
      clearTimeout(st0.restTimer);
      clearTimeout(st0.measureTimer);
      st0.measureTimer = undefined;
      stopFollow(false);
    };
  }, [restore, stopFollow, onWidth, persist, touchScrolling]);

  // After every render: observe and measure new rows, unobserve gone ones,
  // then restore scroll before the browser paints.
  useLayoutEffect(() => {
    const el = scroller.current;
    const c = content.current;
    const ro = observer.current;
    if (!el || !c || !ro) return;
    const seen = new Set<Element>();
    s.v.batch(() => {
      for (const row of c.querySelectorAll<HTMLElement>(":scope > [data-id]")) {
        seen.add(row);
        const id = row.dataset.id!;
        if (observed.current.get(row) !== id) {
          observed.current.set(row, id);
          ro.observe(row);
          recordHeight(s, id, row.getBoundingClientRect().height);
        }
      }
    });
    for (const row of [...observed.current.keys()]) {
      if (!seen.has(row)) {
        ro.unobserve(row);
        observed.current.delete(row);
      }
    }
    const smooth = s.grewAtEnd || s.smoothPending;
    s.grewAtEnd = false;
    s.smoothPending = false;
    restore(smooth ? "smooth" : "auto");
    if (!firstMessagesMarked && seen.size > 0) {
      firstMessagesMarked = true;
      // Layout effects run before the browser paints this frame.
      performance.mark?.(FIRST_MESSAGES_MARK);
    }
    maybeLoadOlder();
    scheduleMeasure();
  });

  // New content while scrolled away: flag it on the jump button.
  const lastId = base[base.length - 1]?.id;
  useLayoutEffect(() => {
    if (away && lastId && !s.v.stickToBottom) setUnread(true);
  }, [lastId]);
  // Pinned again without a user scroll (sending from scrolled up, S5): the
  // list is on its way to the bottom, so "jump to latest" goes.
  useLayoutEffect(() => {
    if (s.v.stickToBottom && (away || unread)) {
      setAway(false);
      setUnread(false);
    }
  });

  const onScroll = () => {
    const el = scroller.current;
    if (!el) return;
    // Our own follow writes: the virtualizer already sits at the target.
    if (follow.current.active) return;
    const t = now();
    // The scroller resized (the keyboard closing on a tap outside, a
    // rotation) and the browser clamped scrollTop before the ResizeObserver
    // ran: that is layout even with a finger down, and must not unpin.
    if (s.clientH !== 0 && el.clientHeight !== s.clientH) {
      if (touchScrolling()) {
        // Mid-fling (the keyboard's late resize after a flick closed it):
        // this is still the user's momentum, and its later events must stay
        // theirs. A scrollTop write now would be overwritten by it.
        s.userUntil = Math.max(s.userUntil, t + MOMENTUM_GAP_MS);
        s.lastScrollAt = t;
        restore("auto");
      } else {
        restore("snap");
      }
      return;
    }
    if (!(s.touching || s.pointerDown || t < s.userUntil)) {
      // Not the user: the browser clamped or re-laid out (a resize, content
      // re-wrapping). Put the list back where it belongs instead of treating
      // this as a scroll, which would unpin it from the bottom.
      restore("snap");
      return;
    }
    // Momentum keeps firing scroll events after the input ends.
    s.userUntil = Math.max(s.userUntil, t + MOMENTUM_GAP_MS);
    s.lastScrollAt = t;
    s.v.onScroll(el.scrollTop + s.dev);
    markPinned(el, s);
    if (s.dev !== 0 || s.v.stickToBottom) (el as HTMLElement & { __settle?: () => void }).__settle?.();
    if (!sameRange(s.v.range(), s.rendered)) rerender();
    const isAway = !s.v.isAtBottom(AWAY_PX);
    if (isAway !== away) {
      setAway(isAway);
      if (!isAway) setUnread(false);
    }
    maybeLoadOlder();
  };

  // "Jump to chat" (Activity): bring a card into view just under the header,
  // and flash it so the eye finds it.
  useLayoutEffect(() => {
    const el = scroller.current;
    if (!jumpTo || !el) return;
    const cardId = (m: Item) => (isPromptRow(m) ? m.prompt.id : isTaskRow(m) ? m.task.id : "");
    const i = s.synced.findIndex((m) => cardId(m) === jumpTo.id);
    if (i < 0) return;
    stopFollow(false);
    if (s.dev !== 0) restore("snap");
    s.v.setAnchor(i, s.v.heightOf(i) + JUMP_TOP_PX - el.clientHeight);
    const isAway = !s.v.isAtBottom(AWAY_PX);
    setAway(isAway);
    if (!isAway) setUnread(false);
    restore("snap");
    const raf = requestAnimationFrame(() => {
      const id = s.synced[i]?.id;
      const row = id ? content.current?.querySelector<HTMLElement>(`:scope > [data-id="${CSS.escape(id)}"]`) : null;
      if (!row) return;
      row.classList.remove("is-flash");
      void row.offsetWidth; // restart the animation
      row.classList.add("is-flash");
    });
    return () => cancelAnimationFrame(raf);
  }, [jumpTo?.n]);

  const jumpToLatest = () => {
    setAway(false);
    setUnread(false);
    if (s.dev !== 0) restore("snap");
    s.v.pinToBottom();
    restore("smooth");
  };

  return (
    <div class="list-wrap">
      <main class="list" ref={scroller} onScroll={onScroll} aria-label="Conversation">
        <div class="list-content" ref={content}>
          <div class="list-pad" style={{ height: `${r.padTop}px` }} aria-hidden="true" />
          {list.slice(r.start, r.end).map((m) => (
            // Keyed by clientId so the optimistic bubble and the server's copy are one row.
            <Row key={m.clientId || m.id} m={m} onRetry={onRetry} onOpenTask={onOpenTask} />
          ))}
          <div class="list-pad" style={{ height: `${r.padBottom}px` }} aria-hidden="true" />
        </div>
      </main>
      <div class="measure" ref={measureBox} aria-hidden="true" />
      <button
        type="button"
        class={`jump${away ? " is-visible" : ""}${unread ? " has-unread" : ""}`}
        aria-label={unread ? "Jump to new messages" : "Jump to latest"}
        tabIndex={away ? 0 : -1}
        aria-hidden={!away}
        // Don't steal focus (and the keyboard) from the composer.
        onMouseDown={(e) => e.preventDefault()}
        onClick={jumpToLatest}
      >
        <svg width="18" height="18" viewBox="0 0 24 24" aria-hidden="true">
          <path fill="currentColor" d="M12 20l-7-7 1.4-1.4 4.6 4.6V4h2v12.2l4.6-4.6L19 13z" />
        </svg>
      </button>
    </div>
  );
}

/** Up to `n` unmeasured, settled rows nearest the rendered range, older ones first. */
function nextUnmeasured(s: ListState, n: number): Item[] {
  const out: Item[] = [];
  const ok = (i: number) => {
    const m = s.synced[i];
    return (
      !!m &&
      !s.v.isMeasured(i) &&
      m.state !== "streaming" &&
      m.state !== "sending" &&
      !m.id.startsWith(TYPING_ID_PREFIX) &&
      // A card's placeholder isn't its height.
      !(isCardRow(m) && !cardModule.value)
    );
  };
  let up = s.rendered.start - 1;
  let down = s.rendered.end;
  while (out.length < n && (up >= 0 || down < s.synced.length)) {
    // Two upward for each downward: users mostly scroll back in time.
    for (let k = 0; k < 2 && up >= 0 && out.length < n; k++, up--) if (ok(up)) out.push(s.synced[up]);
    if (down < s.synced.length && out.length < n) {
      if (ok(down)) out.push(s.synced[down]);
      down++;
    }
  }
  return out;
}
