// The bot sheet's "Notifications" row: a switch for push on this device. On
// iOS in Safari it asks for the Home Screen app instead; blocked in the
// browser, the switch is off and disabled. Hidden where push can't work or
// the server doesn't send it.

import { useEffect, useState } from "preact/hooks";
import { useAction } from "../chat/useAction";
import { disablePush, enablePush, isPushOff, pushState } from "./client";
import { pushOnServer } from "./offer";

export function NotificationsRow() {
  const support = pushState.value;
  const [serverOn, setServerOn] = useState(false);
  const [off, setOff] = useState(isPushOff);
  const { pending, error, run } = useAction();

  useEffect(() => {
    let live = true;
    if (support !== "unsupported") void pushOnServer().then((on) => live && setServerOn(on));
    return () => {
      live = false;
    };
  }, [support === "unsupported"]);

  if (support === "unsupported" || !serverOn) return null;

  const on = support === "granted" && !off;
  const flip = () => {
    if (on) {
      setOff(true);
      void run("off", () => disablePush(), "Couldn't turn off notifications");
    } else {
      void run("on", () => enablePush().then(() => setOff(isPushOff())), "Couldn't turn on notifications");
    }
  };

  return (
    <div class="field push-row">
      <div class="push-row-line">
        <span class="field-label" id="push-row-label">
          Notifications
        </span>
        {support !== "needs-install" && (
          <button
            type="button"
            role="switch"
            class="push-switch"
            aria-checked={on}
            aria-labelledby="push-row-label"
            disabled={support === "denied" || pending !== null}
            onClick={flip}
          />
        )}
      </div>
      {support === "needs-install" && <span class="field-hint">Add Hermelien to your Home Screen to get notifications.</span>}
      {support === "denied" && <span class="field-hint">Blocked in your browser's settings.</span>}
      {error && (
        <p class="sheet-error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}
