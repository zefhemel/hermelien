import { render } from "preact";
import { useState } from "preact/hooks";
import { consumeRestoredDraft, startUpdates } from "./update";

window.__hermelien = { build: __BUILD_ID__ };

// App shell. Mirrors the static skeleton in index.html so the first render
// replaces it without a layout shift. The chat list, composer behaviour and
// sync are filled in by later tasks.
function App() {
  const [draft, setDraft] = useState(() => consumeRestoredDraft() ?? "");
  return (
    <>
      <header class="header">
        <div class="avatar" aria-hidden="true">
          H
        </div>
        <div class="header-text">
          <h1 class="title">Hermes</h1>
          <div class="status" aria-live="polite"></div>
        </div>
      </header>
      <main class="list" aria-label="Conversation"></main>
      <form class="composer" data-composer onSubmit={(e) => e.preventDefault()}>
        <textarea
          rows={1}
          placeholder="Message"
          aria-label="Message"
          enterkeyhint="send"
          value={draft}
          onInput={(e) => setDraft(e.currentTarget.value)}
        />
        <button class="send" type="submit" aria-label="Send" disabled={draft.trim() === ""}>
          <svg width="18" height="18" viewBox="0 0 24 24" aria-hidden="true">
            <path fill="currentColor" d="M12 4l7 7-1.4 1.4L13 7.8V20h-2V7.8l-4.6 4.6L5 11z" />
          </svg>
        </button>
      </form>
    </>
  );
}

const root = document.getElementById("app")!;
root.textContent = "";
render(<App />, root);

// Service worker registration and update checks start after first paint.
// `pnpm dev` never registers a worker.
if (import.meta.env.PROD) {
  requestAnimationFrame(() => setTimeout(startUpdates, 0));
}
