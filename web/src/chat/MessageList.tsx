// Virtualized, bottom-anchored message list. The list element is the only
// scroller. It renders the virtualizer's range between two spacer divs,
// measures rows with one shared ResizeObserver, and restores scrollTop in a
// layout effect (before paint) whenever heights, the item count or the
// viewport change. Scrolling within one viewport of the top pages in older
// history from /api/history.
//
// Following the bottom: while the user is at the bottom, content growth (a
// reply streaming in, a new message) is followed with a short eased scroll
// instead of a jump per line. Viewport changes (the keyboard opening) still
// snap instantly so the composer and last message never drift apart. Any user
// input cancels the follow. Sending pins the list back to the bottom, and a
// "jump to latest" button appears when the user has scrolled away.

import { useCallback, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import { isMessage, type Message } from "../protocol";
import { awaitingReply, messages, prependHistory, status } from "../store/chat";
import { Message as MessageView, TYPING_ID_PREFIX } from "./Message";
import { Virtualizer, type Range } from "./virtualizer";

const PAGE = 50;
const OVERSCAN_PX = 800;
const ESTIMATE_PX = 72;
const RETRY_MS = 5000;
const NEAR_TOP_ITEMS = 10;
/** Time constant of the follow-the-bottom ease. */
const FOLLOW_TAU_MS = 70;
/** How far from the bottom before "jump to latest" shows. */
const AWAY_PX = 240;
const EMPTY: Message[] = [];

export type FetchHistory = (agentId: string, before: string, limit: number) => Promise<Message[]>;

/** GET /api/history?agentId=&before=&limit= → Message[], oldest first. */
export const fetchHistory: FetchHistory = async (agentId, before, limit) => {
  const q = new URLSearchParams({ agentId, before, limit: String(limit) });
  const res = await fetch(`/api/history?${q}`, { headers: { Accept: "application/json" } });
  if (!res.ok) throw new Error(`history: HTTP ${res.status}`);
  const body: unknown = await res.json();
  return Array.isArray(body) ? body.filter(isMessage) : [];
};

export interface MessageListProps {
  agentId: string;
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
  /** The list the virtualizer's count was last synced to. */
  synced: Message[];
  /** Measured row heights by message id; survive re-indexing. */
  heights: Map<string, number>;
  /** Index of each message id in `synced`. */
  index: Map<string, number>;
  /** Range of the last render, to know when a re-render is needed. */
  rendered: Range;
  hasMore: boolean;
  loading: boolean;
  retryAt: number;
  /** The last sync appended or replaced items at the end (not a first load or prepend). */
  grewAtEnd: boolean;
  /** A smooth restore was requested while a re-render was pending. */
  smoothPending: boolean;
}

function newState(agentId: string): ListState {
  return {
    agentId,
    v: new Virtualizer({ estimate: () => ESTIMATE_PX, overscanPx: OVERSCAN_PX }),
    synced: EMPTY,
    heights: new Map(),
    index: new Map(),
    rendered: { start: 0, end: 0, padTop: 0, padBottom: 0 },
    hasMore: true,
    loading: false,
    retryAt: 0,
    grewAtEnd: false,
    smoothPending: false,
  };
}

const sameRange = (a: Range, b: Range) =>
  a.start === b.start && a.end === b.end && a.padTop === b.padTop && a.padBottom === b.padBottom;

const reducedMotion = () =>
  typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;

/** Brings the virtualizer in step with a new message list. */
function syncCount(s: ListState, list: Message[]): void {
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
}

/** Vertical padding of the scroller, which is outside the virtualizer's coordinates. */
function verticalPadding(el: HTMLElement): number {
  const cs = getComputedStyle(el);
  return (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0);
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

export function MessageList({ agentId, loadHistory = fetchHistory, onRetry }: MessageListProps) {
  const base = messages.value.get(agentId) ?? EMPTY;
  const last = base[base.length - 1];
  const waiting =
    !!last &&
    last.role === "user" &&
    last.state !== "failed" &&
    (awaitingReply.value.has(agentId) || (status.value.get(agentId) ?? "") !== "");
  const list = useMemo(() => (waiting ? [...base, typingRow(agentId, last)] : base), [base, waiting, agentId, last]);

  const stateRef = useRef<ListState | null>(null);
  if (!stateRef.current || stateRef.current.agentId !== agentId) {
    stateRef.current = newState(agentId);
  }
  const s = stateRef.current;
  const scroller = useRef<HTMLElement>(null);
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

  const followTick = useCallback((now: number) => {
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
    const dt = f.last ? Math.min(64, now - f.last) : 1000 / 60;
    f.last = now;
    let next = cur + (target - cur) * (1 - Math.exp(-dt / FOLLOW_TAU_MS));
    if (Math.abs(target - next) < 0.75) next = target;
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
      if (!sameRange(st.v.range(), st.rendered)) {
        if (mode === "smooth") st.smoothPending = true;
        rerender();
        return;
      }
      const f = follow.current;
      const top = st.v.scrollTopToRestore();
      const delta = top - el.scrollTop;
      if (st.v.stickToBottom && (mode === "smooth" || (mode === "auto" && f.active)) && !reducedMotion()) {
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
      if (Math.abs(delta) >= 1) el.scrollTop = top;
    },
    [rerender, followTick, stopFollow],
  );

  const maybeLoadOlder = useCallback(() => {
    const st = stateRef.current;
    const el = scroller.current;
    if (!st || !el || st.loading || !st.hasMore || Date.now() < st.retryAt) return;
    const cur = messages.value.get(st.agentId) ?? EMPTY;
    if (cur.length === 0) return; // nothing to page back from yet; sync fills it
    // The virtualizer's position, not el.scrollTop: right after a render the
    // DOM may not be restored yet (it is still 0 on the very first frame).
    if (!sameRange(st.v.range(), st.rendered)) return;
    // Within one viewport of the top, or within a few messages of the first
    // one: heights above the viewport are estimates until rendered, and
    // measuring them pushes scrollTop down (to keep the anchor still).
    if (st.v.scrollTopToRestore() > el.clientHeight && st.rendered.start > NEAR_TOP_ITEMS) return;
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
      st.v.batch(() => {
        for (const e of entries) {
          const box = e.borderBoxSize?.[0];
          if (e.target === el) {
            viewportChanged = true;
            st.v.setViewport(el.clientHeight - verticalPadding(el));
            continue;
          }
          const id = observed.current.get(e.target);
          if (id === undefined) continue;
          const h = box ? box.blockSize : (e.target as HTMLElement).getBoundingClientRect().height;
          recordHeight(st, id, h);
        }
      });
      // The keyboard opening must keep the last message glued to the composer.
      restore(viewportChanged ? "snap" : "smooth");
    });
    observer.current = ro;
    ro.observe(el);
    stateRef.current?.v.setViewport(el.clientHeight - verticalPadding(el));
    // Any user input takes over from the follow.
    const cancel = () => stopFollow(true);
    const opts = { passive: true } as const;
    el.addEventListener("wheel", cancel, opts);
    el.addEventListener("touchstart", cancel, opts);
    el.addEventListener("pointerdown", cancel, opts);
    el.addEventListener("keydown", cancel);
    return () => {
      ro.disconnect();
      observer.current = null;
      observed.current.clear();
      el.removeEventListener("wheel", cancel);
      el.removeEventListener("touchstart", cancel);
      el.removeEventListener("pointerdown", cancel);
      el.removeEventListener("keydown", cancel);
      stopFollow(false);
    };
  }, [restore, stopFollow]);

  // After every render: observe and measure new rows, unobserve gone ones,
  // then restore scroll before the browser paints.
  useLayoutEffect(() => {
    const el = scroller.current;
    const ro = observer.current;
    if (!el || !ro) return;
    const seen = new Set<Element>();
    s.v.batch(() => {
      for (const row of el.querySelectorAll<HTMLElement>(":scope > [data-id]")) {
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
    maybeLoadOlder();
  });

  // New content while scrolled away: flag it on the jump button.
  const lastId = base[base.length - 1]?.id;
  useLayoutEffect(() => {
    if (away && lastId) setUnread(true);
  }, [lastId]);

  const onScroll = () => {
    const el = scroller.current;
    if (!el) return;
    // Our own follow writes: the virtualizer already sits at the target.
    if (follow.current.active) return;
    s.v.onScroll(el.scrollTop);
    if (!sameRange(s.v.range(), s.rendered)) rerender();
    const isAway = !s.v.isAtBottom(AWAY_PX);
    if (isAway !== away) {
      setAway(isAway);
      if (!isAway) setUnread(false);
    }
    maybeLoadOlder();
  };

  const jumpToLatest = () => {
    setAway(false);
    setUnread(false);
    s.v.pinToBottom();
    restore("smooth");
  };

  return (
    <div class="list-wrap">
      <main class="list" ref={scroller} onScroll={onScroll} aria-label="Conversation">
        <div class="list-pad" style={{ height: `${r.padTop}px` }} aria-hidden="true" />
        {list.slice(r.start, r.end).map((m) => (
          // Keyed by clientId so the optimistic bubble and the server's copy are one row.
          <div class={`row row-${m.role}`} key={m.clientId || m.id} data-id={m.id}>
            <MessageView msg={m} onRetry={onRetry} />
          </div>
        ))}
        <div class="list-pad" style={{ height: `${r.padBottom}px` }} aria-hidden="true" />
      </main>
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

function recordHeight(s: ListState, id: string, h: number): void {
  s.heights.set(id, h);
  const i = s.index.get(id);
  if (i !== undefined) s.v.setMeasured(i, h);
}
