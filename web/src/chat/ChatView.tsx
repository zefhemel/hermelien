// Chat screen: floating header (the bot's face and name, see Header.tsx), the message list (the
// only scroller) and the composer, laid out as a column inside the
// viewport-sized app root (see viewport.ts and src/shell/chrome.css). The sheets (bot
// settings, Activity, a task) open over it.
//
// It shows the agent's visible chat (store/chat.ts visibleChat). Once the
// chats chunk is in, its title line goes under the name (every chat, the Bot
// Chat as "Main chat"), and a chat other than the Bot Chat gets its composer
// (src/chats/ChatBanner.tsx). A New chat (src/chats/newChat.tsx) takes the
// place of the list and the composer.

import { useEffect, useRef, useState } from "preact/hooks";
import type { Message } from "../protocol";
import { agents, connection, currentChatKey, jumpRequest, menuOpen, prompts, requestJump, status, tasks, upNext } from "../store/chat";
import { attentionOf } from "./attention";
import { Composer } from "./Composer";
import { drafts } from "./drafts";
import { Header } from "./Header";
import { cardModule, loadCards } from "./lazyCards";
import { chatsModule, loadChats } from "./lazyChats";
import { applyTint, lookOf, readLook, saveLook } from "./look";
import type { FetchHistory } from "../sync/history";
import { lazy } from "../lazy";
import { MessageList } from "./MessageList";
import type { UpdateApi } from "./UpdateNotice";

// The server update (version checks, the pill) is its own chunk, loaded right
// after the first paint, and again when back online if that failed.
const [updateModule, loadUpdate] = lazy(() => import("./UpdateNotice"));

/** A downward drag longer than this on the list dismisses the keyboard. */
export const DISMISS_DRAG_PX = 32;
const AT_BOTTOM_PX = 24;

export interface ChatViewProps {
  agentId: string;
  /** Sends text into the chat shown, or the chat key named. */
  onSend: (text: string, chat?: string) => void;
  onDraft?: (text: string) => void;
  loadHistory?: FetchHistory;
  onRetry?: (msg: Message) => void;
  /** Closes the connection and cache as the bot sheet's Log out forgets them; unset when the server has no login. */
  onLogout?: () => void;
  /** For tests. */
  updateApi?: UpdateApi;
}

/** Pure: whether a drag on the list should dismiss the keyboard. */
export function shouldDismissKeyboard(dy: number, composerFocused: boolean, listAtBottom: boolean): boolean {
  return composerFocused && listAtBottom && dy > DISMISS_DRAG_PX;
}

/**
 * Pure: whether the list is at the bottom for the swipe-to-dismiss gesture.
 * Pinned counts too: while following a streaming reply the list can trail
 * the growing bottom by more than the threshold (S11).
 */
export function listAtBottom(
  list: { scrollHeight: number; scrollTop: number; clientHeight: number },
  pinned: boolean,
): boolean {
  return pinned || list.scrollHeight - list.scrollTop - list.clientHeight <= AT_BOTTOM_PX;
}

export function ChatView({ agentId, onSend, onDraft, loadHistory, onRetry, onLogout, updateApi }: ChatViewProps) {
  const agent = agents.value.get(agentId);
  // Before the agent is known (first launch, no cache), the look saved last time.
  const look = agent ? lookOf(agent) : (readLook() ?? lookOf(undefined));
  const header = useRef<HTMLElement>(null);
  const field = useRef<HTMLTextAreaElement>(null);
  // Whether the list follows the bottom (MessageList's onPinnedChange).
  const pinned = useRef(false);
  const [editing, setEditing] = useState(false);
  const [updating, setUpdating] = useState(false);
  const Update = updateModule.value?.ServerUpdate;
  // The task whose sheet is open: its chat (Activity opens other chats'
  // tasks too) and id, so the sheet follows its updates.
  const [openTask, setOpenTask] = useState<[string, string] | null>(null);
  const cards = cardModule.value;
  const chat = currentChatKey(agentId);
  const waiting = upNext(chat).value.length > 0;
  const online = connection.value === "online";
  // The up next tray comes with the cards chunk: load it as soon as a message
  // waits. A failed load is retried when the connection comes back, not on
  // every render.
  useEffect(() => {
    if (!cards && waiting) void loadCards();
  }, [cards, waiting, online]);
  useEffect(() => {
    void loadUpdate();
  }, [online]);
  // The chats chunk loads right after the first paint: it brings the title
  // line under the name, and the menu. A failed load is tried again when
  // back online or when the menu opens. (Only that chunk switches to another
  // chat, so it's in by then.)
  const menu = menuOpen.value;
  const Chats = chatsModule.value;
  useEffect(() => {
    void loadChats();
  }, [menu, online]);
  const Bottom = (chat !== agentId && Chats?.ChatComposer) || Composer;
  const New = Chats?.newChatFor.value == agentId && Chats.NewChat;
  const taskList = tasks(chat).value;
  const [activity, setActivity] = useState(false);
  const attention = attentionOf(prompts(chat).value, taskList);
  const openTaskSheet = (id: string, c = chat) => {
    setOpenTask([c, id]);
    void loadCards();
  };

  useEffect(() => {
    applyTint(look.color);
    if (agent) saveLook(look);
  }, [agent, look.title, look.color, look.avatar, look.shape]);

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
      atBottom = listAtBottom(list, pinned.current);
    };
    const onMove = (e: TouchEvent) => {
      if (startY === null || !list) return;
      const ta = field.current;
      const focused = !!ta && document.activeElement === ta;
      if (shouldDismissKeyboard(e.touches[0].clientY - startY, focused, atBottom)) {
        ta!.blur();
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
      {/* The menu's slot: beside the chat on wide screens (chrome.css), else an overlay. */}
      {menu && <aside class="nav">{Chats && <Chats.NavMenu />}</aside>}
      <Header
        innerRef={header}
        look={look}
        status={status.value.get(chat) ?? ""}
        connection={connection.value}
        onOpen={() => {
          setEditing(true);
          void loadCards();
        }}
        hideStatus={updating}
        attention={attention}
        onActivity={() => {
          setActivity(true);
          void loadCards();
        }}
      >
        {Chats && <Chats.ChatTitle />}
        {Update && <Update connection={connection.value} api={updateApi} onUpdating={setUpdating} />}
      </Header>
      {New ? (
        <New agentId={agentId} onSend={onSend} />
      ) : (
        <>
          <MessageList
            agentId={agentId}
            loadHistory={loadHistory}
            onRetry={onRetry}
            onOpenTask={openTaskSheet}
            jumpTo={jumpRequest.value}
            onPinnedChange={(p) => (pinned.current = p)}
          />
          {/* In the composer's flow: the list gives it room, as when the composer grows. */}
          {cards && <cards.ComposerTop key={agentId} agentId={agentId} agentName={look.title} online={connection.value === "online"} />}
          <Bottom key={chat} onSend={onSend} initialText={drafts.get(chat)} onDraft={onDraft} fieldRef={field} />
        </>
      )}
      {editing && cards && (
        <cards.BotSheet
          agentId={agentId}
          look={look}
          online={connection.value === "online"}
          onClose={() => setEditing(false)}
          onLogout={onLogout}
        />
      )}
      {activity && cards && (
        <cards.ActivitySheet
          agentId={agentId}
          onClose={() => setActivity(false)}
          onOpenTask={openTaskSheet}
          onJump={(id) => {
            setActivity(false);
            requestJump(id);
          }}
        />
      )}
      {/* After Activity, so a task opened from it sits on top. */}
      {openTask && cards && <cards.OpenTask at={openTask} onClose={() => setOpenTask(null)} />}
    </>
  );
}
