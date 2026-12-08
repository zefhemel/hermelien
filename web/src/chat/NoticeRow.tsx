// A one-line machine notice (a message of kind "notice"), such as "Background
// task finished": centred, small and muted between two hairlines. The server
// writes the words. Part of the cards chunk (cards.ts).

import type { Message } from "../protocol";

export function NoticeRow({ msg }: { msg: Message }) {
  return (
    <div class="notice-row" role="note">
      <span class="notice-text">{msg.text}</span>
    </div>
  );
}
