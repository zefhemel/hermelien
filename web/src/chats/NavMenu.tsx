// The navigation menu (owner request; spec "Navigation menu"): it slides in
// from the left. On a wide screen it's a sidebar beside the chat, shown by
// default; the burger toggles it and this device remembers (menu.ts). On a
// narrow one it's an overlay that closes on a tap outside, on Escape and
// after picking a row. Its first section is Chats: every served agent, each
// a group headed by its face and name. Under the header, the agent's chats
// as siblings: its Bot Chat ("Main chat") first, then the others
// (ChatsSection.tsx). Tapping the header's name, or its chevron, shows or
// hides them; its "+" starts a New chat with the agent (newChat.tsx). A
// collapsed agent's header has a dot when one of its chats is unread. A
// swipe to the left closes the overlay too. The current agent's group is
// open; the others show their header only, until expanded. Search applies
// to the open groups.

import { useEffect, useRef, useState } from "preact/hooks";
import { BotFace } from "../chat/Header";
import { WIDE } from "./menu";
import { lookOf } from "../chat/look";
import type { Agent } from "../protocol";
import { agents, currentAgent, currentChatKey, menuOpen } from "../store/chat";
import { anyUnread, ChatsSection } from "./ChatsSection";
import { newChatFor, startNewChat, switchChat } from "./switch";
import { loadViewed, markViewed } from "./viewed";

/** The search waits this long after the last keystroke. */
export const SEARCH_MS = 250;

/** A swipe at least this far to the left (and more sideways than down) closes the overlay. */
export const SWIPE_PX = 50;

const wideNow = () => typeof matchMedia === "function" && matchMedia(WIDE).matches;

/** Whether the screen is wide enough for the sidebar, following changes. */
function useWide(): boolean {
  const [wide, setWide] = useState(wideNow);
  useEffect(() => {
    if (typeof matchMedia !== "function") return;
    const m = matchMedia(WIDE);
    const on = () => setWide(m.matches);
    m.addEventListener("change", on);
    return () => m.removeEventListener("change", on);
  }, []);
  return wide;
}

const close = () => (menuOpen.value = false);

export function NavMenu() {
  const wide = useWide();
  const [text, setText] = useState("");
  const [q, setQ] = useState("");
  const current = currentAgent.value;
  // A New chat shows none of the agent's chats.
  const visible = newChatFor.value === current ? "" : currentChatKey(current);
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set([current]));
  const touch = useRef<{ x: number; y: number } | null>(null);

  useEffect(() => {
    const t = setTimeout(() => setQ(text.trim()), SEARCH_MS);
    return () => clearTimeout(t);
  }, [text]);
  // Switched to another agent (here, or a chip): its group opens.
  useEffect(() => setExpanded((s) => (s.has(current) ? s : new Set(s).add(current))), [current]);
  useEffect(() => {
    void loadViewed();
    markViewed(visible);
  }, []);
  useEffect(() => {
    if (wide) return;
    const onKey = (e: KeyboardEvent) => {
      // A sheet over the menu takes its own Escape.
      if (e.key === "Escape" && !document.querySelector(".sheet-backdrop")) close();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [wide]);

  const pick = (agentId: string, sessionId: string) => {
    switchChat(agentId, sessionId);
    if (!wide) close();
  };
  const startNew = (agentId: string) => {
    startNewChat(agentId);
    if (!wide) close();
  };
  const toggle = (id: string) =>
    setExpanded((s) => {
      const n = new Set(s);
      if (!n.delete(id)) n.add(id);
      return n;
    });

  return (
    <>
      {!wide && <div class="nav-scrim" onClick={close} />}
      <nav
        class={`nav-panel ${wide ? "is-sidebar" : "is-overlay"}`}
        aria-label="Menu"
        onTouchStart={(e) => {
          const t = e.touches[0];
          touch.current = !wide && e.touches.length === 1 ? { x: t.clientX, y: t.clientY } : null;
        }}
        onTouchEnd={(e) => {
          const start = touch.current;
          touch.current = null;
          const t = e.changedTouches[0];
          if (!start || !t) return;
          const dx = t.clientX - start.x;
          if (dx < -SWIPE_PX && Math.abs(dx) > Math.abs(t.clientY - start.y)) close();
        }}
      >
        <div class="nav-head">
          <button type="button" class="nav-close" aria-label="Close menu" onClick={close} />
          <h2>Menu</h2>
        </div>
        <div class="nav-body">
          <section class="nav-section" aria-label="Chats">
            <h3 class="nav-heading">Chats</h3>
            <input
              type="search"
              class="nav-search"
              placeholder="Search titles"
              aria-label="Search titles"
              value={text}
              onInput={(e) => setText(e.currentTarget.value)}
            />
            {[...agents.value.values()].map((a) => (
              <AgentGroup
                key={a.id}
                agent={a}
                expanded={expanded.has(a.id)}
                visible={visible}
                q={q}
                onToggle={() => toggle(a.id)}
                onPick={pick}
                onNew={() => startNew(a.id)}
              />
            ))}
          </section>
        </div>
      </nav>
    </>
  );
}

interface AgentGroupProps {
  agent: Agent;
  expanded: boolean;
  visible: string;
  q: string;
  onToggle: () => void;
  onPick: (agentId: string, sessionId: string) => void;
  onNew: () => void;
}

function AgentGroup({ agent, expanded, visible, q, onToggle, onPick, onNew }: AgentGroupProps) {
  const look = lookOf(agent);
  return (
    <div class={`nav-group${expanded ? " is-expanded" : ""}`}>
      <div class="nav-agent">
        <button type="button" class="nav-agent-pick" aria-expanded={expanded} onClick={onToggle}>
          <BotFace mood="idle" picture={look.avatar} shape={look.shape} color={look.color || undefined} />
          <span class="nav-agent-name">{look.title}</span>
          {!expanded && anyUnread(agent.id, visible) && <span class="nav-unread" role="img" aria-label="Unread" />}
        </button>
        <button type="button" class="nav-new" aria-label={`New chat with ${look.title}`} onClick={onNew}>
          <span aria-hidden="true">+</span>
        </button>
        {/* The name's toggle for pointers: one tab stop and one announcement (the name's). */}
        <button type="button" class="nav-toggle" aria-hidden="true" tabIndex={-1} onClick={onToggle}>
          <span class="nav-chevron" />
        </button>
      </div>
      {expanded && <ChatsSection agentId={agent.id} q={q} visible={visible} onPick={(sid) => onPick(agent.id, sid)} />}
    </div>
  );
}
