// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Message, MessageState, QueueAction } from "../protocol";
import { resetChat, upsert } from "../store/chat";
import type { Requests } from "../sync/actions";
import { ConnectionContext } from "./ConnectionContext";
import { UpNextTray } from "./UpNextTray";

let host: HTMLElement;
beforeEach(() => {
  resetChat();
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  resetChat();
});

let n = 0;
function waiting(text: string, o: Partial<Message> = {}): Message {
  n++;
  const m: Message = {
    id: `m${n}`,
    clientId: `c${n}`,
    agentId: "default",
    role: "user",
    text,
    state: "queued" as MessageState,
    createdAt: new Date(Date.UTC(2026, 11, 8, 10, 0, n)).toISOString(),
    canSteer: true,
    ...o,
  };
  act(() => upsert(m));
  return m;
}

type OnAction = (m: Message, a: QueueAction) => Promise<void>;
function show(online = true, onAction: OnAction = () => Promise.resolve()) {
  const spy = vi.fn<OnAction>(onAction);
  act(() => render(<UpNextTray agentId="default" online={online} onAction={spy} />, host));
  return spy;
}

const tray = () => host.querySelector<HTMLElement>(".upnext");
const rows = () => [...host.querySelectorAll<HTMLElement>(".upnext-row")];
const steerIn = (row: Element) =>
  [...row.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "Steer");
const trashIn = (row: Element) => row.querySelector<HTMLButtonElement>("button[aria-label='Delete']");
const click = async (el: Element | null | undefined) => {
  if (!el) throw new Error("no such element");
  await act(async () => (el as HTMLElement).click());
};

describe("UpNextTray", () => {
  it("renders nothing with no waiting messages", () => {
    waiting("done already", { state: "complete" });
    show();
    expect(host.innerHTML).toBe("");
  });

  it("shows one waiting message with its pill and trash", async () => {
    const m = waiting("Actually, April");
    const onAction = show();
    expect(rows()).toHaveLength(1);
    const row = rows()[0];
    expect(row.querySelector(".upnext-text")?.textContent).toBe("Actually, April");
    expect(tray()?.textContent).toContain("Up next, after this reply");
    expect(tray()?.textContent).not.toContain("more");
    expect(steerIn(row)).toBeDefined();
    expect(trashIn(row)).not.toBeNull();
    expect(trashIn(row)!.querySelector("svg")).not.toBeNull();

    await click(steerIn(row));
    expect(onAction).toHaveBeenCalledWith(expect.objectContaining({ id: m.id }), "steer");
  });

  it("trash deletes at once, without asking", async () => {
    const m = waiting("never mind");
    const onAction = show();
    await click(trashIn(rows()[0]));
    expect(onAction).toHaveBeenCalledWith(expect.objectContaining({ id: m.id }), "cancel");
    expect(host.innerHTML).toBe("");
  });

  it("hides Steer when Hermes doesn't offer it, but keeps trash", () => {
    waiting("a photo", { canSteer: false });
    show();
    expect(steerIn(rows()[0])).toBeUndefined();
    expect(trashIn(rows()[0])).not.toBeNull();
  });

  it("lists every waiting message, oldest first, each with its own Steer and trash", () => {
    waiting("first");
    waiting("second");
    waiting("third");
    show();
    expect(rows().map((r) => r.querySelector(".upnext-text")?.textContent)).toEqual(["first", "second", "third"]);
    for (const r of rows()) {
      expect(steerIn(r)).toBeDefined();
      expect(trashIn(r)).not.toBeNull();
    }
    // Only the first carries the clock and the subline; nothing folds.
    expect(rows()[0].querySelector(".upnext-icon svg")).not.toBeNull();
    expect(rows()[1].querySelector(".upnext-icon svg")).toBeNull();
    expect(tray()?.textContent?.match(/Up next, after this reply/g)).toHaveLength(1);
    expect(tray()?.textContent).not.toContain("more");
    expect(host.querySelector("[aria-expanded]")).toBeNull();
  });

  it("a row being steered shows Steering… instead of the pill", () => {
    waiting("go left", { state: "steering" });
    show();
    const row = rows()[0];
    expect(row.textContent).toContain("Steering…");
    expect(steerIn(row)).toBeUndefined();
  });

  it("offline disables Steer and trash", () => {
    waiting("later");
    show(false);
    const row = rows()[0];
    expect(steerIn(row)!.disabled).toBe(true);
    expect(trashIn(row)!.disabled).toBe(true);
  });

  it("a send the server hasn't listed yet can't be steered or deleted", () => {
    // The optimistic copy: its id is still its clientId.
    waiting("just sent", { id: "c-opt", clientId: "c-opt", canSteer: undefined });
    show();
    const row = rows()[0];
    expect(row.querySelector(".upnext-text")?.textContent).toBe("just sent");
    expect(steerIn(row)).toBeUndefined();
    expect(trashIn(row)!.disabled).toBe(true);
  });

  it("a refused steer shows why and brings the pill back", async () => {
    waiting("too late");
    show(true, () => Promise.reject(new Error("It can't take that right now.")));
    await click(steerIn(rows()[0]));
    expect(host.querySelector("[role=alert]")?.textContent).toBe("It can't take that right now.");
    expect(rows()[0].textContent).not.toContain("Steering…");
    expect(steerIn(rows()[0])).toBeDefined();
  });

  it("holds Steering… from the tap until the server's copy changes, and shows the pill if it comes back", async () => {
    const m = waiting("go left");
    show(); // the ack resolves at once, before any upsert
    await click(steerIn(rows()[0]));
    expect(rows()[0].textContent).toContain("Steering…");
    expect(steerIn(rows()[0])).toBeUndefined();
    act(() => upsert({ ...m, state: "steering", canSteer: false }));
    expect(rows()[0].textContent).toContain("Steering…");
    // The turn never took it: back in the queue, steerable again.
    act(() => upsert({ ...m, state: "queued", canSteer: true }));
    expect(rows()[0].textContent).not.toContain("Steering…");
    expect(steerIn(rows()[0])).toBeDefined();
  });

  it("a second steer's hold outlives the first steer's safety timer", async () => {
    vi.useFakeTimers();
    try {
      const m = waiting("go left");
      show();
      await click(steerIn(rows()[0]));
      // Back in the queue (the turn never took it), then steered again.
      act(() => upsert({ ...m, state: "steering", canSteer: false }));
      act(() => upsert({ ...m, state: "queued", canSteer: true }));
      await act(async () => {
        vi.advanceTimersByTime(6000);
      });
      await click(steerIn(rows()[0]));
      expect(rows()[0].textContent).toContain("Steering…");
      // The first hold's timer fires: the second hold stays.
      await act(async () => {
        vi.advanceTimersByTime(5000);
      });
      expect(rows()[0].textContent).toContain("Steering…");
      // Its own timer ends it if the server never reports a change.
      await act(async () => {
        vi.advanceTimersByTime(6000);
      });
      expect(steerIn(rows()[0])).toBeDefined();
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows Hermes's refusal carried by the ack (the store's own queueAction)", async () => {
    waiting("go right");
    const conn = { request: async () => "started" } as unknown as Requests;
    act(() =>
      render(
        <ConnectionContext.Provider value={conn}>
          <UpNextTray agentId="default" online={true} />
        </ConnectionContext.Provider>,
        host,
      ),
    );
    await click(steerIn(rows()[0]));
    await act(async () => {});
    expect(host.querySelector("[role=alert]")?.textContent).toBe("It already started.");
    expect(steerIn(rows()[0])).toBeDefined();
  });

  it("shows a refusal under the tray", async () => {
    waiting("too late");
    show(true, () => Promise.reject(new Error("It already started.")));
    await click(trashIn(rows()[0]));
    const alert = host.querySelector("[role=alert]");
    expect(alert?.textContent).toBe("It already started.");
    // The row comes back: the refusal left it queued.
    expect(rows()).toHaveLength(1);
  });
});
