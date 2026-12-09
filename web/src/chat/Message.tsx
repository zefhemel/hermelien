// One chat bubble. Agent text is markdown (see markdown.ts); user text is shown
// as typed. While a reply streams, the bubble subscribes to its own `liveText`
// signal and reveals the text at a smoothed pace (reveal.ts), re-rendering at
// most once per animation frame; nothing else in the list re-renders. A
// streaming reply with no text yet (or only the start of a silence marker)
// shows typing dots. What the agent is doing (a tool call) shows on a quiet
// line under a reply in progress, and folds into a tappable summary above the
// reply once it is done (activity.ts). Text with
// a ref (@session:, @url:, @file: …) shows its refs as chips once the cards
// chunk is in (refs.ts, RefText.tsx), loading it if needed.

import { effect } from "@preact/signals";
import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { currentStep, keyOf, reducedMotion } from "../model";
import type { Message as ChatMessage, Step } from "../protocol";
import { activitySummary, formatDuration, stepDetail, stepLabel } from "./activity";
import { connection, liveText, status } from "../store/chat";
import { freshIds } from "./fresh";
import { cardModule, loadCards } from "./lazyCards";
import { renderMarkdown, splitBlocks } from "./markdown";
import { revealStep } from "./reveal";

/** Text that may hold a ref; only such text loads the cards chunk for chips. */
export const REF_HINT = /@(?:session|url|file|folder|line|image):/;

/**
 * Whether a streaming reply's text so far could still be only a silence
 * marker (NO_REPLY, [SILENT] …), which the server turns into a silent reply
 * at the end: typing dots show instead, so the marker never flashes. "" too.
 */
function quiet(text: string): boolean {
  const t = text.trim().replace(/^\[\s*|\s*]$/g, "").toUpperCase();
  return ["NO_REPLY", "NO REPLY", "SILENT"].some((m) => m.startsWith(t));
}

export interface MessageProps {
  msg: ChatMessage;
  /** Called from a failed user message's "Tap to retry" button. */
  onRetry?: (msg: ChatMessage) => void;
}

/** The full text received so far: the live signal while streaming, else the journaled text. */
function received(msg: ChatMessage): string {
  if (msg.state === "streaming") {
    const live = liveText.get(msg.id)?.peek();
    if (live !== undefined && live.length >= msg.text.length) return live;
  }
  return msg.text;
}

/**
 * The text to show. A message that was streaming while mounted reveals at a
 * paced rate and keeps revealing after it completes, so the end of a reply
 * never jumps in at once. History (never seen streaming) shows in full.
 */
function useRevealedText(msg: ChatMessage): string {
  const msgRef = useRef(msg);
  msgRef.current = msg;
  // Mounted with text already there (reopened mid-reply): show it, then pace the rest.
  const shown = useRef(received(msg).length);
  const animating = useRef(msg.state === "streaming");
  if (msg.state === "streaming") animating.current = true;
  const [, setFrame] = useState(0);
  const raf = useRef(0);
  const last = useRef(0);

  useEffect(() => {
    if (!animating.current) return;
    const tick = (now: number) => {
      raf.current = 0;
      const m = msgRef.current;
      const target = received(m);
      const dt = last.current ? now - last.current : 1000 / 60;
      last.current = now;
      const next = reducedMotion() ? target.length : revealStep(shown.current, target, dt);
      const changed = next !== shown.current;
      shown.current = next;
      const done = next >= target.length && m.state !== "streaming";
      if (done) animating.current = false;
      if (changed || done) setFrame((f) => f + 1);
      if (!done && next < target.length) raf.current = requestAnimationFrame(tick);
      else last.current = 0;
    };
    const kick = () => {
      if (!raf.current) raf.current = requestAnimationFrame(tick);
    };
    // New deltas restart the loop when it went idle (a stall).
    const live = liveText.get(msg.id);
    const dispose = live
      ? effect(() => {
          void live.value;
          kick();
        })
      : undefined;
    kick();
    return () => {
      dispose?.();
      if (raf.current) cancelAnimationFrame(raf.current);
      raf.current = 0;
    };
  }, [msg.id, msg.state, msg.text]);

  if (!animating.current) return msg.text;
  return received(msg).slice(0, shown.current);
}

/** Replies whose activity list is open; kept here so it survives rows unmounting while scrolled away. */
const expanded = new Set<string>();

/** A step's detail when it is words (a question, a goal); commands and paths are never shown. */
function StepDetail({ step }: { step: Step }) {
  const text = stepDetail(step);
  return text ? <span class="activity-detail is-text">{text}</span> : null;
}

function ActivityLine({ step }: { step: Step }) {
  return (
    <div class={`activity-line is-${step.state}`} role="status" aria-live="polite">
      <span class="activity-dot" aria-hidden="true" />
      <span class="activity-label">{stepLabel(step)}</span>
      <StepDetail step={step} />
    </div>
  );
}

function ActivitySummary({ id, steps }: { id: string; steps: Step[] }) {
  const [open, setOpen] = useState(() => expanded.has(id));
  const toggle = () => {
    if (open) expanded.delete(id);
    else expanded.add(id);
    setOpen(!open);
  };
  const total = formatDuration(steps.reduce((sum, s) => sum + (s.durationMs ?? 0), 0));
  return (
    <div class={`activity${open ? " is-open" : ""}`}>
      <button type="button" class="activity-chip" aria-expanded={open} onClick={toggle}>
        <span>{activitySummary(steps)}</span>
        {total && <span class="activity-time">{total}</span>}
        <span class="activity-chev" aria-hidden="true" />
      </button>
      {open && (
        <ol class="activity-list">
          {steps.map((s) => (
            <li key={s.id} class={`is-${s.state}`}>
              <span class="activity-label">{stepLabel(s)}</span>
              <StepDetail step={s} />
              {formatDuration(s.durationMs) && <span class="activity-time">{formatDuration(s.durationMs)}</span>}
            </li>
          ))}
        </ol>
      )}
    </div>
  );
}

/** Generic statuses, which the dots already say; anything else is Hermes's own thinking line. */
const GENERIC_STATUS = new Set(["", "Thinking…", "Typing…"]);

/** Hermes's playful thinking line ("(⌐■_■) cogitating…") in a chat (by chat key), or "". */
export function thinkingLine(chat: string): string {
  const s = status.value.get(chat) ?? "";
  return GENERIC_STATUS.has(s) ? "" : s;
}

function Thinking({ line }: { line: string }) {
  // Keyed by the line, so each new line fades in.
  return (
    <div class="bubble bubble-agent thinking" role="status">
      <span key={line}>{line}</span>
    </div>
  );
}

function TypingDots() {
  return (
    <div class="bubble bubble-agent typing" role="status" aria-label="Typing">
      <span />
      <span />
      <span />
    </div>
  );
}

/** The placeholder shown while waiting for a reply to start. It animates in. */
export function Typing({ chat }: { chat: string }) {
  const line = thinkingLine(chat);
  return <div class="msg msg-agent appear">{line ? <Thinking line={line} /> : <TypingDots />}</div>;
}

/**
 * Renders a reply chunk by chunk (splitBlocks), reusing the HTML of chunks
 * that did not change: a growing reply re-parses only its end.
 */
function renderBlocks(text: string, cache: Map<string, string>, render: (md: string) => string): string[] {
  const next = new Map<string, string>();
  const out = splitBlocks(text).map((b) => {
    const html = cache.get(b) ?? next.get(b) ?? render(b);
    next.set(b, html);
    return html;
  });
  cache.clear();
  for (const [k, v] of next) cache.set(k, v);
  return out;
}

export function Message({ msg, onRetry }: MessageProps) {
  const text = useRevealedText(msg);
  const isAgent = msg.role === "agent";
  // Chips need the cards chunk: only text with a ref reads (and loads) it.
  const hasRefs = REF_HINT.test(text);
  const mod = hasRefs ? cardModule.value : null;
  const retry = hasRefs && !mod && connection.value === "online";
  useEffect(() => {
    if (hasRefs && !mod) void loadCards().catch(() => {});
  }, [hasRefs, mod, retry]);
  // A new function when a session title arrives, so the reply renders again.
  const render = mod ? mod.richRenderer(msg.agentId) : renderMarkdown;
  // A reply seen streaming renders as separate chunks, each its own element,
  // so every frame touches only the chunk that grew, not the whole bubble
  // (Review Focus 4: a 20k-character reply). History renders in one piece.
  const streamedHere = useRef(false);
  if (msg.state === "streaming") streamedHere.current = true;
  const blockCache = useMemo(() => new Map<string, string>(), [render]);
  const blocks = useMemo(
    () => (isAgent && streamedHere.current ? renderBlocks(text, blockCache, render) : null),
    [isAgent, text, streamedHere.current, blockCache],
  );
  const html = useMemo(() => (isAgent && !blocks ? render(text) : ""), [isAgent, text, blocks, render]);
  const failed = msg.state === "failed";
  // Animate in once: messages sent from this device.
  const [appear] = useState(() => freshIds.has(msg.id) || (!!msg.clientId && freshIds.has(msg.clientId)));
  useEffect(() => {
    if (!appear) return;
    freshIds.delete(msg.id);
    if (msg.clientId) freshIds.delete(msg.clientId);
  }, []);
  const cls = `bubble bubble-${msg.role} is-${msg.state}`;
  const streaming = isAgent && msg.state === "streaming";
  const noText = streaming && quiet(text);
  const step = streaming ? currentStep(msg.activity, !noText) : undefined;

  if (noText) {
    const line = thinkingLine(keyOf(msg));
    return (
      <div class={`msg msg-agent${appear ? " appear" : ""}`}>
        {line ? <Thinking line={line} /> : <TypingDots />}
        {step && <ActivityLine step={step} />}
      </div>
    );
  }

  return (
    <div class={`msg msg-${msg.role}${appear ? " appear" : ""}`}>
      {/* Shown as soon as the reply's text starts (not at the end), so finishing never shifts the text. */}
      {isAgent && msg.activity && msg.activity.length > 0 && (
        <ActivitySummary id={msg.id} steps={msg.activity} />
      )}
      {isAgent && blocks ? (
        <div class={`${cls} md`}>
          {blocks.map((h, i) => (
            <div key={i} class="md-block" dangerouslySetInnerHTML={{ __html: h }} />
          ))}
        </div>
      ) : isAgent ? (
        <div class={`${cls} md`} dangerouslySetInnerHTML={{ __html: html }} />
      ) : (
        <div class={cls}>{mod ? <mod.RefText text={text} agentId={msg.agentId} /> : text}</div>
      )}
      {step && <ActivityLine step={step} />}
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
