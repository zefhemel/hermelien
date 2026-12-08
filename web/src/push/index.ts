// Push in the app (loaded with the cards chunk, once): follow notification
// links, keep this device's subscription current, and clear shown
// notifications whenever the app is in front.

import { clearShownNotifications, resyncPush } from "./client";
import { installLinks } from "./link";

installLinks();
void resyncPush();

const clearIfVisible = () => {
  if (document.visibilityState === "visible") void clearShownNotifications();
};
clearIfVisible();
document.addEventListener("visibilitychange", clearIfVisible);
