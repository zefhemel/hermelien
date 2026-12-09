// Virtualized, bottom-anchored message list. The list element is the only
// scroller. It renders the virtualizer's range between two spacer divs,
// measures rows with one shared ResizeObserver, and restores scrollTop in a
// layout effect (before paint) whenever heights, the item count or the
// viewport change.
//
// The parts live in list/: ListModel (the rows, their heights and estimates,
// the height cache), ScrollController (scroll position, following the bottom,
// momentum), BackgroundMeasurer (measures rows off-screen while idle), ListRow
// (one row) and savedAnchor (the position across an update reload).
//
// Rows are messages and prompt and task cards (timeline.ts); a card is placed
// after the message it belongs to and is measured like a message.

import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import type { Message } from "../protocol";
import { currentChatKey, messages, prompts, tasks, typingAfter } from "../store/chat";
import type { FetchHistory } from "../sync/history";
import { importWithRecovery, provideScrollAnchor } from "../update";
import { backgroundMeasurer, type BackgroundMeasurer } from "./list/BackgroundMeasurer";
import { ListModel, sameRange } from "./list/ListModel";
import { ListRow } from "./list/ListRow";
import { savedAnchor } from "./list/savedAnchor";
import { ScrollController } from "./list/ScrollController";
import { buildTimeline, rowKey, type Item } from "./timeline";

export type { SavedAnchor } from "./list/savedAnchor";

/** Page in older history this many viewports before reaching the top. */
const PREFETCH_VIEWPORTS = 4;
const NEAR_TOP_ITEMS = 30;
/** A resize this soon after a width change is rows re-wrapping, not new content. */
const REWRAP_MS = 400;
const EMPTY: Message[] = [];
/** Performance mark set once, when the first messages are laid out (launch-to-paint tests). */
export const FIRST_MESSAGES_MARK = "hermelien:first-messages";
let firstMessagesMarked = false;

export interface MessageListProps {
  agentId: string;
  /** Opens a task card's sheet. */
  onOpenTask?: (taskId: string) => void;
  /** Scrolls to a card (a prompt or task id); a new `n` jumps again. */
  jumpTo?: { id: string; n: number };
  /** Overridable for tests. */
  loadHistory?: FetchHistory;
  /** Resends a failed user message ("Tap to retry"). */
  onRetry?: (msg: Message) => void;
  /** The list started or stopped following the bottom (pinned). */
  onPinnedChange?: (pinned: boolean) => void;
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

const cardId = (m: Item) => (m.kind === "prompt" ? m.prompt.id : m.kind === "task" ? m.task.id : "");

// History paging is its own chunk, loaded on the first scroll near the top.
let historyModule: Promise<typeof import("../sync/history")> | null = null;
function loadOlder(agentId: string, fetchPage?: FetchHistory): void {
  historyModule ??= importWithRecovery(() => import("../sync/history")).catch((err: unknown) => {
    historyModule = null;
    throw err;
  });
  historyModule.then((m) => m.loadOlder(agentId, fetchPage), () => {});
}

export function MessageList({ agentId, loadHistory, onRetry, onOpenTask, jumpTo, onPinnedChange }: MessageListProps) {
  const chat = currentChatKey(agentId);
  const base = messages.value.get(chat) ?? EMPTY;
  const showTyping = typingAfter(chat).value !== null;
  const cards = prompts(chat).value;
  const work = tasks(chat).value;
  const list = useMemo(
    () => buildTimeline(base, cards, work, showTyping ? chat : undefined),
    [base, cards, work, showTyping, chat],
  );

  const modelRef = useRef<ListModel | null>(null);
  if (!modelRef.current || modelRef.current.agentId !== agentId) modelRef.current = new ListModel(agentId);
  const model = modelRef.current;
  const scroller = useRef<HTMLElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const measureBox = useRef<HTMLDivElement>(null);
  const parts = useRef<{ ctl: ScrollController; measurer: BackgroundMeasurer; ro: ResizeObserver } | null>(null);
  const observed = useRef(new Map<Element, string>());
  const [, setTick] = useState(0);
  const [away, setAway] = useState(false);
  const [unread, setUnread] = useState(false);
  const historyRef = useRef(loadHistory);
  historyRef.current = loadHistory;

  model.sync(list);
  const r = model.v.range();
  model.rendered = r;

  // Update reloads save the scroll position (update/) and restore it here.
  useEffect(() => provideScrollAnchor(() => (modelRef.current ? savedAnchor(modelRef.current.agentId, modelRef.current.v) : null)), []);

  const maybeLoadOlder = () => {
    const el = scroller.current;
    if (!el || !sameRange(model.v.range(), model.rendered)) return;
    // Well before the top, so older messages are in (and measured) before the user gets there.
    if (model.v.scrollTopToRestore() > el.clientHeight * PREFETCH_VIEWPORTS && model.rendered.start > NEAR_TOP_ITEMS) return;
    loadOlder(model.agentId, historyRef.current);
  };
  const loadOlderRef = useRef(maybeLoadOlder);
  loadOlderRef.current = maybeLoadOlder;
  const pinnedRef = useRef(onPinnedChange);
  pinnedRef.current = onPinnedChange;

  // The scroll controller, the background measurer and one shared
  // ResizeObserver for the scroller (viewport height) and every row.
  useLayoutEffect(() => {
    const el = scroller.current!;
    const ctl = new ScrollController(el, model.v, {
      content: content.current!,
      rendered: () => model.rendered,
      rerender: () => setTick((t) => t + 1),
      away: (isAway) => {
        setAway(isAway);
        if (!isAway) setUnread(false);
      },
      scrolled: () => loadOlderRef.current(),
      pinned: (p) => pinnedRef.current?.(p),
    });
    const box = measureBox.current!;
    const measurer = backgroundMeasurer(box, model, ctl, () => {
      ctl.restore("auto");
      model.persist();
    });
    /** Width changed (rotation, resize, first layout): re-key heights and reload the cache. */
    const onWidth = (restoreAfter: boolean) => {
      const pad = paddings(el);
      if (!model.setWidth(el.clientWidth, el.clientWidth - pad.x, performance.now())) return;
      box.style.width = `${el.clientWidth}px`;
      box.style.paddingLeft = pad.left;
      box.style.paddingRight = pad.right;
      if (restoreAfter) ctl.restore("snap");
      void model.loadCached().then((added) => added && ctl.restore("auto"));
      measurer.schedule(300);
    };
    const ro = new ResizeObserver((entries) => {
      let viewportChanged = false;
      let lastGrew = false;
      const lastRow = model.items[model.items.length - 1];
      const lastId = lastRow && rowKey(lastRow);
      model.v.batch(() => {
        // A new width first: it drops the heights measured at the old width,
        // so the rows measured below (at the new width, in this same
        // callback) must come after it. The other way round, a rotation
        // painted every row at its estimate until the height cache loaded.
        if (entries.some((e) => e.target === el)) {
          viewportChanged = true;
          ctl.noteViewport();
          model.v.setViewport(el.clientHeight - paddings(el).y);
          onWidth(false);
        }
        for (const e of entries) {
          const id = e.target === el ? undefined : observed.current.get(e.target);
          if (id === undefined) continue;
          const box = e.borderBoxSize?.[0];
          const h = box ? box.blockSize : (e.target as HTMLElement).getBoundingClientRect().height;
          if (id === lastId && h > (model.v.heights().get(id) ?? 0)) lastGrew = true;
          model.recordHeight(id, h);
        }
      });
      ctl.afterResize(viewportChanged, performance.now() - model.widthChangedAt < REWRAP_MS, lastGrew);
      model.persist();
    });
    parts.current = { ctl, measurer, ro };
    ro.observe(el);
    model.v.setViewport(el.clientHeight - paddings(el).y);
    onWidth(true);
    return () => {
      ro.disconnect();
      observed.current.clear();
      measurer.dispose();
      ctl.dispose();
      parts.current = null;
    };
  }, [model]);

  // After every render: observe and measure new rows, unobserve gone ones,
  // then restore scroll before the browser paints.
  useLayoutEffect(() => {
    const c = content.current;
    const p = parts.current;
    if (!c || !p) return;
    const seen = new Set<Element>();
    model.v.batch(() => {
      for (const row of c.querySelectorAll<HTMLElement>(":scope > [data-id]")) {
        seen.add(row);
        const id = row.dataset.id!;
        if (observed.current.get(row) !== id) {
          observed.current.set(row, id);
          p.ro.observe(row);
          model.recordHeight(id, row.getBoundingClientRect().height);
        }
      }
    });
    for (const row of [...observed.current.keys()]) {
      if (!seen.has(row)) {
        p.ro.unobserve(row);
        observed.current.delete(row);
      }
    }
    const grew = model.grewAtEnd;
    model.grewAtEnd = false;
    p.ctl.afterRender(grew);
    if (!firstMessagesMarked && seen.size > 0) {
      firstMessagesMarked = true;
      // Layout effects run before the browser paints this frame.
      performance.mark?.(FIRST_MESSAGES_MARK);
    }
    maybeLoadOlder();
    p.measurer.schedule();
  });

  // New content while scrolled away: flag it on the jump button.
  const lastId = base[base.length - 1]?.id;
  useLayoutEffect(() => {
    if (away && lastId && !model.v.stickToBottom) setUnread(true);
  }, [lastId]);
  // Pinned again without a user scroll (sending from scrolled up, S5): the
  // list is on its way to the bottom, so "jump to latest" goes.
  useLayoutEffect(() => {
    if (model.v.stickToBottom && (away || unread)) {
      setAway(false);
      setUnread(false);
    }
  });

  // "Jump to chat" (Activity): bring a card into view just under the header,
  // and flash it so the eye finds it. A request made before this list
  // mounted (an earlier list's) is not one.
  const mountJump = useRef(jumpTo);
  useLayoutEffect(() => {
    const ctl = parts.current?.ctl;
    if (!jumpTo || !ctl || jumpTo === mountJump.current) return;
    const i = model.items.findIndex((m) => cardId(m) === jumpTo.id);
    if (i < 0) return;
    ctl.jumpTo(i);
    const raf = requestAnimationFrame(() => {
      const id = model.v.idAt(i);
      const row = id ? content.current?.querySelector<HTMLElement>(`:scope > [data-id="${CSS.escape(id)}"]`) : null;
      if (!row) return;
      row.classList.remove("is-flash");
      void row.offsetWidth; // restart the animation
      row.classList.add("is-flash");
    });
    return () => cancelAnimationFrame(raf);
  }, [jumpTo?.n]);

  return (
    <div class="list-wrap">
      <main class="list" ref={scroller} aria-label="Conversation">
        <div class="list-content" ref={content}>
          <div class="list-pad" style={{ height: `${r.padTop}px` }} aria-hidden="true" />
          {list.slice(r.start, r.end).map((m) => (
            // Keyed by clientId so the optimistic bubble and the server's copy are one row.
            <ListRow
              key={(m.kind === "message" && m.msg.clientId) || rowKey(m)}
              m={m}
              onRetry={onRetry}
              onOpenTask={onOpenTask}
            />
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
        onClick={() => parts.current?.ctl.jumpToLatest()}
      >
        <svg width="18" height="18" viewBox="0 0 24 24" aria-hidden="true">
          <path fill="currentColor" d="M12 20l-7-7 1.4-1.4 4.6 4.6V4h2v12.2l4.6-4.6L19 13z" />
        </svg>
      </button>
    </div>
  );
}
