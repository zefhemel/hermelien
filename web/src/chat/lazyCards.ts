// Cards (prompts, tasks), their sheets and the up next tray load as their own
// chunk (cards.ts), with their CSS, so they stay out of the first-screen
// budget: preloaded once the app is idle, or as soon as a card is in the chat
// or a message waits. Until then a card shows its title only.

import { lazy } from "../lazy";

export const [cardModule, loadCards] = lazy(() => import("./cards"));
