// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { BotSheet, changes } from "./BotSheet";
import { Sheet } from "./Sheet";
import type { BotSettings } from "./botApi";

let host: HTMLElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  render(null, host);
  host.remove();
});

const settings: BotSettings = {
  title: "Hermie",
  color: "hsl(270 68% 58%)",
  shape: "",
  description: "Helps around the house",
  soul: "You are Hermie.",
  picture: false,
};
const look = { title: "Hermie", color: "hsl(270 68% 58%)", avatar: "", shape: "" };

async function flush() {
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0));
  });
}

function setup(online = true) {
  const api = {
    get: vi.fn(async () => settings),
    update: vi.fn(async (_id: string, u: object) => ({ ...settings, ...u })),
    setPicture: vi.fn(async () => {}),
    prepare: vi.fn(async (b: Blob) => b),
  };
  const onClose = vi.fn();
  act(() => render(<BotSheet agentId="default" look={look} online={online} onClose={onClose} api={api} />, host));
  return { api, onClose };
}

const input = (sel: string) => host.querySelector<HTMLInputElement & HTMLTextAreaElement>(sel)!;
const saveBtn = () => host.querySelector<HTMLButtonElement>(".sheet-btn.is-primary")!;

function type(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  act(() => {
    el.value = value;
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("BotSheet", () => {
  it("loads the settings and saves only what changed", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const { api, onClose } = setup();
    await flush();
    expect(api.get).toHaveBeenCalledWith("default");
    expect(input("textarea.soul").value).toBe("You are Hermie.");
    expect(saveBtn().disabled).toBe(true); // nothing changed yet

    type(input('input[type="text"]'), "Hermes Jr");
    type(input("textarea.soul"), "You are Hermes Jr. Be brief.");
    act(() => host.querySelectorAll<HTMLButtonElement>(".shape-pick")[4].click()); // cloud
    expect(saveBtn().disabled).toBe(false);
    act(() => saveBtn().click());
    await flush();
    expect(api.update).toHaveBeenCalledWith("default", {
      title: "Hermes Jr",
      shape: "cloud",
      soul: "You are Hermes Jr. Be brief.",
    });
    expect(api.setPicture).not.toHaveBeenCalled();
    vi.advanceTimersByTime(300);
    expect(onClose).toHaveBeenCalled();
    vi.useRealTimers();
  });

  it("won't save an empty name, or while offline", async () => {
    setup(false);
    await flush();
    type(input('input[type="text"]'), "New name");
    expect(saveBtn().disabled).toBe(true);
    expect(host.querySelector(".sheet-note")?.textContent).toContain("offline");
    render(null, host);
    setup(true);
    await flush();
    type(input('input[type="text"]'), "  ");
    expect(saveBtn().disabled).toBe(true);
  });

  it("shows why saving failed and stays open", async () => {
    const { api, onClose } = setup();
    api.update.mockRejectedValueOnce(new Error("The bot was changed elsewhere; try again"));
    await flush();
    type(input('input[type="text"]'), "X");
    act(() => saveBtn().click());
    await flush();
    expect(host.querySelector(".sheet-error")?.textContent).toContain("changed elsewhere");
    expect(onClose).not.toHaveBeenCalled();
  });
});

describe("BotSheet save in flight", () => {
  it("stays Saving… while a photo is picked during the save", async () => {
    const { api } = setup();
    let finishSave!: () => void;
    api.update.mockImplementationOnce(
      (_id: string, u: object) => new Promise((res) => (finishSave = () => res({ ...settings, ...u }))),
    );
    await flush();
    type(input('input[type="text"]'), "X");
    act(() => saveBtn().click());
    expect(saveBtn().textContent).toBe("Saving…");
    const photo = input('input[type="file"]');
    Object.defineProperty(photo, "files", { value: [new Blob(["png"], { type: "image/png" })], configurable: true });
    await act(async () => {
      photo.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(api.prepare).toHaveBeenCalled();
    expect(saveBtn().textContent).toBe("Saving…");
    expect(saveBtn().disabled).toBe(true);
    await act(async () => finishSave());
    await flush();
  });
});

describe("BotSheet Escape", () => {
  it("closes only the top sheet", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const api = {
      get: vi.fn(async () => settings),
      update: vi.fn(async () => settings),
      setPicture: vi.fn(async () => {}),
      prepare: vi.fn(async (b: Blob) => b),
    };
    const botClose = vi.fn();
    const topClose = vi.fn();
    act(() =>
      render(
        <>
          <BotSheet agentId="default" look={look} online onClose={botClose} api={api} />
          <Sheet title="On top" onClose={topClose} />
        </>,
        host,
      ),
    );
    await flush();
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    });
    vi.advanceTimersByTime(300);
    expect(topClose).toHaveBeenCalledOnce();
    expect(botClose).not.toHaveBeenCalled();
    vi.useRealTimers();
  });
});

describe("BotSheet logout", () => {
  it("offers Log out only when the server has a login", async () => {
    const { api } = setup();
    await flush();
    expect([...host.querySelectorAll("button")].some((b) => b.textContent === "Log out")).toBe(false);
    const onLogout = vi.fn();
    act(() =>
      render(<BotSheet agentId="default" look={look} online onClose={() => {}} onLogout={onLogout} api={api} />, host),
    );
    // Logging out is in this chunk: nothing to load when it's tapped.
    const fetch = vi.fn(async () => new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetch);
    const reload = vi.fn();
    vi.stubGlobal("location", { reload });
    const btn = [...host.querySelectorAll("button")].find((b) => b.textContent === "Log out")!;
    act(() => btn.click());
    await vi.waitFor(() => expect(reload).toHaveBeenCalled());
    expect(fetch).toHaveBeenCalledWith("/api/logout", { method: "POST" });
    // It closed the connection and the cache (main.tsx) before forgetting them.
    expect(onLogout).toHaveBeenCalledOnce();
    vi.unstubAllGlobals();
  });
});

describe("changes", () => {
  it("lists the changed fields only", () => {
    expect(changes(settings, { ...settings })).toEqual({});
    expect(changes(settings, { ...settings, color: "", description: "x" })).toEqual({ color: "", description: "x" });
  });
});
