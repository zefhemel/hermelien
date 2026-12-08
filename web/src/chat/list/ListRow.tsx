// One row of the message list: a message, the typing placeholder, or a prompt
// or task card. Cards (and report cards and notice rows, messages with a
// kind) load as their own chunk (lazyCards.ts); until it is in, a card shows
// its title only and a notice its words.

import type { ComponentChildren } from "preact";
import { useContext, useEffect } from "preact/hooks";
import type { Message, Task } from "../../protocol";
import { connection } from "../../store/chat";
import { answerPrompt } from "../../sync/actions";
import { ConnectionContext } from "../ConnectionContext";
import { cardModule, loadCards } from "../lazyCards";
import { Message as MessageView, Typing } from "../Message";
import { rowKey, type Item } from "../timeline";

type Cards = NonNullable<typeof cardModule.value>;

const noOpen = () => {};

/** A card row: the card once its chunk is in (loading it if needed), else `fallback`. */
function LazyCard({ id, card, fallback }: { id: string; card: (mod: Cards) => ComponentChildren; fallback: ComponentChildren }) {
  const mod = cardModule.value;
  // Retried when the connection comes back, not on every render.
  const online = !mod && connection.value === "online";
  useEffect(() => {
    if (!mod) void loadCards().catch(() => {});
  }, [mod, online]);
  return (
    <div class="row row-card" data-id={id}>
      {mod ? card(mod) : fallback}
    </div>
  );
}

export interface ListRowProps {
  m: Item;
  onRetry?: (msg: Message) => void;
  onOpenTask?: (t: Task) => void;
}

export function ListRow({ m, onRetry, onOpenTask }: ListRowProps) {
  const conn = useContext(ConnectionContext);
  switch (m.kind) {
    case "task": {
      const t = m.task;
      const open = onOpenTask ? () => onOpenTask(t) : noOpen;
      return (
        <LazyCard
          id={rowKey(m)}
          card={(mod) => <mod.TaskCard task={t} onOpen={open} />}
          fallback={
            <button type="button" class="task-card" onClick={open}>
              <span class="task-head">
                <span class="task-title">{t.title}</span>
              </span>
            </button>
          }
        />
      );
    }
    case "prompt": {
      const p = m.prompt;
      return (
        <LazyCard
          id={rowKey(m)}
          card={(mod) => (
            <mod.PromptCard prompt={p} online={connection.value === "online"} onAnswer={(a) => answerPrompt(conn, p, a)} />
          )}
          fallback={
            <div class="prompt-card">
              <p class="prompt-title">{p.title}</p>
            </div>
          }
        />
      );
    }
    case "typing":
      return (
        <div class="row row-agent" data-id={rowKey(m)}>
          <Typing agentId={m.agentId} />
        </div>
      );
    case "message": {
      const msg = m.msg;
      if (msg.kind) {
        const notice = msg.kind === "notice";
        return (
          <LazyCard
            id={msg.id}
            card={(mod) => (notice ? <mod.NoticeRow msg={msg} /> : <mod.ReportCard msg={msg} />)}
            fallback={<div class={notice ? "notice-row" : "prompt-card prompt-title report-card"}>{msg.title || msg.text}</div>}
          />
        );
      }
      return (
        <div class={`row row-${msg.role}`} data-id={msg.id}>
          <MessageView msg={msg} onRetry={onRetry} />
        </div>
      );
    }
  }
}
