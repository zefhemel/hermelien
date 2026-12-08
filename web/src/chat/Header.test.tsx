// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Header, moodOf } from "./Header";
import { LOOK_KEY, applyTint, lookOf, readLook, saveLook } from "./look";

let host: HTMLElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  render(null, host);
  host.remove();
  localStorage.clear();
});

const look = { title: "Hermie", color: "hsl(270 68% 58%)", avatar: "", shape: "" };

describe("Header", () => {
  it("shows the bot's name and a live face with its mood", () => {
    act(() => render(<Header look={look} status="(⌐■_■) cogitating…" connection="online" />, host));
    expect(host.querySelector(".title")?.textContent).toBe("Hermie");
    expect(host.querySelector("svg.face")?.classList.contains("is-thinking")).toBe(true);
    expect(host.querySelector(".header-dot")?.getAttribute("aria-label")).toBe("Connected");
    expect(host.querySelector(".status")?.textContent).toBe("");
  });

  it("shows a picture when the bot has one", () => {
    act(() => render(<Header look={{ ...look, avatar: "/api/agents/default/avatar?v=1" }} status="" connection="online" />, host));
    expect(host.querySelector("img.face")?.getAttribute("src")).toBe("/api/agents/default/avatar?v=1");
    expect(host.querySelector("svg.face")).toBeNull();
  });

  it("says when it is offline or still connecting", () => {
    act(() => render(<Header look={look} status="Typing…" connection="offline" />, host));
    expect(host.querySelector(".status")?.textContent).toBe("Offline");
    expect(host.querySelector(".face")?.classList.contains("is-idle")).toBe(true);
    act(() => render(<Header look={look} status="" connection="connecting" />, host));
    expect(host.querySelector(".header")?.classList.contains("is-connecting")).toBe(true);
    expect(host.querySelector(".header-dot")?.getAttribute("aria-label")).toBe("Connecting…");
  });

  it("marks its root with the connection state for e2e", () => {
    for (const c of ["online", "connecting", "offline"] as const) {
      act(() => render(<Header look={look} status="" connection={c} />, host));
      expect(host.querySelector(".header")?.getAttribute("data-connection")).toBe(c);
    }
  });

  it("pill shows needs-you count first", () => {
    const onActivity = vi.fn();
    act(() =>
      render(
        <Header look={look} status="" connection="online" attention={{ needsYou: 1, running: 2 }} onActivity={onActivity} />,
        host,
      ),
    );
    const pill = host.querySelector<HTMLButtonElement>(".activity-pill");
    expect(pill?.textContent).toBe("1 needs you");
    expect(pill?.classList.contains("is-needs-you")).toBe(true);
    act(() => pill!.click());
    expect(onActivity).toHaveBeenCalledTimes(1);

    act(() => render(<Header look={look} status="" connection="online" attention={{ needsYou: 0, running: 2 }} />, host));
    expect(host.querySelector(".activity-pill")?.textContent).toBe("2 running");
    expect(host.querySelector(".activity-pill")?.classList.contains("is-needs-you")).toBe(false);
    act(() => render(<Header look={look} status="" connection="online" attention={{ needsYou: 3, running: 0 }} />, host));
    expect(host.querySelector(".activity-pill")?.textContent).toBe("3 need you");
  });

  it("pill hidden when idle", () => {
    act(() => render(<Header look={look} status="" connection="online" attention={{ needsYou: 0, running: 0 }} />, host));
    expect(host.querySelector(".activity-pill")).toBeNull();
    act(() => render(<Header look={look} status="" connection="online" />, host));
    expect(host.querySelector(".activity-pill")).toBeNull();
  });

  it("maps statuses to moods", () => {
    expect(moodOf("")).toBe("idle");
    expect(moodOf("Typing…")).toBe("typing");
    expect(moodOf("Thinking…")).toBe("thinking");
  });
});

describe("look", () => {
  it("prefers the title, then the profile name", () => {
    const a = { id: "default", name: "default", title: "", avatar: "", status: "", unread: 0 };
    expect(lookOf({ ...a, title: "Hermie", color: "#8b5cf6" })).toEqual({ title: "Hermie", color: "#8b5cf6", avatar: "", shape: "" });
    expect(lookOf(a).title).toBe("default");
    expect(lookOf(undefined).title).toBe("Hermes");
  });

  it("is remembered for the next first paint", () => {
    expect(readLook()).toBeNull();
    saveLook(look);
    expect(readLook()).toEqual(look);
    localStorage.setItem(LOOK_KEY, "{broken");
    expect(readLook()).toBeNull();
  });

  it("tints the app, and clears the tint without a color", () => {
    const el = document.createElement("div");
    applyTint("#8b5cf6", el);
    expect(el.style.getPropertyValue("--bubble-user")).toBe("#8b5cf6");
    applyTint("", el);
    expect(el.style.getPropertyValue("--bubble-user")).toBe("");
  });
});
