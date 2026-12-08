/** An ISO time in ms since the epoch; 0 when missing or unparsable. */
export function timeOf(iso: string | undefined): number {
  const t = iso ? Date.parse(iso) : NaN;
  return Number.isFinite(t) ? t : 0;
}
