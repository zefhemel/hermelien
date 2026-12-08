// Prompt cards: an approval, a question (or a batch of them), or something to
// do on the computer running Hermes. Open cards are answered in place; once
// closed a card collapses to one line saying what happened.
//
// Copy rules: no raw errors, ids or method names. The command an approval is
// about may be shown, code-styled, under the plain-language title.

import { useEffect, useRef, useState } from "preact/hooks";
import type { AnswerResult, ApprovalChoice, Prompt, PromptState, Question, QuestionAnswer } from "../protocol";
import { answerSummary } from "../store/chat";

export interface PromptAnswer {
  choice?: ApprovalChoice;
  answers?: QuestionAnswer[];
}

export interface PromptCardProps {
  prompt: Prompt;
  /** Answers need a connection; offline the buttons are disabled. */
  online: boolean;
  /** Sends the answer; rejects with a message fit to show. */
  onAnswer: (a: PromptAnswer) => Promise<AnswerResult>;
}

export const CAUTION_COPY = "Hermes's safety check advises against this.";
export const ON_COMPUTER_COPY = "Do this on the computer running Hermes.";
export const OFFLINE_NOTE = "You're offline";

/** Buttons in the order shown, with their style. */
const APPROVAL_BUTTONS: { choice: ApprovalChoice; label: string; style: string }[] = [
  { choice: "once", label: "Allow once", style: "is-primary" },
  { choice: "deny", label: "Don't allow", style: "is-secondary" },
  { choice: "always", label: "Always allow", style: "is-quiet" },
];

const APPROVAL_OUTCOME: Record<string, string> = {
  "Allowed once": "You allowed this once",
  "Always allowed": "You always allow this",
  "Not allowed": "You didn't allow this",
};

/** The one line a closed prompt collapses to. */
export function outcomeText(p: Pick<Prompt, "kind" | "answer">, state: PromptState): string {
  switch (state) {
    case "answered":
      if (p.kind === "approval") return APPROVAL_OUTCOME[p.answer] ?? "Answered";
      return p.answer ? `Answered: ${p.answer}` : "Answered";
    case "answered_elsewhere":
      return p.kind === "on_computer" ? "Done on the computer" : "Answered on another device";
    case "expired":
      return "Expired. Hermes didn't wait.";
    case "cancelled":
      return "Cancelled";
    default:
      return "";
  }
}

/** What a closed card names: a lone question's own text, else the title. */
function closedTitle(p: Prompt): string {
  const qs = p.questions ?? [];
  return qs.length === 1 && qs[0].text ? qs[0].text : p.title;
}

function Spinner() {
  return <span class="prompt-spinner" aria-hidden="true" />;
}

export function PromptCard(props: PromptCardProps) {
  // A different prompt starts afresh (no leftover outcome, draft or spinner).
  return <Card key={props.prompt.id} {...props} />;
}

function Card({ prompt, online, onAnswer }: PromptCardProps) {
  // The outcome of our own answer, until the journaled prompt says so too.
  const [local, setLocal] = useState<{ state: PromptState; answer: string } | null>(null);
  const [pending, setPending] = useState<string | null>(null);
  const [error, setError] = useState("");
  const mounted = useRef(true);
  useEffect(
    () => () => {
      mounted.current = false;
    },
    [],
  );

  const state: PromptState = prompt.state !== "open" ? prompt.state : (local?.state ?? "open");
  if (state !== "open") {
    const answer = prompt.state !== "open" ? prompt.answer : (local?.answer ?? "");
    return (
      <div class={`prompt-card is-closed is-${state.replace("_", "-")}`} data-kind={prompt.kind}>
        <span class="prompt-outcome">{outcomeText({ kind: prompt.kind, answer }, state)}</span>
        <span class="prompt-closed-title">{closedTitle(prompt)}</span>
      </div>
    );
  }

  if (prompt.kind === "on_computer") {
    return (
      <div class="prompt-card prompt-on-computer" role="group" aria-label={prompt.title}>
        <p class="prompt-title">{prompt.title}</p>
        <p class="prompt-note">{prompt.detail || ON_COMPUTER_COPY}</p>
      </div>
    );
  }

  const busy = pending !== null;
  const send = (key: string, a: PromptAnswer) => {
    if (!online || busy) return;
    setPending(key);
    setError("");
    onAnswer(a).then(
      (r) => {
        if (!mounted.current) return;
        setPending(null);
        setLocal(
          r === "resolved"
            ? { state: "answered", answer: answerSummary(prompt, a) }
            : { state: r === "expired" ? "expired" : "answered_elsewhere", answer: "" },
        );
      },
      (e: unknown) => {
        if (!mounted.current) return;
        setPending(null);
        setError(e instanceof Error && e.message ? e.message : "Couldn't send your answer. Try again.");
      },
    );
  };

  const footer = (
    <>
      {!online && <p class="prompt-offline">{OFFLINE_NOTE}</p>}
      {error && (
        <p class="prompt-error" role="alert">
          {error}
        </p>
      )}
    </>
  );

  if (prompt.kind === "approval") {
    const offered = new Set(prompt.choices ?? []);
    return (
      <div class={`prompt-card prompt-approval${prompt.cautious ? " is-cautious" : ""}`} role="group" aria-label={prompt.title}>
        <p class="prompt-title">{prompt.title}</p>
        {prompt.detail && <code class="prompt-detail">{prompt.detail}</code>}
        {prompt.cautious && <p class="prompt-caution">{CAUTION_COPY}</p>}
        <div class="prompt-actions">
          {APPROVAL_BUTTONS.filter((b) => offered.has(b.choice)).map((b) => (
            <button
              key={b.choice}
              type="button"
              class={`prompt-btn ${b.style}${pending === b.choice ? " is-pending" : ""}`}
              disabled={!online || busy}
              onClick={() => send(b.choice, { choice: b.choice })}
            >
              {pending === b.choice && <Spinner />}
              {b.label}
            </button>
          ))}
        </div>
        {footer}
      </div>
    );
  }

  return (
    <QuestionForm prompt={prompt} online={online} pending={pending} send={send}>
      {footer}
    </QuestionForm>
  );
}

interface Draft {
  picked: string[];
  other: string;
  otherOpen: boolean;
}

const emptyDraft = (): Draft => ({ picked: [], other: "", otherOpen: false });

/** One question's answer from its draft; nothing picked or typed is a skip. */
function toAnswer(q: Question, d: Draft): QuestionAnswer {
  const a: QuestionAnswer = { questionId: q.id };
  if (d.picked.length > 0) a.choices = d.picked;
  if (d.other.trim()) a.other = d.other;
  if (!a.choices && !a.other) a.skipped = true;
  return a;
}

interface QuestionFormProps {
  prompt: Prompt;
  online: boolean;
  pending: string | null;
  send: (key: string, a: PromptAnswer) => void;
  children?: preact.ComponentChildren;
}

function QuestionForm({ prompt, online, pending, send, children }: QuestionFormProps) {
  const qs = prompt.questions ?? [];
  const [drafts, setDrafts] = useState<Draft[]>(() => qs.map(emptyDraft));
  const disabled = !online || pending !== null;
  // A single single-choice question is answered by tapping an option.
  const immediate = qs.length === 1 && !qs[0].multi && (qs[0].choices?.length ?? 0) > 0;

  const update = (i: number, d: Partial<Draft>) =>
    setDrafts((cur) => cur.map((x, j) => (j === i ? { ...x, ...d } : x)));

  const sendAll = () =>
    send(
      "send",
      { answers: qs.map((q, i) => toAnswer(q, drafts[i] ?? emptyDraft())) },
    );
  const skipAll = () => send("skip", { answers: qs.map((q) => ({ questionId: q.id, skipped: true })) });

  const canSend = qs.length > 1 || qs.some((q, i) => !toAnswer(q, drafts[i] ?? emptyDraft()).skipped);
  const showSend = !immediate || drafts[0]?.otherOpen;

  return (
    <div class="prompt-card prompt-question" role="group" aria-label={prompt.title}>
      {(qs.length !== 1 || !qs[0].text) && <p class="prompt-title">{prompt.title}</p>}
      {qs.map((q, i) => {
        const d = drafts[i] ?? emptyDraft();
        const choices = q.choices ?? [];
        const open = choices.length === 0;
        const badge = (k: number) =>
          k === q.recommended ? <span class="prompt-badge">Recommended</span> : null;
        return (
          <fieldset class="prompt-q" key={q.id} disabled={disabled}>
            <legend class="prompt-q-text">{q.text || prompt.title}</legend>
            {!open && q.multi && (
              <div class="prompt-options">
                {choices.map((c, k) => (
                  <label class="prompt-check" key={c}>
                    <input
                      type="checkbox"
                      checked={d.picked.includes(c)}
                      disabled={disabled}
                      onChange={(e) => {
                        const on = (e.currentTarget as HTMLInputElement).checked;
                        update(i, {
                          picked: on ? choices.filter((x) => x === c || d.picked.includes(x)) : d.picked.filter((x) => x !== c),
                        });
                      }}
                    />
                    <span>{c}</span>
                    {badge(k)}
                  </label>
                ))}
              </div>
            )}
            {!open && !q.multi && (
              <div class="prompt-options">
                {choices.map((c, k) => (
                  <div class="prompt-option" key={c}>
                    <button
                      type="button"
                      class={`prompt-choice${d.picked.includes(c) ? " is-picked" : ""}${pending === `pick:${c}` ? " is-pending" : ""}`}
                      aria-pressed={immediate ? undefined : d.picked.includes(c)}
                      disabled={disabled}
                      onClick={() => {
                        if (immediate) send(`pick:${c}`, { answers: [{ questionId: q.id, choices: [c] }] });
                        // One string goes to Hermes: an option replaces typed text.
                        else update(i, d.picked.includes(c) ? { picked: [] } : { picked: [c], other: "", otherOpen: false });
                      }}
                    >
                      {pending === `pick:${c}` && <Spinner />}
                      {c}
                    </button>
                    {badge(k)}
                  </div>
                ))}
              </div>
            )}
            {!open && !d.otherOpen && (
              <button type="button" class="prompt-btn is-quiet prompt-other" disabled={disabled} onClick={() => update(i, { otherOpen: true })}>
                Other…
              </button>
            )}
            {(open || d.otherOpen) && (
              <textarea
                class="prompt-text"
                rows={2}
                placeholder={open ? "Your answer" : "Something else"}
                value={d.other}
                disabled={disabled}
                onInput={(e) => {
                  const other = (e.currentTarget as HTMLTextAreaElement).value;
                  // Single choice: typed text replaces the picked option.
                  update(i, q.multi || !other.trim() ? { other } : { other, picked: [] });
                }}
              />
            )}
          </fieldset>
        );
      })}
      <div class="prompt-actions">
        {showSend && (
          <button
            type="button"
            class={`prompt-btn is-primary${pending === "send" ? " is-pending" : ""}`}
            disabled={disabled || !canSend}
            onClick={sendAll}
          >
            {pending === "send" && <Spinner />}
            Send
          </button>
        )}
        <button
          type="button"
          class={`prompt-btn is-quiet${pending === "skip" ? " is-pending" : ""}`}
          disabled={disabled}
          onClick={skipAll}
        >
          {pending === "skip" && <Spinner />}
          Skip
        </button>
      </div>
      {children}
    </div>
  );
}
