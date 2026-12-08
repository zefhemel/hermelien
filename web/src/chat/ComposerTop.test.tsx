// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Message } from "../protocol";
import { pushState } from "../push/client";
import { resetChat, upsert, upsertPrompt } from "../store/chat";
import { ComposerTop } from "./ComposerTop";

vi.mock("../push/api", () => ({ getPushKey: vi.fn(async () => "AQID"), putSubscription: vi.fn(), deleteSubscription: vi.fn() }));

let host: HTMLElement;
beforeEach(() => {
  resetChat();
  localStorage.clear();
  pushState.value = "default";
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  resetChat();
});

const waiting: Message = {
  id: "m1",
  clientId: "c1",
  agentId: "default",
  role: "user",
  text: "and then the garden",
  state: "queued",
  createdAt: "2026-12-09T10:00:00Z",
  canSteer: true,
};

describe("ComposerTop", () => {
  it("renders the up next tray as before", () => {
    act(() => upsert(waiting));
    act(() => render(<ComposerTop agentId="default" agentName="Hermes" online={true} />, host));
    expect(host.querySelector(".upnext")?.textContent).toContain("and then the garden");
    expect(host.querySelector(".push-offer")).toBeNull();
  });

  it("puts the banner above the tray", async () => {
    act(() => upsert(waiting));
    await act(async () => render(<ComposerTop agentId="default" agentName="Hermes" online={true} />, host));
    await act(async () => new Promise((r) => setTimeout(r, 0)));
    await act(async () =>
      upsertPrompt({
        id: "p1",
        agentId: "default",
        kind: "approval",
        state: "open",
        createdAt: "2026-12-09T10:00:01Z",
        messageId: "",
        title: "Hermes wants to water the plants",
        detail: "",
        cautious: false,
        answer: "",
      }),
    );
    const kids = [...host.children].map((e) => e.className);
    expect(kids).toEqual(["push-offer", "upnext"]);
  });
});
