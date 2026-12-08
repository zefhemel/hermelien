// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PUSH_OFF_KEY, pushState, type PushSupport } from "./client";
import { forgetPushOnServer } from "./offer";
import { NotificationsRow } from "./NotificationsRow";

const { getPushKey, enablePush, disablePush } = vi.hoisted(() => ({
  getPushKey: vi.fn(async () => "AQID"),
  enablePush: vi.fn(async () => "granted"),
  disablePush: vi.fn(async () => {}),
}));
vi.mock("./api", () => ({ getPushKey, putSubscription: vi.fn(), deleteSubscription: vi.fn() }));
vi.mock("./client", async (orig) => ({ ...(await orig<typeof import("./client")>()), enablePush, disablePush }));

let host: HTMLElement;
beforeEach(() => {
  localStorage.clear();
  forgetPushOnServer();
  getPushKey.mockClear();
  enablePush.mockClear();
  disablePush.mockClear();
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  localStorage.clear();
});

async function show(support: PushSupport) {
  pushState.value = support;
  await act(async () => {
    render(<NotificationsRow />, host);
  });
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0));
  });
}

const row = () => host.querySelector<HTMLElement>(".push-row");
const toggle = () => host.querySelector<HTMLButtonElement>("[role='switch']");

describe("NotificationsRow", () => {
  it("is hidden where push can't work", async () => {
    await show("unsupported");
    expect(row()).toBeNull();
    expect(getPushKey).not.toHaveBeenCalled();
  });

  it("is hidden when push is off on the server", async () => {
    getPushKey.mockRejectedValueOnce(new Error("Notifications are off"));
    await show("default");
    expect(row()).toBeNull();
  });

  it("asks for the Home Screen app on iOS in Safari", async () => {
    await show("needs-install");
    expect(row()?.textContent).toContain("Notifications");
    expect(row()?.textContent).toContain("Add Hermelien to your Home Screen to get notifications.");
    expect(toggle()).toBeNull();
  });

  it("says blocked, with a disabled switch, when denied", async () => {
    await show("denied");
    expect(row()?.textContent).toContain("Blocked in your browser's settings.");
    expect(toggle()?.disabled).toBe(true);
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
  });

  it("is off before asking; turning it on enables push once", async () => {
    await show("default");
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(toggle()?.disabled).toBe(false);
    await act(async () => toggle()!.click());
    expect(enablePush).toHaveBeenCalledTimes(1);
    expect(disablePush).not.toHaveBeenCalled();
  });

  it("is on when allowed; turning it off disables push once", async () => {
    await show("granted");
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    await act(async () => toggle()!.click());
    expect(disablePush).toHaveBeenCalledTimes(1);
    expect(enablePush).not.toHaveBeenCalled();
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
  });

  it("is off when allowed but turned off on this device", async () => {
    localStorage.setItem(PUSH_OFF_KEY, "1");
    await show("granted");
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    await act(async () => toggle()!.click());
    expect(enablePush).toHaveBeenCalledTimes(1);
  });
});
