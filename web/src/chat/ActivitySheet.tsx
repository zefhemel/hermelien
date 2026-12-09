// Activity: what the agent needs from you and what it is doing in the
// background. Three sections: "Needs you" (open prompts, answerable here),
// "Running" (live tasks, checklist turns included) and "Finished" (tasks that
// ended in the last 24 hours, newest first). Each prompt can jump to its card
// in the chat; each task opens its sheet. All of the chat shown; and under
// Running, the running tasks of the agent's other chats shown this run (the
// ones the server may hold open), under each chat's title, so they can
// still be stopped. Those come from the chats chunk, in once a chat was
// switched to.

import { useContext, useRef } from "preact/hooks";
import { isLiveTask } from "../model";
import { timeOf } from "../time";
import type { Prompt, Task } from "../protocol";
import { connection, currentChatKey, prompts, tasks } from "../store/chat";
import { answerPrompt } from "../sync/cardActions";
import { ConnectionContext } from "./ConnectionContext";
import { chatsModule } from "./lazyChats";
import { PromptCard } from "./PromptCard";
import { Sheet } from "./Sheet";
import { TaskCard } from "./TaskCard";

/** How long finished tasks stay listed. */
export const FINISHED_MS = 24 * 60 * 60 * 1000;

export interface ActivitySheetProps {
  agentId: string;
  onClose: () => void;
  onOpenTask: (t: Task) => void;
  /** Scrolls the chat to a prompt's card (and closes the sheet). */
  onJump: (promptId: string) => void;
}

export function ActivitySheet({ agentId, onClose, onOpenTask, onJump }: ActivitySheetProps) {
  const online = connection.value === "online";
  const conn = useContext(ConnectionContext);
  // A prompt answered here stays listed (collapsed) while the sheet is open,
  // so the answer shows where it was given.
  const seen = useRef(new Set<string>());
  const chat = currentChatKey(agentId);
  const allPrompts = prompts(chat).value;
  for (const p of allPrompts) if (p.state === "open") seen.current.add(p.id);
  const needsYou: Prompt[] = allPrompts.filter((p) => seen.current.has(p.id));

  const now = Date.now();
  const all = tasks(chat).value;
  const running = all.filter(isLiveTask);
  const finished = all
    .filter((t) => !isLiveTask(t) && now - timeOf(t.endedAt ?? t.startedAt) < FINISHED_MS)
    .sort((a, b) => timeOf(b.endedAt ?? b.startedAt) - timeOf(a.endedAt ?? a.startedAt));
  const Chats = chatsModule.value;
  const others = (Chats?.chatsShown(agentId) ?? [])
    .filter((k) => k !== chat)
    .map((k) => [k, tasks(k).value.filter(isLiveTask)] as const)
    .filter(([, list]) => list.length > 0);

  const taskList = (list: Task[]) => (
    <ul class="activity-items">
      {list.map((t) => (
        <li key={t.id}>
          <TaskCard task={t} onOpen={() => onOpenTask(t)} />
        </li>
      ))}
    </ul>
  );

  const empty = needsYou.length === 0 && running.length === 0 && others.length === 0 && finished.length === 0;
  return (
    <Sheet title="Activity" onClose={onClose} class="activity-sheet">
      {empty && <p class="sheet-note activity-empty">Nothing going on.</p>}
      {needsYou.length > 0 && (
        <section class="activity-section">
          <h3>Needs you</h3>
          <ul class="activity-items">
            {needsYou.map((p) => (
              <li key={p.id}>
                <PromptCard prompt={p} online={online} onAnswer={(a) => answerPrompt(conn, p, a)} />
                <button type="button" class="sheet-btn is-quiet activity-jump" onClick={() => onJump(p.id)}>
                  Jump to chat
                </button>
              </li>
            ))}
          </ul>
        </section>
      )}
      {(running.length > 0 || others.length > 0) && (
        <section class="activity-section">
          <h3>Running</h3>
          {running.length > 0 && taskList(running)}
          {others.map(([k, list]) => (
            <div key={k}>
              <p class="activity-chat">{Chats!.chatTitle(k)}</p>
              {taskList(list)}
            </div>
          ))}
        </section>
      )}
      {finished.length > 0 && (
        <section class="activity-section">
          <h3>Finished</h3>
          {taskList(finished)}
        </section>
      )}
    </Sheet>
  );
}
