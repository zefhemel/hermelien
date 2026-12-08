// One chat bubble. Agent text is markdown (see markdown.ts); user text is shown
// as typed. While a reply streams, the bubble subscribes to its own `liveText`
// signal and re-renders at most once per animation frame, however fast deltas
// arrive, and nothing else in the list re-renders.

import { effect, type Signal } from "@preact/signals";
import { useEffect, useMemo, useState } from "preact/hooks";
import type { Message as ChatMessage } from "../protocol";
import { liveText } from "../store/chat";
import { renderMarkdown } from "./markdown";

export interface MessageProps {
  msg: ChatMessage;
  /** Called from a failed user message's "Tap to retry" button. */
  onRetry?: (msg: ChatMessage) => void;
}

/**
 * The text to show: the live signal while streaming (sampled once per frame),
 * else the journaled text. Reads the signal with peek() during render so the
 * component itself is not subscribed to every delta.
 */
function useFrameText(msg: ChatMessage): string {
  const live: Signal<string> | undefined = msg.state === "streaming" ? liveText.get(msg.id) : undefined;
  const [frameText, setFrameText] = useState<string | null>(null);

  useEffect(() => {
    if (!live) return;
    let raf = 0;
    let first = true;
    const dispose = effect(() => {
      void live.value; // subscribe
      if (first) {
        first = false; // the render already shows the current value
        return;
      }
      if (raf) return;
      raf = requestAnimationFrame(() => {
        raf = 0;
        setFrameText(live.peek());
      });
    });
    return () => {
      dispose();
      if (raf) cancelAnimationFrame(raf);
      setFrameText(null);
    };
  }, [live]);

  if (!live) return msg.text;
  return frameText ?? live.peek() ?? msg.text;
}

export function Message({ msg, onRetry }: MessageProps) {
  const text = useFrameText(msg);
  const isAgent = msg.role === "agent";
  const html = useMemo(() => (isAgent ? renderMarkdown(text) : ""), [isAgent, text]);
  const failed = msg.state === "failed";
  const cls = `bubble bubble-${msg.role} is-${msg.state}`;

  return (
    <div class={`msg msg-${msg.role}`}>
      {isAgent ? (
        <div class={`${cls} md`} dangerouslySetInnerHTML={{ __html: html }} />
      ) : (
        <div class={cls}>{text}</div>
      )}
      {failed &&
        (isAgent ? (
          <div class="msg-failed" role="status">
            This reply didn't finish.
          </div>
        ) : (
          <div class="msg-failed" role="status">
            Not sent.
            {onRetry && msg.clientId && (
              <button type="button" class="retry" onClick={() => onRetry(msg)}>
                Tap to retry
              </button>
            )}
          </div>
        ))}
    </div>
  );
}
