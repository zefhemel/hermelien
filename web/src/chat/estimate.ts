// Height estimates for messages that haven't been laid out yet. Exact heights
// come from measuring (on screen, or in the background measurer), so these only
// need to be close: they size the scrollbar and place rows until then. They
// follow the layout in src/shell/chrome.css: 16px/1.4 text, bubbles at most
// min(92%, 40rem) wide (user min(85%, 40rem)) with 8px/14px padding, 3px row padding, markdown blocks
// with 0.6em gaps.

import type { Message, Prompt, Task } from "../protocol";
import type { Item } from "./timeline";

const LINE = 22.4; // 16px × 1.4
const CODE_LINE = 20;
const BLOCK_GAP = 9.6; // 0.6em
const ROW_PAD = 6;
const BUBBLE_PAD_Y = 16;
const BUBBLE_PAD_X = 28;
const BORDER = 2;
const PRE_PAD = 24;
const TABLE_ROW = 36;
/** Average glyph width for 16px system UI text. Calibrated by measurements. */
const CHAR_W = 7.6;

/** Wrapped line count for a run of text in a box `width` px wide. */
function wrapped(text: string, width: number, charW: number): number {
  const perLine = Math.max(8, Math.floor(width / charW));
  return Math.max(1, Math.ceil(text.length / perLine));
}

/** The activity summary above a reply (collapsed). */
function activityHeight(msg: Message): number {
  return msg.role === "agent" && msg.activity?.length ? 28 : 0;
}

/** Estimated row height (px) of a message in a list whose content box is `listWidth` wide. */
export function estimateHeight(msg: Message, listWidth: number): number {
  const bubbleW = Math.min(listWidth * (msg.role === "agent" ? 0.92 : 0.85), 640);
  const textW = Math.max(80, bubbleW - BUBBLE_PAD_X - BORDER);
  const chrome = ROW_PAD + BUBBLE_PAD_Y + (msg.role === "agent" ? BORDER : 0) + activityHeight(msg);
  const text = msg.text ?? "";
  if (text === "") return chrome + LINE + (msg.state === "failed" ? 20 : 0);

  if (msg.role !== "agent") {
    let lines = 0;
    for (const l of text.split("\n")) lines += wrapped(l, textW, CHAR_W);
    return chrome + lines * LINE + (msg.state === "failed" ? 28 : 0);
  }

  return chrome + markdownHeight(text, textW);
}

/** Height (px) of markdown `text` in a box `textW` wide: a rough block walk. */
function markdownHeight(text: string, textW: number): number {
  let h = 0;
  let blocks = 0;
  let inCode = false;
  let codeLines = 0;
  let inPara = false;
  let tableRows = 0;
  const endBlock = () => {
    if (inPara || tableRows > 0) blocks++;
    if (tableRows > 0) h += tableRows * TABLE_ROW;
    inPara = false;
    tableRows = 0;
  };
  for (const raw of text.split("\n")) {
    const line = raw.trimEnd();
    if (/^\s*(```|~~~)/.test(line)) {
      if (inCode) {
        h += codeLines * CODE_LINE + PRE_PAD;
        blocks++;
        codeLines = 0;
      } else endBlock();
      inCode = !inCode;
      continue;
    }
    if (inCode) {
      codeLines++;
      continue;
    }
    if (line.trim() === "") {
      endBlock();
      continue;
    }
    if (/^\s*\|/.test(line)) {
      if (/^\s*\|?\s*:?-{2,}/.test(line)) continue; // the |---| separator
      if (inPara) endBlock();
      tableRows++;
      continue;
    }
    if (tableRows > 0) endBlock();
    if (/^#{1,6}\s/.test(line)) {
      endBlock();
      h += LINE + 14; // heading margins
      continue;
    }
    const item = /^\s*([-*+]|\d+[.)])\s+/.exec(line);
    if (item) {
      h += wrapped(line.slice(item[0].length), textW - 21, CHAR_W) * LINE;
      inPara = true; // a list counts as one block
      continue;
    }
    h += wrapped(line.trim(), textW, CHAR_W) * LINE;
    inPara = true;
  }
  if (inCode) h += codeLines * CODE_LINE + PRE_PAD, blocks++;
  endBlock();
  return h + Math.max(0, blocks - 1) * BLOCK_GAP;
}

// Prompt cards (PromptCard.tsx, .prompt-* in src/shell/content.css): 12px/14px padding,
// 40px buttons, 13px notes.
const CARD_PAD_Y = 24;
const CARD_PAD_X = 28;
const BUTTON_ROW = 50; // 40px buttons + 10px gap above
const OPTION = 46; // 40px option + 6px gap
const NOTE = 22;

/** Estimated row height (px) of a prompt card in a list `listWidth` wide. */
export function estimatePromptHeight(p: Prompt, listWidth: number): number {
  if (p.state !== "open") return ROW_PAD + 28; // collapsed to one line
  const cardW = Math.min(listWidth * 0.92, 640);
  const textW = Math.max(80, cardW - CARD_PAD_X - BORDER);
  let h = ROW_PAD + CARD_PAD_Y + BORDER + wrapped(p.title, textW, CHAR_W) * LINE;
  if (p.kind === "on_computer") return h + NOTE;
  if (p.kind === "approval") {
    if (p.detail) h += 8 + 12 + wrapped(p.detail, textW - 16, 7.2) * CODE_LINE;
    if (p.cautious) h += NOTE;
    return h + BUTTON_ROW;
  }
  for (const q of p.questions ?? []) {
    h += 8 + wrapped(q.text, textW, CHAR_W) * LINE;
    const n = q.choices?.length ?? 0;
    h += n > 0 ? n * (q.multi ? 40 : OPTION) + 40 : 64; // options + "Other…", or a text field
  }
  return h + BUTTON_ROW;
}

// Task cards (TaskCard.tsx, .task-* in src/shell/content.css): one title line and one
// status line, whatever the task's state, so a card keeps its height.
const TASK_CARD = 10 * 2 + BORDER + 21 + 4 + 18;

/** Estimated row height (px) of a task card. */
export function estimateTaskHeight(_t: Task): number {
  return ROW_PAD + TASK_CARD;
}

// Scheduled job report cards (ReportCard.tsx, .report-* in cards.css): a
// 21px title, the markdown body clamped to 8 lines, a "Show all" button when
// it overflows, and a 16px footer, in a card like a prompt card.
const REPORT_CLAMP = 8 * LINE;
const REPORT_CHROME = ROW_PAD + CARD_PAD_Y + BORDER + 21 + 6 + 6 + 16;
const REPORT_TOGGLE = 32;

/** Reports whose body is open; kept here so it survives rows unmounting, and the estimate knows. */
export const openReports = new Set<string>();

/** Estimated row height (px) of a report card in a list `listWidth` wide. */
export function estimateReportHeight(msg: Message, listWidth: number, open: boolean): number {
  const textW = Math.max(80, Math.min(listWidth * 0.92, 640) - CARD_PAD_X - BORDER);
  const body = markdownHeight(msg.text, textW);
  if (body <= REPORT_CLAMP) return REPORT_CHROME + body;
  return REPORT_CHROME + (open ? body : REPORT_CLAMP) + REPORT_TOGGLE;
}

/** A notice row (NoticeRow.tsx): one 18px line with 4px above and below. */
export const NOTICE_HEIGHT = ROW_PAD + 26;

// The typing placeholder: an empty agent bubble (as estimateHeight has it).
const TYPING = ROW_PAD + BUBBLE_PAD_Y + BORDER + LINE;

/** Estimated row height (px) of a timeline row in a list `listWidth` wide. */
export function estimateItem(i: Item, listWidth: number): number {
  switch (i.kind) {
    case "message": {
      const msg = i.msg;
      if (msg.kind === "notice") return NOTICE_HEIGHT;
      if (msg.kind) return estimateReportHeight(msg, listWidth, openReports.has(msg.id));
      return estimateHeight(msg, listWidth);
    }
    case "typing":
      return TYPING;
    case "prompt":
      return estimatePromptHeight(i.prompt, listWidth);
    case "task":
      return estimateTaskHeight(i.task);
  }
}

/**
 * Corrects estimates by how far off they turned out to be for measured rows,
 * per role (an exponential moving average of measured / estimated).
 */
export class Calibration {
  private ratio = { user: 1, agent: 1 } as Record<string, number>;
  private samples = 0;

  factor(role: string): number {
    return this.ratio[role] ?? 1;
  }

  /** Records one measurement. Returns true when the factor moved enough to re-estimate. */
  observe(role: string, estimated: number, measured: number): boolean {
    if (!(estimated > 0) || !(measured > 0)) return false;
    const r = Math.min(2, Math.max(0.5, measured / estimated));
    const prev = this.ratio[role] ?? 1;
    const next = prev + (r - prev) * 0.1;
    this.ratio[role] = next;
    this.samples++;
    return Math.abs(next - prev) > 0.002 && this.samples % 25 === 0;
  }
}
