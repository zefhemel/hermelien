// Safe markdown → HTML for message bubbles.
//
// GFM via `marked`, with three safety rules on top:
// - Raw HTML (block and inline) is escaped and shown as text, never rendered.
// - Link and image URLs are kept only for http:, https: and mailto:. Anything
//   else (javascript:, data:, relative paths, entity-obfuscated schemes) drops
//   the URL: a link renders as its text, an image as its alt text.
// - Links open in a new tab with rel="noopener noreferrer".
// Tables are wrapped in a sideways scroller so wide tables never widen the chat.

import { Marked, Renderer, type Tokens } from "marked";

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

const marked = new Marked({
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
});

/** Renders chat markdown to HTML that is safe to assign to innerHTML. */
export function renderMarkdown(src: string): string {
  return marked.parse(src, { async: false });
}
