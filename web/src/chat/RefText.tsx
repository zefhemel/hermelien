// User text as typed, with refs as chips (refs.ts). Backtick spans and fenced
// blocks are code: shown as typed in a <code>, never with chips. Part of the
// cards chunk (cards.ts).

import type { JSX } from "preact";
import { safeURL } from "./markdown";
import { findRefs, refLabel, sessionTitle, type Ref } from "./refs";
import { sessionTitles } from "./sessionTitles";

/** Fenced blocks (``` or ~~~ to a matching line, or the end) and backtick spans. */
const CODE = /^ {0,3}(`{3,}|~{3,})[^\n`]*(?:\n[\s\S]*?(?:\n {0,3}\1[`~]*[ \t]*(?=\n|$)|(?![\s\S]))|(?![\s\S]))|(`+)[\s\S]*?[^`]\2(?!`)/gm;

function Chip({ r, agentId }: { r: Ref; agentId: string }) {
  const label = <span class="ref-label">{refLabel(r, sessionTitle(agentId, r))}</span>;
  const url = r.kind === "url" ? safeURL(r.value) : null;
  return url ? (
    <a class="ref-chip ref-url" href={url} target="_blank" rel="noopener noreferrer">
      {label}
    </a>
  ) : (
    <span class={`ref-chip ref-${r.kind}`} title={r.value}>
      {label}
    </span>
  );
}

export function RefText({ text, agentId }: { text: string; agentId: string }): JSX.Element {
  void sessionTitles.value; // a title arriving re-renders the chips
  const code: [number, number][] = [];
  CODE.lastIndex = 0;
  for (let m; (m = CODE.exec(text)); ) code.push([m.index, m.index + m[0].length]);
  const out: (string | JSX.Element)[] = [];
  let at = 0;
  const plain = (end: number) => {
    // Text up to `end`, its code ranges in <code>.
    while (at < end) {
      const c = code.find(([s, e]) => e > at && s < end);
      if (!c) break;
      if (c[0] > at) out.push(text.slice(at, c[0]));
      const s = Math.max(c[0], at);
      out.push(<code key={s}>{text.slice(s, c[1])}</code>);
      at = c[1];
    }
    if (at < end) out.push(text.slice(at, end));
    at = Math.max(at, end);
  };
  for (const f of findRefs(text)) {
    if (f.start < at || code.some(([s, e]) => f.start >= s && f.start < e)) continue;
    plain(f.start);
    out.push(<Chip key={f.start} r={f.ref} agentId={agentId} />);
    at = f.end;
  }
  plain(text.length);
  return <>{out}</>;
}
