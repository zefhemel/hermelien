// Chat screen: header (agent name, avatar, live status), the message list (the
// only scroller) and the composer, laid out as a column inside the
// viewport-sized app root (see viewport.ts and index.html).

import { useEffect, useRef } from "preact/hooks";
import type { Message } from "../protocol";
import { agents, connection, status } from "../store/chat";
import { Composer } from "./Composer";
import { MessageList, type FetchHistory } from "./MessageList";

export const OFFLINE_STATUS = "Offline — messages will send when you're back";

/** A downward drag longer than this on the list dismisses the keyboard. */
export const DISMISS_DRAG_PX = 32;
const AT_BOTTOM_PX = 24;

export interface ChatViewProps {
  agentId: string;
  onSend: (text: string) => void;
  initialDraft?: string;
  onDraft?: (text: string) => void;
  loadHistory?: FetchHistory;
  onRetry?: (msg: Message) => void;
}

/** Pure: whether a drag on the list should dismiss the keyboard. */
export function shouldDismissKeyboard(dy: number, composerFocused: boolean, listAtBottom: boolean): boolean {
  return composerFocused && listAtBottom && dy > DISMISS_DRAG_PX;
}

export function statusLine(agentId: string): string {
  if (connection.value === "offline") return OFFLINE_STATUS;
  return status.value.get(agentId) ?? "";
}

export function ChatView({ agentId, onSend, initialDraft, onDraft, loadHistory, onRetry }: ChatViewProps) {
  const agent = agents.value.get(agentId);
  const name = agent?.name || "Hermes";
  const header = useRef<HTMLElement>(null);

  // Swipe down on the list to dismiss the keyboard. Taps don't blur, so text
  // in messages can still be selected.
  useEffect(() => {
    const root = header.current?.parentElement;
    if (!root) return;
    let startY: number | null = null;
    let list: HTMLElement | null = null;
    // Captured at touchstart: once the drag starts, the list may scroll.
    let atBottom = false;
    const onStart = (e: TouchEvent) => {
      list = (e.target as Element | null)?.closest?.<HTMLElement>(".list") ?? null;
      if (!list || e.touches.length !== 1) {
        startY = null;
        return;
      }
      startY = e.touches[0].clientY;
      atBottom = list.scrollHeight - list.scrollTop - list.clientHeight <= AT_BOTTOM_PX;
    };
    const onMove = (e: TouchEvent) => {
      if (startY === null || !list) return;
      const field = root.querySelector<HTMLTextAreaElement>("[data-composer] textarea");
      const focused = !!field && document.activeElement === field;
      if (shouldDismissKeyboard(e.touches[0].clientY - startY, focused, atBottom)) {
        field!.blur();
        startY = null;
      }
    };
    const onEnd = () => {
      startY = null;
    };
    root.addEventListener("touchstart", onStart, { passive: true });
    root.addEventListener("touchmove", onMove, { passive: true });
    root.addEventListener("touchend", onEnd, { passive: true });
    root.addEventListener("touchcancel", onEnd, { passive: true });
    return () => {
      root.removeEventListener("touchstart", onStart);
      root.removeEventListener("touchmove", onMove);
      root.removeEventListener("touchend", onEnd);
      root.removeEventListener("touchcancel", onEnd);
    };
  }, []);

  return (
    <>
      <header class="header" ref={header}>
        <div class="avatar" aria-hidden="true">
          {name.slice(0, 1).toUpperCase()}
        </div>
        <div class="header-text">
          <h1 class="title">{name}</h1>
          <div class="status" aria-live="polite">
            {statusLine(agentId)}
          </div>
        </div>
      </header>
      <MessageList agentId={agentId} loadHistory={loadHistory} onRetry={onRetry} />
      <Composer onSend={onSend} initialText={initialDraft} onDraft={onDraft} />
    </>
  );
}
