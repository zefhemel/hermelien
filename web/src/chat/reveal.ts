// Paced reveal of streaming text. Hermes sends small deltas (3–7 chars) every
// ~15 ms but stalls for up to ~800 ms at times, so painting each delta as it
// lands looks jittery. Instead the visible length chases the received length
// with an exponential ease: a burst spreads over a few frames, a steady stream
// shows at the rate it arrives (about REVEAL_TAU_MS behind), and a stall just
// lets the reveal catch up and wait.

/** Time constant of the catch-up ease. Steady-state lag is roughly this long. */
export const REVEAL_TAU_MS = 110;
/** A backlog this large (reopened mid-reply, a replay) is shown at once. */
export const SNAP_CHARS = 3000;

/**
 * Next visible length, given the visible length, the received text and the
 * time since the last frame. Never splits a surrogate pair.
 */
export function revealStep(shown: number, target: string, dtMs: number): number {
  const total = target.length;
  if (shown >= total || shown < 0) return total;
  const backlog = total - shown;
  if (backlog > SNAP_CHARS) return total;
  const dt = Math.max(0, Math.min(dtMs, 100)); // a long frame (tab hidden) is not a reason to dump text
  let next = shown + Math.max(1, Math.ceil(backlog * (1 - Math.exp(-dt / REVEAL_TAU_MS))));
  if (next >= total) return total;
  const c = target.charCodeAt(next - 1);
  if (c >= 0xd800 && c <= 0xdbff) next++; // keep a surrogate pair together
  return Math.min(next, total);
}
