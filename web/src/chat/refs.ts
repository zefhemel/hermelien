// Inline refs in chat text (@session:, @url:, @file:, @folder:, @line:,
// @image:) shown as chips. Part of the cards chunk (cards.ts): Message.tsx
// only tests text against its short REF_HINT and loads this when it matches.
//
// A ref is `@kind:` followed by a "…", '…' or `…` quoted value or a run of
// non-space characters. It starts at the start of the text or after
// whitespace or `(`; an unquoted value leaves trailing .,;:!? and an
// unbalanced `)` outside. Refs never apply inside code: in agent markdown the
// marked extension never runs in code spans or fences, and user text
// (RefText.tsx) treats backtick spans and fences as code too.

import { computed } from "@preact/signals";
import { Marked, type TokenizerAndRendererExtension, type Tokens } from "marked";
import { agents } from "../store/chat";
import { escapeHTML, markdownOptions, safeURL } from "./markdown";
import { requestSessionTitle, sessionTitles, titleKey } from "./sessionTitles";

export interface Ref {
  kind: "session" | "url" | "file" | "folder" | "line" | "image";
  value: string;
  raw: string;
}

const KINDS = "session|url|file|folder|line|image";
/** A ref at the start of the text. */
const REF = new RegExp(`^@(${KINDS}):(?:"([^"]+)"|'([^']+)'|\`([^\`]+)\`|([^\\s"'\`]\\S*))`);
/** Where a ref may start: the text's start, or after whitespace or `(`. */
const REF_START = new RegExp(`(^|[\\s(])@(?:${KINDS}):`, "g");

/** The ref at the start of `src`, or null. */
function readRef(src: string): Ref | null {
  const m = REF.exec(src);
  if (!m) return null;
  const quoted = m[2] ?? m[3] ?? m[4];
  let value = quoted ?? m[5];
  if (quoted === undefined) {
    for (;;) {
      if (/[.,;:!?]$/.test(value)) value = value.slice(0, -1);
      else if (value.endsWith(")") && value.split(")").length > value.split("(").length) value = value.slice(0, -1);
      else break;
    }
    if (!value) return null;
  }
  const raw = quoted === undefined ? `@${m[1]}:${value}` : m[0];
  return { kind: m[1] as Ref["kind"], value, raw };
}

/** Every ref in plain text, in order. */
export function findRefs(text: string): { start: number; end: number; ref: Ref }[] {
  const out: { start: number; end: number; ref: Ref }[] = [];
  REF_START.lastIndex = 0;
  for (let m; (m = REF_START.exec(text)); ) {
    const start = m.index + m[1].length;
    if (out.length && start < out[out.length - 1].end) continue;
    const ref = readRef(text.slice(start));
    if (ref) out.push({ start, end: start + ref.raw.length, ref });
    REF_START.lastIndex = start + 1;
  }
  return out;
}

const basename = (p: string) => p.replace(/\/+$/, "").split("/").pop() || p;

/** A chip's words. A session without a known title reads "Session · " and its id's first 6 characters. */
export function refLabel(r: Ref, title?: string): string {
  switch (r.kind) {
    case "session":
      return title || `Session · ${r.value.split("/").pop()!.slice(0, 6)}`;
    case "url":
      try {
        const u = new URL(r.value);
        if (u.host) return (u.host + u.pathname).replace(/\/+$/, "");
      } catch {
        // not a URL: its words as written
      }
      return r.value;
    case "line": {
      const m = /^(.*?)(:\d[\d-]*)$/.exec(r.value);
      return m ? basename(m[1]) + m[2] : basename(r.value);
    }
    case "image":
      return "Image";
    default:
      return basename(r.value);
  }
}

/** The session refs the current renderer call reads (see richRenderer), or null. */
let reading: string[] | null = null;

/** A session chip's title for agentId's chat, asking the server once if it is not known. */
export function sessionTitle(agentId: string, r: Ref): string | undefined {
  if (r.kind !== "session") return undefined;
  reading?.push(r.value);
  const t = sessionTitles.peek().get(titleKey(agentId, r.value));
  if (t === undefined && agentId) requestSessionTitle(agentId, r.value);
  return t;
}

/** The agents this server serves, as one string: it changes only when one comes or goes, not with their statuses. */
const served = computed(() => [...agents.value.keys()].join("\n"));

/**
 * The chat an @session ref in agentId's chat names, [agent, session], when its
 * profile is served (a bare id is agentId's); else null. A chip with one is a
 * button opening it (chipClicks.ts).
 */
export function refChat(r: Ref, agentId: string): [string, string] | null {
  if (r.kind !== "session") return null;
  const i = r.value.indexOf("/");
  const a = i < 0 ? agentId : r.value.slice(0, i);
  const id = r.value.slice(i + 1);
  return id && !id.includes("/") && agents.peek().has(a) ? [a, id] : null;
}

/** A chip as HTML: a link for a safe @url, a button for a served chat, else a span with the full value as its title. */
export function chipHTML(r: Ref, agentId: string): string {
  const label = `<span class="ref-label">${escapeHTML(refLabel(r, sessionTitle(agentId, r)))}</span>`;
  const url = r.kind === "url" ? safeURL(r.value) : null;
  if (url) {
    return `<a class="ref-chip ref-url" href="${escapeHTML(url)}" target="_blank" rel="noopener noreferrer">${label}</a>`;
  }
  const title = `title="${escapeHTML(r.value)}"`;
  const chat = refChat(r, agentId);
  if (chat) {
    return `<button type="button" class="ref-chip ref-session" ${title} data-agent="${escapeHTML(chat[0])}" data-session="${escapeHTML(chat[1])}">${label}</button>`;
  }
  return `<span class="ref-chip ref-${r.kind}" ${title}>${label}</span>`;
}

interface RefToken extends Tokens.Generic {
  ref: Ref;
}

/** The chat whose session titles the current renderRich call uses. */
let renderAgent = "";

const refExtension: TokenizerAndRendererExtension = {
  name: "ref",
  level: "inline",
  start(src) {
    REF_START.lastIndex = 0;
    const m = REF_START.exec(src);
    return m ? m.index + m[1].length : undefined;
  },
  tokenizer(src, tokens): RefToken | undefined {
    if (this.lexer.state.inLink) return undefined;
    const prev = tokens.at(-1)?.raw.slice(-1);
    if (prev !== undefined && !/[\s(]/.test(prev)) return undefined;
    const ref = readRef(src);
    return ref ? { type: "ref", raw: ref.raw, ref } : undefined;
  },
  renderer(token) {
    return chipHTML((token as RefToken).ref, renderAgent);
  },
};

const rich = new Marked(markdownOptions, { extensions: [refExtension] });

/** renderMarkdown with refs as chips; session titles are agentId's chat's. */
export function renderRich(md: string, agentId = ""): string {
  renderAgent = agentId;
  return rich.parse(md, { async: false });
}

/** Rendered texts a renderer keeps (then it starts over). */
const RENDER_CACHE = 500;

interface Renderer {
  fn: (md: string) => string;
  /** Rendered HTML by text, with the session refs whose titles it shows. */
  cache: Map<string, { html: string; refs: string[] }>;
  /** The titles the cache was rendered with. */
  seen: Map<string, string>;
  /** The served agents it was rendered with. */
  served: string;
}

const renderers = new Map<string, Renderer>();

/**
 * renderRich for agentId's chat, keeping what it rendered. It stays the same
 * function until a session title one of its texts showed arrives; then only
 * those texts render again. It reads sessionTitles, so a component calling it
 * re-renders on any title, but re-parses nothing unless the function changed.
 * An agent served or no longer served starts it over (its chips change).
 */
export function richRenderer(agentId: string): (md: string) => string {
  const titles = sessionTitles.value;
  const now = served.value;
  let r = renderers.get(agentId);
  if (!r || r.served !== now) {
    const cache: Renderer["cache"] = new Map();
    r = { fn: cachedRender(agentId, cache), cache, seen: titles, served: now };
    renderers.set(agentId, r);
  } else if (r.seen !== titles) {
    const seen = r.seen;
    let changed = false;
    for (const [md, { refs }] of r.cache) {
      if (refs.some((ref) => titles.get(titleKey(agentId, ref)) !== seen.get(titleKey(agentId, ref)))) {
        r.cache.delete(md);
        changed = true;
      }
    }
    r.seen = titles;
    if (changed) r.fn = cachedRender(agentId, r.cache);
  }
  return r.fn;
}

function cachedRender(agentId: string, cache: Renderer["cache"]): (md: string) => string {
  return (md) => {
    const hit = cache.get(md);
    if (hit) {
      // A title still unknown (a request that failed) is asked for again.
      if (agentId) for (const ref of hit.refs) requestSessionTitle(agentId, ref);
      return hit.html;
    }
    const refs: string[] = [];
    reading = refs;
    try {
      const html = renderRich(md, agentId);
      if (cache.size >= RENDER_CACHE) cache.clear();
      cache.set(md, { html, refs });
      return html;
    } finally {
      reading = null;
    }
  };
}
