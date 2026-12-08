// The list's scroll position across an update reload (update/): saved as the
// message crossing the viewport bottom, restored once that message is back in
// the list.

import { consumeRestoredAnchor } from "../../update";
import type { Virtualizer } from "../virtualizer";

/** A scroll position saved before an update reload (see update.ts). */
export interface SavedAnchor {
  agentId: string;
  /** The message crossing the viewport bottom. */
  id: string;
  /** How far its bottom edge sits below the viewport bottom, px. */
  offset: number;
}

function isSavedAnchor(v: unknown): v is SavedAnchor {
  const a = v as SavedAnchor | null;
  return !!a && typeof a.agentId === "string" && typeof a.id === "string" && typeof a.offset === "number";
}

/** The anchor saved before the reload that started this page, read once. */
let restored: SavedAnchor | null | undefined;

/** The saved anchor if it is this agent's; it is handed out once. */
export function takeRestoredAnchor(agentId: string): SavedAnchor | null {
  if (restored === undefined) {
    const a = consumeRestoredAnchor();
    restored = isSavedAnchor(a) ? a : null;
  }
  if (!restored || restored.agentId !== agentId) return null;
  const a = restored;
  restored = null;
  return a;
}

/** The list's scroll position for an update reload, or null at the bottom. */
export function savedAnchor(agentId: string, v: Virtualizer): SavedAnchor | null {
  if (v.stickToBottom) return null;
  const a = v.anchor();
  return a.id ? { agentId, id: a.id, offset: a.offset } : null;
}
