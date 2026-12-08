// Virtualized, bottom-anchored message list. The list element is the only
// scroller. It renders the virtualizer's range between two spacer divs,
// measures rows with one shared ResizeObserver, and restores scrollTop in a
// layout effect (before paint) whenever heights, the item count or the
// viewport change. Scrolling within one viewport of the top pages in older
// history from /api/history.

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { isMessage, type Message } from "../protocol";
import { messages, prependHistory } from "../store/chat";
import { consumeRestoredAnchor, setUpdateHooks } from "../update";
import { Message as MessageView } from "./Message";
import { Virtualizer, type Range } from "./virtualizer";

const PAGE = 50;
const OVERSCAN_PX = 800;
const ESTIMATE_PX = 72;
const RETRY_MS = 5000;
const NEAR_TOP_ITEMS = 10;
const EMPTY: Message[] = [];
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
  /** A saved scroll position to restore once its message is in the list. */
  pendingAnchor: SavedAnchor | null;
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
    pendingAnchor: takeRestoredAnchor(agentId),
  };
}

const sameRange = (a: Range, b: Range) =>
  a.start === b.start && a.end === b.end && a.padTop === b.padTop && a.padBottom === b.padBottom;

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
  s.index = new Map(list.map((m, i) => [m.id, i]));
  const v = s.v;
  v.batch(() => {
    v.setCount(list.length, { prepended });
    // Indexes can shift for reasons other than a prepend (an optimistic copy
    // replaced by the server's): re-apply known heights by id.
    for (let i = 0; i < list.length; i++) {
      const h = s.heights.get(list[i].id);
      if (h === undefined) v.clearMeasured(i);
      else v.setMeasured(i, h);
    }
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

/** Vertical padding of the scroller, which is outside the virtualizer's coordinates. */
function verticalPadding(el: HTMLElement): number {
  const cs = getComputedStyle(el);
  return (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0);
}

export function MessageList({ agentId, loadHistory = fetchHistory, onRetry }: MessageListProps) {
  const list = messages.value.get(agentId) ?? EMPTY;
  const stateRef = useRef<ListState | null>(null);
  if (!stateRef.current || stateRef.current.agentId !== agentId) {
    stateRef.current = newState(agentId);
  }
  const s = stateRef.current;
  const scroller = useRef<HTMLElement>(null);
  const observer = useRef<ResizeObserver | null>(null);
  const observed = useRef(new Map<Element, string>());
  const [, setTick] = useState(0);
  const rerender = useCallback(() => setTick((t) => t + 1), []);

  syncCount(s, list);
  const r = s.v.range();
  s.rendered = r;

  // Update reloads save the scroll position (update.ts) and restore it here.
  useEffect(() => {
    setUpdateHooks({ scrollAnchor: () => (stateRef.current ? savedAnchor(stateRef.current) : null) });
    return () => setUpdateHooks({ scrollAnchor: () => null });
  }, []);

  /**
   * Applies the virtualizer's scroll position. If the range moved, the DOM is
   * out of date (spacer sizes), so re-render first and restore after it.
   */
  const restore = useCallback(() => {
    const st = stateRef.current;
    const el = scroller.current;
    if (!st || !el) return;
    if (!sameRange(st.v.range(), st.rendered)) {
      rerender();
      return;
    }
    const top = st.v.scrollTopToRestore();
    if (Math.abs(el.scrollTop - top) >= 1) el.scrollTop = top;
  }, [rerender]);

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
      st.v.batch(() => {
        for (const e of entries) {
          const box = e.borderBoxSize?.[0];
          if (e.target === el) {
            st.v.setViewport(el.clientHeight - verticalPadding(el));
            continue;
          }
          const id = observed.current.get(e.target);
          if (id === undefined) continue;
          const h = box ? box.blockSize : (e.target as HTMLElement).getBoundingClientRect().height;
          recordHeight(st, id, h);
        }
      });
      restore();
    });
    observer.current = ro;
    ro.observe(el);
    stateRef.current?.v.setViewport(el.clientHeight - verticalPadding(el));
    return () => {
      ro.disconnect();
      observer.current = null;
      observed.current.clear();
    };
  }, [restore]);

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
    restore();
    if (!firstMessagesMarked && seen.size > 0) {
      firstMessagesMarked = true;
      // Layout effects run before the browser paints this frame.
      performance.mark?.(FIRST_MESSAGES_MARK);
    }
    maybeLoadOlder();
  });

  const onScroll = () => {
    const el = scroller.current;
    if (!el) return;
    s.v.onScroll(el.scrollTop);
    if (!sameRange(s.v.range(), s.rendered)) rerender();
    maybeLoadOlder();
  };

  return (
    <main class="list" ref={scroller} onScroll={onScroll} aria-label="Conversation">
      <div class="list-pad" style={{ height: `${r.padTop}px` }} aria-hidden="true" />
      {list.slice(r.start, r.end).map((m) => (
        <div class={`row row-${m.role}`} key={m.id} data-id={m.id}>
          <MessageView msg={m} onRetry={onRetry} />
        </div>
      ))}
      <div class="list-pad" style={{ height: `${r.padBottom}px` }} aria-hidden="true" />
    </main>
  );
}

function recordHeight(s: ListState, id: string, h: number): void {
  s.heights.set(id, h);
  const i = s.index.get(id);
  if (i !== undefined) s.v.setMeasured(i, h);
}
