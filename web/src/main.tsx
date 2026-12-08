import { effect, signal } from "@preact/signals";
import { render } from "preact";
import { ChatView, type ChatViewProps } from "./chat/ChatView";
import { loadCards } from "./chat/lazyCards";
import { ConnectionContext } from "./chat/ConnectionContext";
import { freshIds } from "./chat/fresh";
import { LOOK_KEY } from "./chat/look";
import { setHeightStore } from "./chat/heightCache";
import { installViewport } from "./chat/viewport";
import { hydrate, hydratePrompts, hydrateTasks, liveText, prependHistory, replaceAgents } from "./store/chat";
import { fetchSession, logout, needsLogin, session } from "./server";
import {
  DB_NAME,
  getAgents,
  getMeta,
  loadPrompts,
  loadRecent,
  loadTasks,
  openDB,
  requestPersist,
  schedulePurge,
  setMeta,
  type DB,
} from "./store/db";
import { offlineConn } from "./sync/actions";
import { CACHED_MESSAGES, createConnection, type Connection } from "./sync/connection";
import { checkForUpdates, consumeRestoredDraft, importWithRecovery, setUpdateHooks, startUpdates } from "./update";

let qaStarted: Promise<void> | null = null;

/**
 * Loads the QA instrumentation (a separate chunk) and starts it. Through
 * importWithRecovery: a chunk missing after a deploy reloads onto the new build.
 */
function startQA(): Promise<void> {
  qaStarted ??= importWithRecovery(() => import("./qa/metrics")).then(({ startQA: start }) => {
    start({
      endpoint: "/debug/metrics",
      driver: "/debug/scenario",
      badge: true,
      scenario: () => new URLSearchParams(location.search).get("scenario") ?? "default",
    });
  });
  qaStarted.catch(() => {
    qaStarted = null;
  });
  return qaStarted;
}

window.__hermelien = { build: __BUILD_ID__, startQA };

const DEFAULT_AGENT = "default";
const DRAFT_SAVE_MS = 400;
const draftKey = (agentId: string) => `draft:${agentId}`;

function wsURL(): string {
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${location.host}/ws`;
}

// The login form is its own chunk: most servers have no login.
const loginView = signal<typeof import("./LoginView").LoginView | null>(null);
effect(() => {
  if (needsLogin.value && !loginView.peek()) {
    void importWithRecovery(() => import("./LoginView")).then(
      (m) => (loginView.value = m.LoginView),
      () => {},
    );
  }
});

/** The chat, or the login form while the server wants a login. */
function App(props: ChatViewProps) {
  if (needsLogin.value) {
    const LoginView = loginView.value;
    return LoginView ? <LoginView onLoggedIn={() => location.reload()} /> : null;
  }
  return <ChatView {...props} onLogout={session.value?.auth ? props.onLogout : undefined} />;
}

/** Forgets this device's copy of the chat (on logout). */
async function deleteLocalData(): Promise<void> {
  await new Promise<void>((resolve) => {
    try {
      const req = indexedDB.deleteDatabase(DB_NAME);
      req.onsuccess = req.onerror = req.onblocked = () => resolve();
    } catch {
      resolve();
    }
  });
  try {
    await caches.delete("avatars");
  } catch {
    // no Cache API (insecure context)
  }
  localStorage.removeItem(LOOK_KEY);
}

// Boot order: IndexedDB → cached messages → first render → network. The first
// render never waits on the network.
async function boot(): Promise<void> {
  const root = document.getElementById("app")!;
  installViewport(root);
  // Is there a login, and do we have a session? (Not awaited: the first
  // paint never waits on the network.)
  void fetchSession();

  let db: DB | null = null;
  let agentId = DEFAULT_AGENT;
  let draft = consumeRestoredDraft();
  try {
    db = await openDB();
    agentId = (await getMeta<string>(db, "lastAgent")) ?? DEFAULT_AGENT;
    const [recent, cachedAgents, cachedPrompts, cachedTasks, savedDraft] = await Promise.all([
      loadRecent(db, agentId),
      getAgents(db),
      loadPrompts(db, agentId),
      loadTasks(db, agentId),
      draft === null ? getMeta<string>(db, draftKey(agentId)) : Promise.resolve(undefined),
    ]);
    replaceAgents(cachedAgents);
    hydrate(agentId, recent);
    hydratePrompts(agentId, cachedPrompts);
    hydrateTasks(agentId, cachedTasks);
    draft ??= savedDraft ?? null;
  } catch (err) {
    // No IndexedDB (e.g. some private modes): run without a cache.
    console.error("hermelien: cache unavailable", err);
    db = null;
  }

  let conn: Connection | null = null;
  const saveDraft = (text: string) => (db ? setMeta(db, draftKey(agentId), text) : undefined);
  let draftTimer: ReturnType<typeof setTimeout> | undefined;
  const onDraft = (text: string) => {
    clearTimeout(draftTimer);
    draftTimer = setTimeout(() => void saveDraft(text), DRAFT_SAVE_MS);
  };
  const onSend = (text: string) => {
    clearTimeout(draftTimer);
    void saveDraft("");
    const m = conn?.send(agentId, text);
    if (m) freshIds.add(m.id);
  };

  // Components get the connection that exists when they act (none yet, or
  // none any more: offline). The overloads are the Connection's own.
  const link = {
    request: ((f) => (conn ?? offlineConn).request(f as never)) as Connection["request"],
  };

  setUpdateHooks({
    saveDraft,
    streaming: () => liveText.size > 0,
  });

  const onLogout = async () => {
    try {
      await logout();
    } catch {
      // Offline: the session cookie is cleared server-side next time; still forget locally.
    }
    conn?.close();
    db?.close();
    await deleteLocalData();
    location.reload();
  };

  root.textContent = "";
  render(
    <ConnectionContext.Provider value={link}>
      <App
        agentId={agentId}
        onSend={onSend}
        onRetry={(m) => conn?.retry(m)}
        initialDraft={draft ?? ""}
        onDraft={onDraft}
        onLogout={onLogout}
      />
    </ConnectionContext.Provider>,
    root,
  );

  if (db) {
    const cache = db;
    setHeightStore({
      get: (k) => getMeta<Record<string, number>>(cache, k),
      set: (k, v) => setMeta(cache, k, v),
    });
    // First paint used the newest few; now bring in the rest of the cache so
    // scrolling back (and the scrollbar) doesn't depend on network paging.
    void loadRecent(cache, agentId, CACHED_MESSAGES).then((all) => prependHistory(agentId, all));
    void requestPersist();
    schedulePurge(db);
  }
  // Without IndexedDB too: the connection then keeps its cursor and outbox in
  // memory. A socket that never opens: down, or 401 without a session? Ask.
  // Back after a drop: a deploy may have happened meanwhile.
  conn = createConnection({
    url: wsURL(),
    db,
    onRejected: () => void fetchSession(),
    onReconnect: () => checkForUpdates("reconnect"),
  });

  // The server wants a login: stop reconnecting (the login form reloads the app).
  effect(() => {
    if (needsLogin.value) conn?.close();
  });

  // QA builds (?qa=1, or built with VITE_QA=1) record viewport, scroll and
  // frame metrics for /debug/metrics. A separate chunk, loaded after the
  // first render; window.__hermelien.startQA() starts it later on demand.
  if (import.meta.env.VITE_QA === "1" || new URLSearchParams(location.search).get("qa") === "1") {
    void startQA().catch(() => {});
  }

  // Service worker registration and update checks start after first paint.
  // `pnpm dev` never registers a worker.
  if (import.meta.env.PROD) {
    requestAnimationFrame(() => setTimeout(startUpdates, 0));
  }

  // Prompt cards are a separate chunk: fetch it while idle, before one is needed.
  const preloadCards = () => void loadCards().catch(() => {});
  if (typeof requestIdleCallback === "function") requestIdleCallback(preloadCards, { timeout: 5000 });
  else setTimeout(preloadCards, 2000);
}

void boot();
