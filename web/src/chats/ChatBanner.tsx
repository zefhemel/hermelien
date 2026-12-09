// The chat's chrome from the chats chunk (spec "Switching"; owner: chats
// are siblings, so no "‹ Bot Chat" banner):
//
// - ChatTitle, which ChatView renders under the agent's name once the chunk
//   is in: the chat's title ("Main chat" for the Bot Chat, "New chat" for
//   one not yet created) with a chevron, opening the menu to switch chats,
//   and "⋯" beside it: Copy link, and Archive for a chat other than the Bot
//   Chat (not while it runs; "Archived · Undo" after, as in the menu). A New
//   chat has no "⋯": nothing to link or archive yet.
// - ChatComposer, which ChatView renders in place of its composer for a
//   chat other than the Bot Chat: its placeholder naming the chat; for a
//   messaging-lane chat (read-only) a one-line note instead.
//
// Both read the chat shown from the store (currentAgent, visibleChat) and its
// row from info.ts.

import { useEffect, useRef, useState } from "preact/hooks";
import { Composer, type ComposerProps } from "../chat/Composer";
import { connection, currentAgent, menuOpen, visibleChat } from "../store/chat";
import { archiveSession } from "./api";
import { failure, sourceWords, UNDO_MS } from "./ChatsSection";
import { infoOf, knownHome, MAIN_CHAT } from "./info";
import { goHome, newChatFor, switchChat } from "./switch";
import { toast } from "./toast";

/** The chat shown: its agent, and its session ("" for the Bot Chat). */
function useShown(): [string, string] {
  const agentId = currentAgent.value;
  return [agentId, visibleChat.value.get(agentId) ?? ""];
}

/** The link that opens this chat (push/link.ts reads it at launch); the Bot Chat's names no session. */
export function chatLink(agentId: string, sessionId: string): string {
  return `${location.origin}/?${new URLSearchParams(sessionId ? { agent: agentId, session: sessionId } : { agent: agentId })}`;
}

export function ChatTitle() {
  const [agentId, sessionId] = useShown();
  const [more, setMore] = useState(false);
  const line = useRef<HTMLDivElement>(null);
  // The ⋯ menu closes on Escape (back to ⋯) and on a tap outside the line.
  useEffect(() => {
    if (!more) return;
    const key = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      setMore(false);
      line.current?.querySelector<HTMLElement>(".chat-more")?.focus();
    };
    const tap = (e: Event) => {
      if (!line.current?.contains(e.target as Node)) setMore(false);
    };
    window.addEventListener("keydown", key);
    document.addEventListener("pointerdown", tap);
    return () => {
      window.removeEventListener("keydown", key);
      document.removeEventListener("pointerdown", tap);
    };
  }, [more]);
  const fresh = newChatFor.value === agentId;
  const info = sessionId ? infoOf(agentId, sessionId) : undefined;
  // The Bot Chat by its own id too (a chip or link before its home id was known).
  const main = !sessionId || !!info?.home || sessionId === knownHome(agentId);
  const title = fresh ? "New chat" : main ? MAIN_CHAT : info ? info.title || "Untitled" : "…";
  const online = connection.value === "online";

  const archive = async () => {
    setMore(false);
    try {
      await archiveSession(agentId, sessionId, true);
    } catch (e) {
      toast(failure(e, "Couldn't archive"));
      return;
    }
    // Home first, if it's still shown (not if you went elsewhere meanwhile):
    // the server's chatClosed then finds it gone, and adds no toast.
    if (visibleChat.peek().get(agentId) === sessionId) goHome(agentId);
    // As the menu's Archive: Undo for a few seconds, which also comes back here.
    toast("Archived", UNDO_MS, async () => {
      try {
        await archiveSession(agentId, sessionId, false);
        switchChat(agentId, sessionId);
      } catch (e) {
        toast(failure(e, "Couldn't restore"));
      }
    });
  };
  const copy = async () => {
    setMore(false);
    try {
      await navigator.clipboard.writeText(chatLink(agentId, sessionId));
      toast("Link copied");
    } catch {
      toast("Couldn't copy the link");
    }
  };

  return (
    <div class="chat-line" ref={line}>
      <button type="button" class="chat-title" aria-label={`Chats: ${title}`} onClick={() => (menuOpen.value = true)}>
        <span>{title}</span>
      </button>
      {!fresh && (
        <button type="button" class="chat-more" aria-label="More for this chat" aria-expanded={more} onClick={() => setMore(!more)}>
          ⋯
        </button>
      )}
      {more && !fresh && (
        <div class="chat-line-menu">
          {!main && online && !info?.running && (
            <button type="button" onClick={() => void archive()}>
              Archive
            </button>
          )}
          <button type="button" onClick={() => void copy()}>
            Copy link
          </button>
        </div>
      )}
    </div>
  );
}

export function ChatComposer(props: ComposerProps) {
  const [agentId, sessionId] = useShown();
  const info = sessionId ? infoOf(agentId, sessionId) : undefined;
  const from = info?.readOnly && sourceWords(info.source);
  return info?.readOnly ? (
    <p class="chat-readonly">{from ? `Read-only · reply in ${from}` : "Read-only"}</p>
  ) : (
    <Composer {...props} placeholder={info ? `Reply in ${info.title || "Untitled"}` : undefined} />
  );
}
