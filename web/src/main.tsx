import { effect } from "@preact/signals";
import { render } from "preact";
import { AVATAR_CACHE } from "./avatarCache";
import { ChatView, type ChatViewProps } from "./chat/ChatView";
import { loadCards } from "./chat/lazyCards";
import { loadChats, menuAtLaunch } from "./chat/lazyChats";
import { ConnectionContext } from "./chat/ConnectionContext";
import { draftSaver, drafts } from "./chat/drafts";
import { freshIds } from "./chat/fresh";
import { LOOK_KEY } from "./chat/look";
import { setHeightStore } from "./chat/heightCache";
import { installViewport } from "./chat/viewport";
import {
  currentAgent,
  currentChatKey,
  hydrate,
  hydratePrompts,
  hydrateTasks,
  menuOpen,
  mergeMessages,
  replaceAgents,
} from "./store/chat";
import { fetchSession, logout, needsLogin, session } from "./server";
import {
  deleteDB,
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
import { lazy } from "./lazy";
import { checkForUpdates, consumeRestoredDraft, importWithRecovery, startUpdates } from "./update";

window.__hermelien = { build: __BUILD_ID__ };

const DEFAULT_AGENT = "default";
/** A chat's draft (by chat key: the Bot Chat's is `draft:<agentId>`). */
const draftKey = (chat: string) => `draft:${chat}` as const;

function wsURL(): string {
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${location.host}/ws`;
}

// The login form is its own chunk: most servers have no login.
const [loginModule, loadLogin] = lazy(() => import("./LoginView"));
effect(() => {
  if (needsLogin.value) void loadLogin();
});

/** The chat of the current agent, or the login form while the server wants a login. */
function App(props: Omit<ChatViewProps, "agentId">) {
  if (needsLogin.value) {
    const LoginView = loginModule.value?.LoginView;
    return LoginView ? <LoginView onLoggedIn={() => location.reload()} /> : null;
  }
  const a = currentAgent.value;
  return (
    <ChatView
      {...props}
      agentId={a}
      onLogout={session.value?.auth ? props.onLogout : undefined}
    />
  );
}

/** Forgets this device's copy of the chat (on logout). */
async function deleteLocalData(): Promise<void> {
  await deleteDB();
  try {
    await caches.delete(AVATAR_CACHE);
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

  // Before the first render, so the sidebar's slot paints with the chat.
  menuOpen.value = menuAtLaunch();
  let db: DB | null = null;
  let agentId = DEFAULT_AGENT;
  let draft = consumeRestoredDraft();
  try {
    db = await openDB();
    agentId = (await getMeta(db, "lastAgent")) ?? DEFAULT_AGENT;
    const [recent, cachedAgents, cachedPrompts, cachedTasks, savedDraft] = await Promise.all([
      loadRecent(db, agentId),
      getAgents(db),
      loadPrompts(db, agentId),
      loadTasks(db, agentId),
      draft === null ? getMeta(db, draftKey(agentId)) : Promise.resolve(undefined),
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

  // From here on the agent shown can change (the menu: chats/switch.ts).
  currentAgent.value = agentId;
  drafts.set(agentId, draft ?? "");
  let conn: Connection | null = null;
  const saveDraft = (a: string, text: string) => (db ? setMeta(db, draftKey(a), text) : undefined);
  const onDraft = draftSaver(saveDraft);
  const onSend = (text: string) => {
    // The composer then empties, which saves "" again a moment later.
    const chat = currentChatKey(currentAgent.peek());
    void saveDraft(chat, "");
    const m = conn?.send(chat, text);
    if (m) freshIds.add(m.id);
  };

  // Components get the connection that exists when they act (none yet, or
  // none any more: offline). The overloads are the Connection's own.
  const link = {
    request: ((f) => (conn ?? offlineConn).request(f as never)) as Connection["request"],
  };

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
        onSend={onSend}
        onRetry={(m) => conn?.retry(m)}
        onDraft={onDraft}
        onLogout={onLogout}
      />
    </ConnectionContext.Provider>,
    root,
  );
  // Opened from a link (push/link.ts, in the cards chunk) to a card or a
  // chat: the cards chunk is needed at once, and for a chat the chats chunk.
  if (/[?&](open|session)=/.test(location.search)) void loadCards();
  if (/[?&]session=/.test(location.search)) void loadChats();

  if (db) {
    const cache = db;
    setHeightStore({
      get: (k) => getMeta(cache, k),
      set: (k, v) => setMeta(cache, k, v),
    });
    // First paint used the newest few; now bring in the rest of the cache so
    // scrolling back (and the scrollbar) doesn't depend on network paging.
    void loadRecent(cache, agentId, CACHED_MESSAGES).then((all) => mergeMessages(agentId, all));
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

  // QA builds (built with VITE_QA=1) opened with ?qa=1 record viewport,
  // scroll and frame metrics for /debug/metrics. A separate chunk, loaded
  // after the first render; other builds leave it out altogether. Through
  // importWithRecovery: a chunk missing after a deploy reloads onto the new build.
  if (import.meta.env.VITE_QA === "1" && new URLSearchParams(location.search).get("qa") === "1") {
    void importWithRecovery(() => import("./qa/metrics")).then(
      ({ startQA }) =>
        void startQA({
          endpoint: "/debug/metrics",
          driver: "/debug/scenario",
          badge: true,
          scenario: () => new URLSearchParams(location.search).get("scenario") ?? "default",
        }),
      () => {},
    );
  }

  // Service worker registration and update checks start after first paint.
  // `pnpm dev` never registers a worker.
  if (import.meta.env.PROD) {
    requestAnimationFrame(() => setTimeout(() => startUpdates({ saveDraft: (t) => saveDraft(currentAgent.peek(), t) }), 0));
  }

  // Prompt cards are a separate chunk: fetch it while idle, before one is needed.
  const preloadCards = () => void loadCards();
  if (typeof requestIdleCallback === "function") requestIdleCallback(preloadCards, { timeout: 5000 });
  else setTimeout(preloadCards, 2000);
}

void boot();
