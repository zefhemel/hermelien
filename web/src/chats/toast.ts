// A short note at the bottom of the screen ("Chat archived", "Link copied").
// Put straight into the page, not rendered by ChatView: it outlives the
// banner that shows it (a closed chat's banner goes at once), and ChatView,
// on the first screen, gets no slot for it. One live region, made once and
// kept, whose text is set: a screen reader announces a change to a region
// it already knows, not a new element born with its text. Hidden while
// empty (chats.css).

/** How long a toast stays. */
export const TOAST_MS = 3000;

let region: HTMLElement | undefined;
let timer: ReturnType<typeof setTimeout> | undefined;

export function toast(text: string, ms = TOAST_MS): void {
  if (!region) {
    region = document.createElement("div");
    region.className = "chat-toast";
    region.setAttribute("role", "status");
  }
  // Back in the page if something took it out.
  if (!region.isConnected) document.body.append(region);
  const el = region;
  el.textContent = text;
  clearTimeout(timer);
  timer = setTimeout(() => (el.textContent = ""), ms);
}
