// A short note at the bottom of the screen ("Chat archived", "Link copied").
// Put straight into the page, not rendered by ChatView: it outlives the
// banner that shows it (a closed chat's banner goes at once), and ChatView,
// on the first screen, gets no slot for it.

/** How long a toast stays. */
export const TOAST_MS = 3000;

export function toast(text: string, ms = TOAST_MS): void {
  const el = document.createElement("div");
  el.className = "chat-toast";
  el.setAttribute("role", "status");
  el.textContent = text;
  document.body.append(el);
  setTimeout(() => el.remove(), ms);
}
