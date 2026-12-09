// Server updates (internal/update): a small glass pill under the bot's name
// when a newer Hermelien build is out. Tapping it asks to confirm, then the
// server installs it and restarts; the pill says "Updating…" until the app
// has reconnected to the new version. (The new web app then arrives through
// the service worker's usual update flow, see src/update.ts.)
//
// The version is asked for on launch (once this chunk is in: ChatView loads it
// right after the first paint), when the app comes back to the foreground (at
// most once a minute), every hour, and on every reconnect.

import { useEffect, useRef, useState } from "preact/hooks";
import type { ConnectionState } from "../store/chat";
import { fetchVersion, startUpgrade, type VersionInfo } from "../serverVersion";
import { cardModule, loadCards } from "./lazyCards";

export type UpdatePhase = "idle" | "confirm" | "updating" | "failed";

export interface ServerUpdate {
  info: VersionInfo | null;
  phase: UpdatePhase;
  error: string;
  /** Tap on the pill. */
  ask(): void;
  cancel(): void;
  confirm(): void;
}

export interface UpdateApi {
  fetchVersion: typeof fetchVersion;
  startUpgrade: typeof startUpgrade;
}

const DEFAULT_API: UpdateApi = { fetchVersion, startUpgrade };
export const POLL_MS = 60 * 60_000;
const VISIBLE_THROTTLE_MS = 60_000;
/** Give up on "Updating…" after this long without the new version. */
export const UPDATE_TIMEOUT_MS = 2 * 60_000;

export function useServerUpdate(connection: ConnectionState, api: UpdateApi = DEFAULT_API): ServerUpdate {
  const [info, setInfo] = useState<VersionInfo | null>(null);
  const [phase, setPhase] = useState<UpdatePhase>("idle");
  const [error, setError] = useState("");
  const target = useRef<string | null>(null);
  const lastFetch = useRef(-Infinity);
  const live = useRef(true);

  const refresh = async () => {
    lastFetch.current = Date.now();
    const v = await api.fetchVersion();
    if (!live.current || !v) return;
    setInfo(v);
    if (target.current && v.version === target.current) {
      target.current = null;
      setPhase("idle");
    }
  };

  useEffect(() => {
    live.current = true;
    void refresh();
    const timer = setInterval(() => void refresh(), POLL_MS);
    const onVisible = () => {
      if (document.visibilityState === "visible" && Date.now() - lastFetch.current > VISIBLE_THROTTLE_MS) void refresh();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      live.current = false;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, []);

  // Reconnected: maybe to a restarted server.
  const prev = useRef(connection);
  useEffect(() => {
    if (connection === "online" && prev.current !== "online") void refresh();
    prev.current = connection;
  }, [connection]);

  useEffect(() => {
    if (phase !== "updating") return;
    const t = setTimeout(() => {
      target.current = null;
      setError("The update didn't finish. Check Hermelien's logs on the server.");
      setPhase("failed");
    }, UPDATE_TIMEOUT_MS);
    return () => clearTimeout(t);
  }, [phase]);

  return {
    info,
    phase,
    error,
    ask: () => {
      setError("");
      setPhase("confirm");
    },
    cancel: () => setPhase("idle"),
    confirm: () => {
      setPhase("updating");
      api.startUpgrade().then(
        (version) => {
          target.current = version;
        },
        (err: Error) => {
          setError(err.message || "The update failed.");
          setPhase("failed");
        },
      );
    },
  };
}

export interface UpdateNoticeProps {
  update: ServerUpdate;
  connection: ConnectionState;
}

/**
 * The pill. Once tapped, the confirmation, "Updating…" and any failure are
 * UpdatePop's, in the cards chunk (loaded when needed; nothing shows until it
 * is in). Renders nothing when there's no update.
 */
export function UpdateNotice({ update, connection }: UpdateNoticeProps) {
  const { info, phase } = update;
  const offer = !!info?.updateAvailable && !!info.latest && connection === "online";
  const pop = phase !== "idle" && (phase !== "confirm" || offer);
  const mod = cardModule.value;
  useEffect(() => {
    if (pop && !mod) void loadCards().catch(() => {});
  }, [pop, mod]);
  if (pop) return mod && <mod.UpdatePop update={update} />;
  if (!offer) return null;
  return (
    <button type="button" class="update-pill" onClick={update.ask}>
      Update available
    </button>
  );
}

export interface ServerUpdateProps {
  connection: ConnectionState;
  api?: UpdateApi;
  /** Whether "Updating…" shows (the header hides its connection word meanwhile). */
  onUpdating(updating: boolean): void;
}

/** What ChatView mounts once this chunk is in: the version checks and the pill. */
export function ServerUpdate({ connection, api, onUpdating }: ServerUpdateProps) {
  const update = useServerUpdate(connection, api);
  const updating = update.phase === "updating";
  useEffect(() => onUpdating(updating), [updating]);
  return <UpdateNotice update={update} connection={connection} />;
}
