// Message composer: an autosizing textarea and a send button.
//
// Keys:
// - Enter sends, Shift+Enter inserts a newline (hardware keyboard).
// - Nothing is sent during IME composition (`isComposing`, keyCode 229).
// - Esc blurs.
// - On touch-primary devices, until a hardware keyboard has been seen, Enter
//   inserts a newline and only the send button sends.
// The send button is never disabled (offline messages queue in the outbox) and
// keeps focus in the textarea, so the keyboard stays up after sending. It sends
// from its click handler; the form's submit is only a fallback.

import { computed, signal } from "@preact/signals";
import type { JSX } from "preact";
import { useEffect, useLayoutEffect, useRef, useState, type MutableRef } from "preact/hooks";
import { keyboardOpen } from "./viewport";

const MAX_LINES = 6;

export interface ComposerProps {
  onSend: (text: string) => void;
  /** Initial draft (e.g. restored after an update reload). */
  initialText?: string;
  /** Called with the draft text on every change. */
  onDraft?: (text: string) => void;
  /** Set to the text field (the chat blurs it on a swipe down). */
  fieldRef?: MutableRef<HTMLTextAreaElement | null>;
  /** Names the chat ("Reply in …", src/chats/ChatBanner.tsx). */
  placeholder?: string;
}

/** The composer has focus (read by the update machinery: no reload while typing). */
export const composerFocused = signal(false);
/** The composer's text (an update reload saves it as the draft). */
export const composerText = signal("");
/** The composer holds a draft, whitespace aside. */
export const composerHasText = computed(() => composerText.value.trim() !== "");

/** Whether a hardware keyboard has been used in this page. */
let hardwareKeySeen = false;

/** Tests only. */
export function resetInputMode(): void {
  hardwareKeySeen = false;
}

function coarsePointer(): boolean {
  return typeof matchMedia === "function" && matchMedia("(pointer: coarse)").matches;
}

/** Keys a software keyboard never produces. */
const HARDWARE_ONLY = /^(Tab|Escape|Arrow(Up|Down|Left|Right)|Home|End|PageUp|PageDown|F\d+)$/;

function noteHardwareKey(e: KeyboardEvent): void {
  if (hardwareKeySeen) return;
  if (HARDWARE_ONLY.test(e.key) || e.metaKey || e.ctrlKey || e.altKey) {
    hardwareKeySeen = true;
    return;
  }
  // A key typed into the focused field while no software keyboard is showing
  // came from a hardware keyboard (iPad with a keyboard attached).
  if (coarsePointer() && !keyboardOpen()) hardwareKeySeen = true;
}

/** Enter sends on desktop, and on touch devices once a hardware keyboard was seen. */
function enterSends(): boolean {
  return hardwareKeySeen || !coarsePointer();
}

function autosize(el: HTMLTextAreaElement): void {
  const cs = getComputedStyle(el);
  const line = parseFloat(cs.lineHeight) || 21.6;
  const chrome =
    (parseFloat(cs.paddingTop) || 0) +
    (parseFloat(cs.paddingBottom) || 0) +
    (parseFloat(cs.borderTopWidth) || 0) +
    (parseFloat(cs.borderBottomWidth) || 0);
  const max = Math.ceil(line * MAX_LINES + chrome);
  el.style.height = "auto";
  const want = el.scrollHeight + (parseFloat(cs.borderTopWidth) || 0) + (parseFloat(cs.borderBottomWidth) || 0);
  if (want <= 0) {
    el.style.height = "";
    return;
  }
  el.style.height = `${Math.min(want, max)}px`;
  el.style.overflowY = want > max ? "auto" : "hidden";
}

/** A mouse or trackpad is the primary pointer (desktop, iPad with a trackpad excluded at load). */
export function prefersAutofocus(): boolean {
  return typeof matchMedia === "function" && matchMedia("(hover: hover) and (pointer: fine)").matches;
}

export function Composer({ onSend, initialText = "", onDraft, fieldRef, placeholder = "Message" }: ComposerProps) {
  const [text, setText] = useState(initialText);
  const own = useRef<HTMLTextAreaElement>(null);
  const ta = fieldRef ?? own;

  useLayoutEffect(() => {
    if (ta.current) autosize(ta.current);
    composerText.value = text;
  }, [text]);

  useEffect(
    () => () => {
      composerFocused.value = false;
      composerText.value = "";
    },
    [],
  );

  // Desktop: ready to type on load. Not on touch devices, where focusing
  // would throw the keyboard over the chat every time the app opens.
  useEffect(() => {
    const el = ta.current;
    if (!el || !prefersAutofocus()) return;
    el.focus({ preventScroll: true });
    const end = el.value.length;
    el.setSelectionRange(end, end);
  }, []);

  // Touch devices: close the keyboard when the app goes to the background.
  // iOS 27 Safari brings the keyboard back on resume but then reports a
  // visual viewport ~100 px too tall (its toolbar is laid out as if hidden
  // behind the keyboard while the form bar is still drawn), so the composer
  // ends up under the form bar (S6/S7). A closed keyboard reopens cleanly on
  // the next tap. Desktop keeps the caret across tab switches.
  useEffect(() => {
    const onVisibility = () => {
      const el = ta.current;
      if (document.visibilityState !== "hidden" || !el || document.activeElement !== el) return;
      if (keyboardOpen() || coarsePointer()) el.blur();
    };
    document.addEventListener("visibilitychange", onVisibility);
    return () => document.removeEventListener("visibilitychange", onVisibility);
  }, []);

  const update = (v: string) => {
    setText(v);
    onDraft?.(v);
  };

  const send = () => {
    const el = ta.current;
    const value = (el?.value ?? text).trim();
    if (value === "") return;
    const keepFocus = !!el && document.activeElement === el;
    onSend(value);
    if (el) el.value = "";
    update("");
    if (keepFocus) el!.focus();
  };

  const onKeyDown = (e: JSX.TargetedKeyboardEvent<HTMLTextAreaElement>) => {
    // IME composition (Japanese, Chinese, dictation): Enter confirms the
    // candidate. Never send, never treat it as evidence of anything.
    if (e.isComposing || e.keyCode === 229) return;
    noteHardwareKey(e);
    if (e.key === "Escape") {
      e.currentTarget.blur();
      return;
    }
    if (e.key !== "Enter" || e.shiftKey || e.altKey) return;
    if (!enterSends()) return; // the browser inserts a newline
    e.preventDefault();
    send();
  };

  return (
    <form
      class="composer"
      data-composer
      onSubmit={(e) => {
        e.preventDefault();
        send();
      }}
    >
      <textarea
        ref={ta}
        rows={1}
        placeholder={placeholder}
        aria-label="Message"
        enterkeyhint="send"
        autocomplete="off"
        value={text}
        onInput={(e) => update(e.currentTarget.value)}
        onKeyDown={onKeyDown}
        onFocus={() => (composerFocused.value = true)}
        // Still the active element when the window, not the field, lost focus.
        onBlur={(e) => (composerFocused.value = document.activeElement === e.currentTarget)}
      />
      <button
        class={text.trim() === "" ? "send send-empty" : "send"}
        type="submit"
        aria-label="Send"
        // Keep focus (and the keyboard) in the textarea when tapping send.
        onMouseDown={(e) => e.preventDefault()}
        // Send from the click itself, not through a form submission: on iOS
        // the browser's submission step (before the submit event) stalls
        // ~40 ms the first time, which delayed the bubble by two frames.
        onClick={(e) => {
          e.preventDefault();
          send();
        }}
      >
        <svg width="18" height="18" viewBox="0 0 24 24" aria-hidden="true">
          <path fill="currentColor" d="M12 4l7 7-1.4 1.4L13 7.8V20h-2V7.8l-4.6 4.6L5 11z" />
        </svg>
      </button>
    </form>
  );
}
