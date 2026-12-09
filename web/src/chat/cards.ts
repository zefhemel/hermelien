// The cards chunk (loaded through lazyCards.ts): prompt and task cards, the
// sheets that go with them, report cards and notice rows, the bot sheet, what
// sits above the composer (the notifications offer, the up next tray), the
// server update's confirmation, ref chips (refs.ts) and the actions the cards
// take (sync/cardActions.ts), kept out of the first-screen
// budget. Their styles come with them (cards.css, then sheets.css: the order
// they had in index.html).

import "./cards.css";
import "./sheets.css";

export { PromptCard } from "./PromptCard";
export { TaskCard } from "./TaskCard";
export { ReportCard } from "./ReportCard";
export { NoticeRow } from "./NoticeRow";
export { OpenTask } from "./TaskSheet";
export { ActivitySheet } from "./ActivitySheet";
export { BotSheet } from "./BotSheet";
export { UpNextTray } from "./UpNextTray";
export { UpdatePop } from "./UpdatePop";
export { answerPrompt } from "../sync/cardActions";
export { renderRich, richRenderer } from "./refs";
export { RefText } from "./RefText";
export { ComposerTop } from "./ComposerTop";

// Taps on @session chips open their chat.
import { installChipClicks } from "./chipClicks";
installChipClicks();

// Push (src/push): follows notification links and keeps this device's
// subscription current once loaded.
import "../push";
