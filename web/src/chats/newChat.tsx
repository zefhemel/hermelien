// A New chat (owner request): shown by the menu's "+" on an agent's header,
// or ⌘⇧O / Ctrl+Shift+O (chat/lazyChats.ts) for the agent on screen
// (switch.ts startNewChat). An empty view, in place of the list and the
// composer (ChatView): the banner reads "New chat" with "‹ Bot Chat" to go
// back, and the composer, focused, names the agent.
//
// Nothing exists until the first message: then the chat is created (one
// request id per New chat, so a retry gets the same one), switched to, and
// the message is sent into it as any send (ChatView's onSend: optimistic
// bubble, outbox, retries). Messages sent while it's being created follow
// in order. A failed create stays here, the text back in the composer, with
// a toast. One that finishes after you left doesn't take you there. The text typed here is kept in memory only, never as a draft:
// leaving leaves nothing behind. The new chat is untitled until Hermes
// titles it from that message (watchTitles).

import { effect } from "@preact/signals";
import { useEffect, useRef, useState } from "preact/hooks";
import { Composer } from "../chat/Composer";
import { drafts } from "../chat/drafts";
import { lookOf } from "../chat/look";
import { chatKey } from "../model";
import { agents, chatsFrame, visibleChat } from "../store/chat";
import { newClientId } from "../sync/actions";
import { createSession } from "./api";
import { failure } from "./ChatsSection";
import { chatInfo, refreshInfo, remember } from "./info";
import { switchChat } from "./switch";
import { toast } from "./toast";

export { newChatFor, startNewChat } from "./switch";

/**
 * Titles a chat shown untitled (a New chat after its first message, which
 * Hermes titles during the turn): each of the agent's sessionsChanged lists
 * its first page anew until the row has a title. Installed when the chunk
 * loads.
 */
export function watchTitles(): () => void {
  // A frame from before the chunk loaded is old news.
  const before = chatsFrame.peek();
  return effect(() => {
    const f = chatsFrame.value;
    if (f === before || f?.t !== "sessionsChanged") return;
    const sid = visibleChat.peek().get(f.agentId);
    if (sid && chatInfo.peek().get(chatKey(f.agentId, sid))?.title === "") refreshInfo(f.agentId);
  });
}

export interface NewChatProps {
  agentId: string;
  /** Sends text into the chat shown, or the chat key named (main.tsx). */
  onSend: (text: string, chat?: string) => void;
}

/** A New chat with the agent: anew for each agent. */
export function NewChat(props: NewChatProps) {
  return <NewChatView key={props.agentId} {...props} />;
}

function NewChatView({ agentId, onSend }: NewChatProps) {
  const name = lookOf(agents.value.get(agentId)).title;
  const field = useRef<HTMLTextAreaElement>(null);
  // The composer's text, and a key that remounts it with that text after a failed create.
  const text = useRef("");
  const [restored, setRestored] = useState(0);
  // The create: its request id (kept until one succeeds), and the messages waiting for it.
  const create = useRef<{ requestId: string; waiting: string[] | null }>({ requestId: "", waiting: null });

  // Whether this view is still shown: once left, a create that finishes doesn't come back here.
  const shown = useRef(true);
  useEffect(() => () => void (shown.current = false), []);
  useEffect(() => field.current?.focus({ preventScroll: true }), [restored]);

  const send = async (value: string) => {
    const c = create.current;
    if (c.waiting) {
      c.waiting.push(value);
      return;
    }
    c.waiting = [value];
    c.requestId ||= newClientId();
    let id: string;
    try {
      id = await createSession(agentId, c.requestId);
    } catch (e) {
      toast(failure(e, "Couldn't start a new chat"));
      // The composer emptied on send: what was sent comes back, before anything typed since.
      text.current = [...c.waiting, text.current].filter(Boolean).join("\n\n");
      c.waiting = null;
      setRestored((n) => n + 1);
      return;
    }
    const waiting = c.waiting;
    c.waiting = null;
    c.requestId = "";
    // Known before any list shows it: untitled until Hermes titles it.
    remember(agentId, [
      {
        id,
        title: "",
        preview: "",
        source: "",
        lastActiveAt: new Date().toISOString(),
        messages: 0,
        running: false,
        home: false,
        open: true,
        readOnly: false,
      },
    ]);
    const chat = chatKey(agentId, id);
    if (shown.current) {
      // No draft to read: the switch is at once, so the sends go into the new chat.
      drafts.set(chat, "");
      switchChat(agentId, id);
    }
    // Left meanwhile (the create may wait for Hermes): you stay where you
    // went, and the messages still go into the new chat (the menu lists it).
    for (const t of waiting) onSend(t, chat);
  };

  return (
    <>
      <div class="list-wrap">
        <main class="list" aria-label="Conversation" />
      </div>
      <div class="chat-banner">
        <button type="button" class="chat-banner-home" onClick={() => switchChat(agentId, "")}>
          ‹ Bot Chat
        </button>
        <span class="chat-banner-title">New chat</span>
      </div>
      <Composer
        key={restored}
        onSend={(v) => void send(v)}
        initialText={text.current}
        onDraft={(v) => (text.current = v)}
        fieldRef={field}
        placeholder={`Message ${name}`}
      />
    </>
  );
}
