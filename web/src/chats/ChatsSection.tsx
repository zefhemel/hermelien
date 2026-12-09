// One agent's chats in the menu (NavMenu.tsx), under its header, as
// siblings: first its Bot Chat, as "Main chat" (Hermelien's word; the
// session keeps its name), then a page of the other chats, more on
// scrolling to the end, searched by title (Main chat shows when the search
// matches its words, as a title would).
// A row shows its title, a preview, where it started and when it was last
// active, "● working" while a turn runs and a dot when unread. "⋯" offers
// Archive (not for a running chat): the row goes at once (and the chat, if
// shown, goes home), and "Archived · Undo" stays for a few seconds. Offline, the last list of this run shows
// greyed. A sessionsChanged frame for the agent refetches the first page.

import { useEffect, useRef, useState } from "preact/hooks";
import { errorCopy } from "../chat/copy";
import { chatKey } from "../model";
import type { SessionSummary } from "../protocol";
import { chatsFrame, connection, visibleChat } from "../store/chat";
import { timeOf } from "../time";
import { archiveSession, listSessions } from "./api";
import { remember } from "./info";
import { goHome } from "./switch";
import { isUnread, loadViewed } from "./viewed";

/** How long "Archived · Undo" stays. */
export const UNDO_MS = 6000;

/** Where a chat started, in words. */
const SOURCES: Record<string, string> = {
  desktop: "Desktop",
  gui: "Desktop",
  local: "Desktop",
  tui: "Terminal",
  terminal: "Terminal",
  cli: "Terminal",
  telegram: "Telegram",
  whatsapp: "WhatsApp",
  sms: "SMS",
  api: "API",
  cron: "Scheduled",
};

export function sourceWords(source: string): string {
  const s = source.toLowerCase();
  return SOURCES[s] ?? (s ? s[0].toUpperCase() + s.slice(1) : "");
}

/** A short relative time: "now", "5m", "3h", a weekday within the week, else a date. */
export function ago(iso: string, now = Date.now()): string {
  const t = timeOf(iso);
  if (!t) return "";
  const min = Math.floor((now - t) / 60_000);
  if (min < 1) return "now";
  if (min < 60) return `${min}m`;
  if (min < 24 * 60) return `${Math.floor(min / 60)}h`;
  const d = new Date(t);
  if (min < 7 * 24 * 60) return d.toLocaleDateString("en", { weekday: "short" });
  return d.toLocaleDateString("en", { month: "short", day: "numeric" });
}

interface List {
  rows: SessionSummary[];
  next?: string;
  /** The Bot Chat's row, from a first page that listed it. */
  home?: SessionSummary;
}

/** The Bot Chat's label in the menu and above the chat. */
export const MAIN_CHAT = "Main chat";

/** Whether any of the agent's chats known here is unread (a collapsed agent's dot), but `shown`, the key of the chat on screen. */
export function anyUnread(agentId: string, shown: string): boolean {
  const l = lists.get(agentId);
  const unread = (key: string, at?: string) => key !== shown && isUnread(key, timeOf(at));
  return unread(agentId, l?.home?.lastActiveAt) || !!l?.rows.some((s) => unread(chatKey(agentId, s.id), s.lastActiveAt));
}

/** Each agent's last list of this run: shown at once on mounting again, and offline. */
const lists = new Map<string, List>();

/** For tests. */
export function resetLists(): void {
  lists.clear();
}

/** An archived row while its Undo shows. */
interface Archived {
  row: SessionSummary;
  index: number;
  /** The archive request (it never rejects). */
  done: Promise<void>;
  undone?: boolean;
}

/** A failed fetch (no network) has no words of its own. */
export const failure = (e: unknown, fallback: string) => (e instanceof TypeError ? fallback : errorCopy(e, fallback));

export interface ChatsSectionProps {
  agentId: string;
  /** The search, debounced by the menu. */
  q: string;
  /** The key of the chat shown ("✓ open"). */
  visible: string;
  onPick: (sessionId: string) => void;
}

export function ChatsSection({ agentId, q, visible, onPick }: ChatsSectionProps) {
  const [list, setList] = useState<List | null>(() => lists.get(agentId) ?? null);
  const [error, setError] = useState("");
  /** The row whose "⋯" is open. */
  const [more, setMore] = useState<string | null>(null);
  const [archived, setArchived] = useState<Archived | null>(null);
  const undoTimer = useRef<ReturnType<typeof setTimeout>>();
  const online = connection.value === "online";
  const frame = chatsFrame.value;
  const mountFrame = useRef(frame);
  /** Bumped by each first-page fetch: answers to older fetches are dropped. */
  const seq = useRef(0);
  const paging = useRef(false);
  const end = useRef<HTMLLIElement>(null);

  const keep = (l: List) => {
    lists.set(agentId, l);
    setList(l);
  };

  const load = async (cursor?: string) => {
    const n = cursor ? seq.current : ++seq.current;
    try {
      const page = await listSessions(agentId, { q, cursor });
      remember(agentId, page.sessions);
      if (n !== seq.current) return;
      const last = lists.get(agentId);
      const prev = cursor ? (last?.rows ?? []) : [];
      const have = new Set(prev.map((r) => r.id));
      const rows = page.sessions.filter((s) => !s.home && !have.has(s.id));
      const home = page.sessions.find((s) => s.home) ?? last?.home;
      keep({ rows: [...prev, ...rows], next: page.next ?? undefined, home });
      setError("");
    } catch (e) {
      if (n === seq.current) setError(failure(e, "Couldn't load chats"));
    }
  };

  useEffect(() => {
    void loadViewed();
    return () => clearTimeout(undoTimer.current);
  }, []);
  useEffect(() => {
    if (online) void load();
  }, [agentId, q, online]);
  // Reloaded on chatClosed too, not only sessionsChanged: a closed chat's row
  // loses its "open" mark (the server sends no sessionsChanged for that).
  useEffect(() => {
    if (frame && frame !== mountFrame.current && frame.agentId === agentId && online) void load();
  }, [frame]);
  // The end of the list in view: the next page.
  const next = list?.next;
  useEffect(() => {
    const el = end.current;
    if (!el || !next || !online || typeof IntersectionObserver !== "function") return;
    const io = new IntersectionObserver(
      (entries) => {
        if (paging.current || !entries.some((e) => e.isIntersecting)) return;
        paging.current = true;
        void load(next).finally(() => (paging.current = false));
      },
      { rootMargin: "200px" },
    );
    io.observe(el);
    return () => io.disconnect();
  }, [next, online, q]);

  /** Puts an archived row back where it was. */
  const restore = (a: Archived) => {
    const cur = lists.get(agentId) ?? { rows: [] };
    if (cur.rows.some((r) => r.id === a.row.id)) return;
    const rows = [...cur.rows];
    rows.splice(Math.min(Math.max(a.index, 0), rows.length), 0, a.row);
    keep({ ...cur, rows });
  };

  const archive = (row: SessionSummary) => {
    const cur = lists.get(agentId) ?? { rows: [] };
    const a: Archived = { row, index: cur.rows.findIndex((r) => r.id === row.id), done: Promise.resolve() };
    keep({ ...cur, rows: cur.rows.filter((r) => r.id !== row.id) });
    // Shown? Home first: the server's chatClosed then finds it gone, and adds no toast.
    if (visibleChat.peek().get(agentId) === row.id) goHome(agentId);
    setMore(null);
    setError("");
    a.done = archiveSession(agentId, row.id, true).then(
      () => {},
      (e: unknown) => {
        if (a.undone) return;
        restore(a);
        setArchived((x) => (x === a ? null : x));
        setError(failure(e, "Couldn't archive"));
      },
    );
    clearTimeout(undoTimer.current);
    setArchived(a);
    undoTimer.current = setTimeout(() => setArchived((x) => (x === a ? null : x)), UNDO_MS);
  };

  const undo = async (a: Archived) => {
    a.undone = true;
    clearTimeout(undoTimer.current);
    setArchived(null);
    restore(a);
    await a.done;
    try {
      await archiveSession(agentId, a.row.id, false);
    } catch (e) {
      setError(failure(e, "Couldn't restore"));
    }
  };

  const rows = list?.rows ?? [];
  const home = list?.home;
  const withMain = MAIN_CHAT.toLowerCase().includes(q.toLowerCase());
  const mainOpen = visible === agentId;
  return (
    <div class={`nav-chats${online ? "" : " is-offline"}`}>
      {!online && <p class="nav-note">Offline</p>}
      {error && online && <p class="nav-note is-error">{error}</p>}
      <ul class="nav-rows">
        {withMain && (
          <li class="nav-item">
            <button type="button" class={`nav-row nav-main${mainOpen ? " is-open" : ""}`} aria-current={mainOpen || undefined} onClick={() => onPick("")}>
              <span class="nav-row-top">
                <span class="nav-title">{MAIN_CHAT}</span>
                {!mainOpen && isUnread(agentId, timeOf(home?.lastActiveAt)) && <span class="nav-unread" role="img" aria-label="Unread" />}
                {mainOpen && <span class="nav-open">✓ open</span>}
              </span>
              {home && (
                <span class="nav-row-sub">
                  <span class="nav-preview">{home.preview}</span>
                  <span class="nav-meta">{ago(home.lastActiveAt)}</span>
                </span>
              )}
            </button>
          </li>
        )}
        {rows.map((s) => {
          const key = chatKey(agentId, s.id);
          const open = key === visible;
          return (
            <li key={s.id} class="nav-item">
              <button type="button" class={`nav-row${open ? " is-open" : ""}`} aria-current={open || undefined} onClick={() => onPick(s.id)}>
                <span class="nav-row-top">
                  <span class="nav-title">{s.title || "Untitled"}</span>
                  {s.running && <span class="nav-working">● working</span>}
                  {!open && isUnread(key, timeOf(s.lastActiveAt)) && <span class="nav-unread" role="img" aria-label="Unread" />}
                  {open && <span class="nav-open">✓ open</span>}
                </span>
                <span class="nav-row-sub">
                  <span class="nav-preview">{s.preview}</span>
                  <span class="nav-meta">{[sourceWords(s.source), ago(s.lastActiveAt)].filter(Boolean).join(" · ")}</span>
                </span>
              </button>
              {!s.running && online && (
                <button
                  type="button"
                  class="nav-more"
                  aria-label={`More for ${s.title || "Untitled"}`}
                  aria-expanded={more === s.id}
                  onClick={() => setMore(more === s.id ? null : s.id)}
                >
                  ⋯
                </button>
              )}
              {more === s.id && !s.running && online && (
                <button type="button" class="nav-archive" onClick={() => archive(s)}>
                  Archive
                </button>
              )}
            </li>
          );
        })}
        {next && <li ref={end} class="nav-end" aria-hidden="true" />}
      </ul>
      {list === null && online && !error && <p class="nav-note">Loading…</p>}
      {list !== null && rows.length === 0 && !(q && withMain) && <p class="nav-note">{q ? "No chats match" : "No other chats"}</p>}
      {archived && (
        <div class="nav-toast" role="status">
          <span>Archived</span> · <button type="button" onClick={() => void undo(archived)}>Undo</button>
        </div>
      )}
    </div>
  );
}
