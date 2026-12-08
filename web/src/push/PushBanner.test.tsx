// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Prompt, Task } from "../protocol";
import { resetChat, upsertPrompt, upsertTask } from "../store/chat";
import { pushState } from "./client";
import { forgetPushOnServer, OFFER_KEY } from "./offer";
import { PushBanner } from "./PushBanner";

const { getPushKey } = vi.hoisted(() => ({ getPushKey: vi.fn(async () => "AQID") }));
vi.mock("./api", () => ({ getPushKey, putSubscription: vi.fn(), deleteSubscription: vi.fn() }));

let host: HTMLElement;
let requestPermission: ReturnType<typeof vi.fn>;
beforeEach(() => {
  resetChat();
  localStorage.clear();
  forgetPushOnServer();
  getPushKey.mockClear();
  pushState.value = "default";
  // The browser's prompt is dismissed: permission stays "default".
  requestPermission = vi.fn(async () => "default");
  vi.stubGlobal("Notification", { permission: "default", requestPermission });
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  resetChat();
  localStorage.clear();
  vi.unstubAllGlobals();
});

let n = 0;
function prompt(kind: Prompt["kind"]): Prompt {
  n++;
  return {
    id: `p${n}`,
    agentId: "default",
    kind,
    state: "open",
    createdAt: new Date(Date.UTC(2026, 11, 9, 10, 0, n)).toISOString(),
    messageId: "",
    title: "Hermes asks something",
    detail: "",
    cautious: false,
    answer: "",
  };
}
function task(kind: Task["kind"]): Task {
  n++;
  return {
    id: `t${n}`,
    agentId: "default",
    kind,
    state: "running",
    title: "Sorting the photos",
    summary: "",
    startedAt: new Date(Date.UTC(2026, 11, 9, 10, 0, n)).toISOString(),
    canSteer: false,
    canStop: false,
    messageId: "",
  };
}

async function mount() {
  await act(async () => {
    render(<PushBanner agentId="default" agentName="Hermes" />, host);
    await Promise.resolve();
  });
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0));
  });
}
async function arrive(fn: () => void) {
  await act(async () => fn());
}

const banner = () => host.querySelector<HTMLElement>(".push-offer");
const button = (label: string) =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);

describe("PushBanner", () => {
  it("never shows at launch, and offers when a new question arrives", async () => {
    upsertPrompt(prompt("approval"));
    await mount();
    expect(banner()).toBeNull();
    await arrive(() => upsertPrompt(prompt("question")));
    expect(banner()?.textContent).toContain("Get a notification when Hermes needs you?");
    expect(button("Enable notifications")).toBeTruthy();
    expect(button("Not now")).toBeTruthy();
    expect(getPushKey).toHaveBeenCalledTimes(1);
  });

  it("offers on a new subagent too, not on a new turn", async () => {
    await mount();
    await arrive(() => upsertTask(task("turn")));
    expect(banner()).toBeNull();
    await arrive(() => upsertTask(task("subagent")));
    expect(banner()).not.toBeNull();
  });

  it("asks for permission only on the click, once, and then hides", async () => {
    await mount();
    await arrive(() => upsertPrompt(prompt("question")));
    expect(requestPermission).not.toHaveBeenCalled();
    await act(async () => button("Enable notifications")!.click());
    expect(requestPermission).toHaveBeenCalledTimes(1);
    expect(banner()).toBeNull();
  });

  it("Not now hides it for good", async () => {
    await mount();
    await arrive(() => upsertPrompt(prompt("approval")));
    await act(async () => button("Not now")!.click());
    expect(banner()).toBeNull();
    expect(localStorage.getItem(OFFER_KEY)).toBe("dismissed");
    await arrive(() => upsertPrompt(prompt("question")));
    expect(banner()).toBeNull();
    expect(requestPermission).not.toHaveBeenCalled();
  });

  it("stays away once dismissed, even after a remount", async () => {
    localStorage.setItem(OFFER_KEY, "dismissed");
    await mount();
    await arrive(() => upsertPrompt(prompt("approval")));
    expect(banner()).toBeNull();
  });

  it("shows nothing when notifications are already allowed", async () => {
    pushState.value = "granted";
    await mount();
    await arrive(() => upsertPrompt(prompt("approval")));
    expect(banner()).toBeNull();
  });

  it("shows nothing when push is off on the server", async () => {
    getPushKey.mockRejectedValueOnce(new Error("Notifications are off"));
    await mount();
    await arrive(() => upsertPrompt(prompt("approval")));
    expect(banner()).toBeNull();
  });
});
