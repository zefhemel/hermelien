// The offer to turn on notifications: one short row above the composer, shown
// at a moment that needs the owner (offer.ts), never at launch: what is open
// when it mounts doesn't count. "Enable notifications" asks the browser (from
// the click itself); "Not now" hides it for good (the bot sheet's row stays).

import { useEffect, useRef, useState } from "preact/hooks";
import { currentChatKey, prompts, tasks } from "../store/chat";
import { enablePush, pushState } from "./client";
import { dismissOffer, isMoment, momentIds, offerDismissed, pushOnServer, shouldOffer } from "./offer";

export function PushBanner({ agentId, agentName }: { agentId: string; agentName: string }) {
  const chat = currentChatKey(agentId);
  const now = momentIds(prompts(chat).value, tasks(chat).value);
  // Every id seen so far: each one is a moment once, and only while visible.
  const seen = useRef<ReadonlySet<string> | null>(null);
  seen.current ??= now;
  const [shown, setShown] = useState(false);
  const [serverOn, setServerOn] = useState(false);
  const support = pushState.value;

  useEffect(() => {
    let live = true;
    if (support === "default" && !offerDismissed()) void pushOnServer().then((on) => live && setServerOn(on));
    return () => {
      live = false;
    };
  }, []);

  const key = [...now].sort().join(" ");
  useEffect(() => {
    const before = seen.current!;
    const moment = isMoment(before, now);
    if (!moment) return;
    seen.current = new Set([...before, ...now]);
    const visible = document.visibilityState !== "hidden";
    if (shouldOffer({ support, dismissed: offerDismissed(), moment, visible, serverOn })) setShown(true);
  }, [key]);

  if (!shown || support !== "default") return null;

  const enable = () => {
    void enablePush().catch(() => {}); // the bot sheet's row shows how it went
    setShown(false);
  };
  const notNow = () => {
    dismissOffer();
    setShown(false);
  };
  // Tapping these keeps the keyboard up, as the send button does.
  const keepFocus = (e: MouseEvent) => e.preventDefault();

  return (
    <section class="push-offer" aria-label="Notifications">
      <p class="push-offer-text">Get a notification when {agentName} needs you?</p>
      <div class="push-offer-actions">
        <button type="button" class="sheet-btn is-quiet" onMouseDown={keepFocus} onClick={notNow}>
          Not now
        </button>
        <button type="button" class="sheet-btn is-primary" onMouseDown={keepFocus} onClick={enable}>
          Enable notifications
        </button>
      </div>
    </section>
  );
}
