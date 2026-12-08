// Safe markdown → HTML for message bubbles.
//
// GFM via `marked`, with three safety rules on top:
// - Raw HTML (block and inline) is escaped and shown as text, never rendered.
// - Link and image URLs are kept only for http:, https: and mailto:. Anything
//   else (javascript:, data:, relative paths, entity-obfuscated schemes) drops
//   the URL: a link renders as its text, an image as its alt text.
// - Links open in a new tab with rel="noopener noreferrer".
// Tables are wrapped in a sideways scroller so wide tables never widen the chat.

import { Marked, Renderer, type MarkedExtension, type Tokens } from "marked";

const SAFE_URL = /^(?:https?:|mailto:)/i;

const ESC: Record<string, string> = {
  "&": "&amp;",
  "<": "&lt;",
  ">": "&gt;",
  '"': "&quot;",
  "'": "&#39;",
};

/** Escapes text for HTML element content and quoted attribute values. */
export function escapeHTML(s: string): string {
  return s.replace(/[&<>"']/g, (c) => ESC[c]);
}

/** The URL if its scheme is allowed, else null. */
export function safeURL(href: string | null | undefined): string | null {
  if (!href) return null;
  const url = href.trim();
  return SAFE_URL.test(url) ? url : null;
}

/** The options chat markdown is built from; refs.ts adds its extension to them. */
export const markdownOptions: MarkedExtension = {
  gfm: true,
  // Chat text: a single newline is a line break, as typed.
  breaks: true,
  renderer: {
    html({ text }: Tokens.HTML | Tokens.Tag): string {
      return escapeHTML(text);
    },
    link({ href, title, tokens }: Tokens.Link): string {
      const inner = this.parser.parseInline(tokens);
      const url = safeURL(href);
      if (url === null) return inner;
      const t = title ? ` title="${escapeHTML(title)}"` : "";
      return `<a href="${escapeHTML(url)}"${t} target="_blank" rel="noopener noreferrer">${inner}</a>`;
    },
    image({ href, title, text }: Tokens.Image): string {
      const url = safeURL(href);
      if (url === null || !/^https?:/i.test(url)) return escapeHTML(text);
      const t = title ? ` title="${escapeHTML(title)}"` : "";
      return `<img src="${escapeHTML(url)}" alt="${escapeHTML(text)}"${t} loading="lazy" decoding="async">`;
    },
    table(token: Tokens.Table): string {
      return `<div class="table-scroll">${Renderer.prototype.table.call(this, token)}</div>`;
    },
  },
};

const marked = new Marked(markdownOptions);

/** Renders chat markdown to HTML that is safe to assign to innerHTML. */
export function renderMarkdown(src: string): string {
  return marked.parse(src, { async: false });
}

const FENCE = /^ {0,3}(`{3,}|~{3,})/;
const LIST_ITEM = /^ {0,3}(?:[-*+]|\d{1,9}[.)])(?:[ \t]|$)/;
const REF_DEF = /^ {0,3}\[[^\]]+\]:/m;

/**
 * Splits markdown into top-level chunks that render the same one by one as
 * together (concatenated, they are the source), so a growing reply only
 * re-renders its last chunk. A chunk ends at blank lines outside fenced code,
 * where the next line starts a new block at the left margin; a list (whose
 * items may be separated by blank lines) and indented continuations stay in
 * one chunk. With reference-style link definitions (which apply across the
 * whole text) it does not split at all.
 */
export function splitBlocks(src: string): string[] {
  if (REF_DEF.test(src)) return [src];
  const lines = src.split(/(?<=\n)/);
  const out: string[] = [];
  let start = 0; // char offset where the current chunk starts
  let pos = 0;
  let fence: string | null = null;
  let blank = false; // the previous line was blank (outside a fence)
  let inList = false; // the current chunk has a list in it
  for (const line of lines) {
    const body = line.replace(/\r?\n$/, "");
    if (fence !== null) {
      const m = FENCE.exec(body);
      if (m && m[1][0] === fence[0] && m[1].length >= fence.length && body.trim() === m[1]) fence = null;
      pos += line.length;
      continue;
    }
    const isBlank = body.trim() === "";
    const item = !isBlank && LIST_ITEM.test(body);
    // Not before an indented line (a continuation) or before the next item of a list.
    if (!isBlank && blank && pos > start && !/^[ \t]/.test(body) && !(item && inList)) {
      out.push(src.slice(start, pos));
      start = pos;
    }
    if (!isBlank) {
      if (item) inList = true;
      else if (blank && !/^[ \t]/.test(body)) inList = false;
      const m = FENCE.exec(body);
      if (m) fence = m[1];
    }
    blank = isBlank;
    pos += line.length;
  }
  if (pos > start || out.length === 0) out.push(src.slice(start));
  return out;
}
