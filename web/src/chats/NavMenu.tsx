// The navigation menu (owner request; spec "Navigation menu"): it slides in
// from the left. On a wide screen it's a sidebar beside the chat, shown by
// default; the burger toggles it and this device remembers (menu.ts). On a
// narrow one it's an overlay that closes on a tap outside, on Escape and
// after picking a row. Its first section is Chats: every served agent, each
// a group headed by its face and name, with its Bot Chat first and then its
// chats (ChatsSection.tsx). A swipe to the left closes the overlay too. The current agent's group is open; the others
// show their Bot Chat only, until tapped. Search applies to the open groups.

import { useEffect, useRef, useState } from "preact/hooks";
import { BotFace } from "../chat/Header";
import { WIDE } from "./menu";
import { lookOf } from "../chat/look";
import type { Agent } from "../protocol";
import { agents, currentAgent, currentChatKey, menuOpen } from "../store/chat";
import { ChatsSection } from "./ChatsSection";
import { switchChat } from "./switch";
import { isUnread, loadViewed, markViewed } from "./viewed";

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
  const visible = currentChatKey(current);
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
}

function AgentGroup({ agent, expanded, visible, q, onToggle, onPick }: AgentGroupProps) {
  const look = lookOf(agent);
  const open = visible === agent.id;
  return (
    <div class={`nav-group${expanded ? " is-expanded" : ""}`}>
      <button type="button" class="nav-agent" aria-expanded={expanded} onClick={onToggle}>
        <BotFace mood="idle" picture={look.avatar} shape={look.shape} color={look.color || undefined} />
        <span class="nav-agent-name">{look.title}</span>
        <span class="nav-chevron" aria-hidden="true" />
      </button>
      <ul class="nav-rows">
        <li class="nav-item">
          <button type="button" class={`nav-row is-home${open ? " is-open" : ""}`} aria-current={open || undefined} onClick={() => onPick(agent.id, "")}>
            <span class="nav-row-top">
              <span class="nav-title">
                <span class="nav-star" aria-hidden="true">
                  ★{" "}
                </span>
                Bot Chat
              </span>
              {!open && isUnread(agent.id) && <span class="nav-unread" role="img" aria-label="Unread" />}
              {open && <span class="nav-open">✓ open</span>}
            </span>
          </button>
        </li>
      </ul>
      {expanded && <ChatsSection agentId={agent.id} q={q} visible={visible} onPick={(sid) => onPick(agent.id, sid)} />}
    </div>
  );
}
