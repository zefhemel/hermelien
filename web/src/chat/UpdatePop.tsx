// The server update once its pill (UpdateNotice.tsx) is tapped: the
// confirmation card, then "Updating…", or what went wrong. Part of the cards
// chunk (cards.ts), since it shows only after a tap.

import type { ServerUpdate } from "./UpdateNotice";

export function UpdatePop({ update }: { update: ServerUpdate }) {
  if (update.phase === "updating") {
    return (
      <div class="update-pill is-updating" role="status">
        Updating…
      </div>
    );
  }
  if (update.phase === "failed") {
    return (
      <div class="update-pop" role="alert">
        <p>{update.error}</p>
        <div class="update-actions">
          <button type="button" class="sheet-btn" onClick={update.cancel}>
            OK
          </button>
        </div>
      </div>
    );
  }
  return (
    <div class="update-pop" role="dialog" aria-label="Update Hermelien">
      <p>
        Update Hermelien to <code>{update.info?.latest?.version}</code>? It restarts, which takes a few seconds.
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
