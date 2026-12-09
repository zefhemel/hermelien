// The chat's chrome when it isn't the Bot Chat (spec "Switching"):
// ChatComposer, which ChatView renders in place of its composer for such a
// chat once the chats chunk is in, brings both parts. One slot on the first
// screen, not two (its JS budget):
//
// - ChatBanner: "‹ Bot Chat" goes home, the title opens the menu, "⋯"
//   offers Archive (not for a running chat; "Archived · Undo" after, as in
//   the menu) and Copy link. Laid out under the header (chats.css), though
//   it comes after the list in the page.
// - the composer, its placeholder naming the chat; for a messaging-lane
//   chat (read-only) a one-line note instead.
//
// Both read the chat shown from the store (currentAgent, visibleChat) and its
// row from info.ts.

import { useEffect, useRef, useState } from "preact/hooks";
import { Composer, type ComposerProps } from "../chat/Composer";
import { connection, currentAgent, menuOpen, visibleChat } from "../store/chat";
import { archiveSession } from "./api";
import { failure, sourceWords, UNDO_MS } from "./ChatsSection";
import { infoOf } from "./info";
import { goHome, switchChat } from "./switch";
import { toast } from "./toast";

/** The chat shown: its agent, and its session ("" for the Bot Chat). */
function useShown(): [string, string] {
  const agentId = currentAgent.value;
  return [agentId, visibleChat.value.get(agentId) ?? ""];
}

/** The link that opens this chat (Task 11 reads it at launch). */
export function chatLink(agentId: string, sessionId: string): string {
  return `${location.origin}/?${new URLSearchParams({ agent: agentId, session: sessionId })}`;
}

export function ChatBanner() {
  const [agentId, sessionId] = useShown();
  const [more, setMore] = useState(false);
  const banner = useRef<HTMLDivElement>(null);
  // The ⋯ menu closes on Escape (back to ⋯) and on a tap outside the banner.
  useEffect(() => {
    if (!more) return;
    const key = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      setMore(false);
      banner.current?.querySelector<HTMLElement>(".chat-banner-more")?.focus();
    };
    const tap = (e: Event) => {
      if (!banner.current?.contains(e.target as Node)) setMore(false);
    };
    window.addEventListener("keydown", key);
    document.addEventListener("pointerdown", tap);
    return () => {
      window.removeEventListener("keydown", key);
      document.removeEventListener("pointerdown", tap);
    };
  }, [more]);
  if (!sessionId) return null;
  const info = infoOf(agentId, sessionId);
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
    <div class="chat-banner" ref={banner}>
      <button type="button" class="chat-banner-home" onClick={() => switchChat(agentId, "")}>
        ‹ Bot Chat
      </button>
      <button type="button" class="chat-banner-title" onClick={() => (menuOpen.value = true)}>
        {info ? info.title || "Untitled" : "…"}
      </button>
      <button type="button" class="chat-banner-more" aria-label="More for this chat" aria-expanded={more} onClick={() => setMore(!more)}>
        ⋯
      </button>
      {more && (
        <div class="chat-banner-menu">
          {online && !info?.running && (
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
  return (
    <>
      <ChatBanner />
      {info?.readOnly ? (
        <p class="chat-readonly">{from ? `Read-only · reply in ${from}` : "Read-only"}</p>
      ) : (
        <Composer {...props} placeholder={info ? `Reply in ${info.title || "Untitled"}` : undefined} />
      )}
    </>
  );
}
