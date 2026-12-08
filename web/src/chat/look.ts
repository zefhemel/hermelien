// An agent's look: its title, tint color and picture. The last one seen is
// kept in localStorage so the very first paint (before scripts and IndexedDB
// load, see the inline script in index.html) already shows the right name and
// color instead of a placeholder that is then swapped out.

import type { Agent } from "../protocol";

export interface Look {
  title: string;
  /** CSS color, or "" for the app's default. */
  color: string;
  /** Picture URL, or "" to draw the face. */
  avatar: string;
  /** Face shape, or "" for the default. */
  shape: string;
}

/** Must match the inline script in index.html. */
export const LOOK_KEY = "hermelien:look";

/** The name to show: the bot's title, else its profile name, else "Hermes". */
export function lookOf(agent: Agent | undefined): Look {
  return {
    title: agent?.title || agent?.name || "Hermes",
    color: agent?.color ?? "",
    avatar: agent?.avatar ?? "",
    shape: agent?.shape ?? "",
  };
}

export function readLook(): Look | null {
  try {
    const v = JSON.parse(localStorage.getItem(LOOK_KEY) ?? "null") as Partial<Look> | null;
    if (!v || typeof v.title !== "string") return null;
    return { title: v.title, color: typeof v.color === "string" ? v.color : "", avatar: typeof v.avatar === "string" ? v.avatar : "", shape: typeof v.shape === "string" ? v.shape : "" };
  } catch {
    return null;
  }
}

export function saveLook(look: Look): void {
  try {
    const s = JSON.stringify(look);
    if (localStorage.getItem(LOOK_KEY) !== s) localStorage.setItem(LOOK_KEY, s);
  } catch {
    // Storage unavailable (private mode): the first paint just uses defaults.
  }
}

/**
 * Colors the app with the bot's tint: your bubbles, the send button, links,
 * the typing dots and the face. Without a (valid) tint the stylesheet's
 * neutral palette stays. Keep in step with the inline script in index.html.
 */
export function applyTint(color: string, el: HTMLElement = document.documentElement): void {
  const ok = color !== "" && typeof CSS !== "undefined" && CSS.supports?.("color", color);
  for (const [prop, value] of Object.entries(tintVars(color))) {
    if (ok) el.style.setProperty(prop, value);
    else el.style.removeProperty(prop);
  }
}

export function tintVars(color: string): Record<string, string> {
  return {
    "--tint": color,
    "--accent": color,
    "--accent-ink": "#fff",
    "--bubble-user": color,
    "--bubble-user-ink": "#fff",
  };
}
