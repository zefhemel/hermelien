// Server updates (internal/update): a small glass pill under the bot's name
// when a newer Hermelien build is out. Tapping it asks to confirm, then the
// server installs it and restarts; the pill says "Updating…" until the app
// has reconnected to the new version. (The new web app then arrives through
// the service worker's usual update flow, see src/update.ts.)
//
// The version is asked for on launch, when the app comes back to the
// foreground (at most once a minute), every hour, and on every reconnect.

import { useEffect, useRef, useState } from "preact/hooks";
import type { ConnectionState } from "../store/chat";
import { fetchVersion, startUpgrade, type VersionInfo } from "../server";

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

/** The pill and its confirmation; renders nothing when there's no update. */
export function UpdateNotice({ update, connection }: UpdateNoticeProps) {
  const { info, phase, error } = update;
  if (phase === "updating") {
    return (
      <div class="update-pill is-updating" role="status">
        Updating…
      </div>
    );
  }
  if (phase === "failed") {
    return (
      <div class="update-pop" role="alert">
        <p>{error}</p>
        <div class="update-actions">
          <button type="button" class="sheet-btn" onClick={update.cancel}>
            OK
          </button>
        </div>
      </div>
    );
  }
  if (!info?.updateAvailable || !info.latest || connection !== "online") return null;
  if (phase === "confirm") {
    return (
      <div class="update-pop" role="dialog" aria-label="Update Hermelien">
        <p>
          Update Hermelien to <code>{info.latest.version}</code>? It restarts, which takes a few seconds.
        </p>
        <div class="update-actions">
          <button type="button" class="sheet-btn" onClick={update.cancel}>
            Not now
          </button>
          <button type="button" class="sheet-btn is-primary" onClick={update.confirm}>
            Update
          </button>
        </div>
      </div>
    );
  }
  return (
    <button type="button" class="update-pill" onClick={update.ask}>
      Update available
    </button>
  );
}
