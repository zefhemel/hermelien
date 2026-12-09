// A one-line machine notice (a message of kind "notice"), such as "Background
// task finished": centred, small and muted between two hairlines. The server
// writes the words. When the notice names a task the store has, the words open
// that task's card. Part of the cards chunk (cards.ts).

import type { Message } from "../protocol";
import { keyOf } from "../model";
import { tasks } from "../store/chat";

export function NoticeRow({ msg, onOpenTask }: { msg: Message; onOpenTask?: (taskId: string) => void }) {
  const id = msg.taskId;
  const known = !!id && !!onOpenTask && tasks(keyOf(msg)).value.some((t) => t.id === id);
  return (
    <div class="notice-row" role="note">
      {known ? (
        <button type="button" class="notice-link" onClick={() => onOpenTask(id)}>
          <span class="notice-text">{msg.text}</span>
        </button>
      ) : (
        <span class="notice-text">{msg.text}</span>
      )}
    </div>
  );
}
