// A scheduled job's report (a message of kind "scheduled_report"): the job's
// title, its markdown body clamped to about 8 lines with "Show all" when it
// overflows, and when it arrived. The agent's reply, if it said anything,
// is a normal bubble below. Refs in the body are chips (refs.ts). Part of the
// cards chunk (cards.ts).

import { useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import type { Message } from "../protocol";
import { openReports } from "./estimate";
import { richRenderer } from "./refs";

const pad = (n: number) => String(n).padStart(2, "0");

/** "Scheduled job report · HH:MM", in local time. */
function footer(createdAt: string): string {
  const d = new Date(createdAt);
  return `Scheduled job report · ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function ReportCard({ msg }: { msg: Message }) {
  const [open, setOpen] = useState(() => openReports.has(msg.id));
  // Opened before, so it overflowed then; measured again whenever it is clamped.
  const [overflows, setOverflows] = useState(open);
  const body = useRef<HTMLDivElement>(null);
  // Refs show as chips, as in a reply (a new renderer when a title it shows arrives).
  const render = richRenderer(msg.agentId);
  const html = useMemo(() => render(msg.text), [msg.text, render]);
  useLayoutEffect(() => {
    const el = body.current;
    if (!el || open) return;
    const measure = () => setOverflows(el.scrollHeight > el.clientHeight + 1);
    measure();
    // The clamp is CSS, so a narrower window or a late font can push the body
    // past it after mount: measure again whenever the body changes size.
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [html, open]);
  const toggle = () => {
    if (open) openReports.delete(msg.id);
    else openReports.add(msg.id);
    setOpen(!open);
  };
  return (
    <div class={`report-card${open ? " is-open" : overflows ? " is-clamped" : ""}`}>
      <p class="report-title">{msg.title}</p>
      <div ref={body} class="report-body md" dangerouslySetInnerHTML={{ __html: html }} />
      {overflows && (
        <button type="button" class="report-toggle" aria-expanded={open} onClick={toggle}>
          {open ? "Show less" : "Show all"}
        </button>
      )}
      <p class="report-foot">{footer(msg.createdAt)}</p>
    </div>
  );
}
