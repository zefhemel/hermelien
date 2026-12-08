// A sheet with a title and a Done button, in the same shell and styles as
// the bot sheet (BotSheet.tsx, .sheet-* in src/shell/content.css): it slides up from the
// bottom on phones and is a centered card on wide screens. Escape or a tap on
// the backdrop closes it. Sheets can stack (a task opened from Activity); only
// the top one reacts to Escape. The head's left and right buttons can be
// swapped for others (the bot sheet's Cancel and Save).

import type { ComponentChildren } from "preact";
import { useEffect, useId, useRef, useState } from "preact/hooks";

/** A head slot: its content, or a function of the sheet's animated close. */
export type SheetSlot = ComponentChildren | ((close: () => void) => ComponentChildren);

export interface SheetProps {
  title: string;
  onClose: () => void;
  /** Extra class on the sheet, for its contents' styles. */
  class?: string;
  /** Left of the title; empty by default. */
  leading?: SheetSlot;
  /** Right of the title; a Done button by default. */
  trailing?: SheetSlot;
  children?: ComponentChildren;
}

const slot = (s: SheetSlot, close: () => void) => (typeof s === "function" ? s(close) : s);

export function Sheet({ title, onClose, class: cls = "", leading, trailing, children }: SheetProps) {
  const ids = useId();
  const [closing, setClosing] = useState(false);
  const backdrop = useRef<HTMLDivElement>(null);
  const sheet = useRef<HTMLDivElement>(null);

  useEffect(() => sheet.current?.focus(), []);

  const close = () => {
    if (closing) return;
    setClosing(true);
    setTimeout(onClose, 180);
  };

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      const all = document.querySelectorAll(".sheet-backdrop");
      if (all[all.length - 1] === backdrop.current) close();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  return (
    <div
      ref={backdrop}
      class={`sheet-backdrop${closing ? " is-closing" : ""}`}
      onClick={(e) => e.target === e.currentTarget && close()}
    >
      <div class={`sheet ${cls}`} role="dialog" aria-modal="true" aria-labelledby={`${ids}-h`} tabIndex={-1} ref={sheet}>
        <div class="sheet-head">
          {leading === undefined ? <span /> : slot(leading, close)}
          <h2 id={`${ids}-h`}>{title}</h2>
          {trailing === undefined ? (
            <button type="button" class="sheet-btn" onClick={close}>
              Done
            </button>
          ) : (
            slot(trailing, close)
          )}
        </div>
        <div class="sheet-body">{children}</div>
      </div>
    </div>
  );
}
