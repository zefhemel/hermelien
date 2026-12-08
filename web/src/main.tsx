import { render } from "preact";
import { ChatView } from "./chat/ChatView";
import { setHeightStore } from "./chat/heightCache";
import { installViewport } from "./chat/viewport";
import { hydrate, liveText, prependHistory, replaceAgents } from "./store/chat";
import { getAgents, getMeta, loadRecent, openDB, requestPersist, schedulePurge, setMeta, type DB } from "./store/db";
import { CACHED_MESSAGES, connect, type Connection } from "./sync/connection";
import { consumeRestoredDraft, importWithRecovery, setUpdateHooks, startUpdates } from "./update";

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

// Boot order: IndexedDB → cached messages → first render → network. The first
// render never waits on the network.
async function boot(): Promise<void> {
  const root = document.getElementById("app")!;
  installViewport(root);

  let db: DB | null = null;
  let agentId = DEFAULT_AGENT;
  let draft = consumeRestoredDraft();
  try {
    db = await openDB();
    agentId = (await getMeta<string>(db, "lastAgent")) ?? DEFAULT_AGENT;
    const [recent, cachedAgents, savedDraft] = await Promise.all([
      loadRecent(db, agentId),
      getAgents(db),
      draft === null ? getMeta<string>(db, draftKey(agentId)) : Promise.resolve(undefined),
    ]);
    replaceAgents(cachedAgents);
    hydrate(agentId, recent);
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
    conn?.send(agentId, text);
  };

  setUpdateHooks({
    saveDraft,
    streaming: () => liveText.size > 0,
  });

  root.textContent = "";
  render(
    <ChatView
      agentId={agentId}
      onSend={onSend}
      onRetry={(m) => conn?.retry(m)}
      initialDraft={draft ?? ""}
      onDraft={onDraft}
    />,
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
    conn = connect({ url: wsURL(), db });
    void requestPersist();
    schedulePurge(db);
  }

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
}

void boot();
