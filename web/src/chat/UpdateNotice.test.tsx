// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { VersionInfo } from "../serverVersion";
import type { ConnectionState } from "../store/chat";
import { cardModule } from "./lazyCards";
import { UPDATE_TIMEOUT_MS, UpdateNotice, useServerUpdate, type UpdateApi } from "./UpdateNotice";

// The confirmation and what follows it (UpdatePop) come with the cards chunk.
beforeAll(async () => {
  cardModule.value = await import("./cards");
});

let host: HTMLElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  render(null, host);
  host.remove();
  vi.useRealTimers();
});

function Harness({ connection, api }: { connection: ConnectionState; api: UpdateApi }) {
  const update = useServerUpdate(connection, api);
  return <UpdateNotice update={update} connection={connection} />;
}

async function flush() {
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0));
  });
}

const available: VersionInfo = {
  version: "aaaaaaa",
  latest: { version: "bbbbbbb", publishedAt: "2026-12-08T10:00:00Z" },
  updateAvailable: true,
};
const updated: VersionInfo = { version: "bbbbbbb", latest: available.latest, updateAvailable: false };

function fakeApi(first: VersionInfo) {
  let current = first;
  const api = {
    fetchVersion: vi.fn(async () => current),
    startUpgrade: vi.fn(async () => "bbbbbbb"),
  };
  return { api, set: (v: VersionInfo) => (current = v) };
}

const click = (el: Element | null | undefined) => act(() => void (el as HTMLElement).click());
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === text);

describe("UpdateNotice", () => {
  it("shows nothing when up to date", async () => {
    const { api } = fakeApi(updated);
    act(() => render(<Harness connection="online" api={api} />, host));
    await flush();
    expect(host.textContent).toBe("");
  });

  it("offers the update, confirms, and shows Updating… until the new version is back", async () => {
    const { api, set } = fakeApi(available);
    act(() => render(<Harness connection="online" api={api} />, host));
    await flush();
    const pill = host.querySelector(".update-pill");
    expect(pill?.textContent).toBe("Update available");

    click(pill);
    expect(host.querySelector("[role=dialog]")?.textContent).toContain("Update Hermelien to bbbbbbb?");
    click(button("Not now"));
    expect(host.querySelector("[role=dialog]")).toBeNull();
    expect(api.startUpgrade).not.toHaveBeenCalled();

    click(host.querySelector(".update-pill"));
    click(button("Update"));
    await flush();
    expect(api.startUpgrade).toHaveBeenCalledOnce();
    expect(host.querySelector(".update-pill.is-updating")?.textContent).toBe("Updating…");

    // The server restarts: the socket drops and comes back.
    act(() => render(<Harness connection="offline" api={api} />, host));
    expect(host.textContent).toBe("Updating…");
    set(updated);
    act(() => render(<Harness connection="online" api={api} />, host));
    await flush();
    expect(host.textContent).toBe("");
  });

  it("loads the confirmation with the cards chunk when the pill is tapped", async () => {
    const loaded = cardModule.value;
    cardModule.value = null;
    try {
      const { api } = fakeApi(available);
      act(() => render(<Harness connection="online" api={api} />, host));
      await flush();
      click(host.querySelector(".update-pill"));
      await vi.waitFor(() => expect(cardModule.value).not.toBeNull());
      await flush();
      expect(host.querySelector("[role=dialog]")?.textContent).toContain("Update Hermelien to bbbbbbb?");
    } finally {
      cardModule.value = loaded;
    }
  });

  it("says so when the update fails", async () => {
    const { api } = fakeApi(available);
    api.startUpgrade.mockRejectedValueOnce(new Error("The update failed: checksum mismatch"));
    act(() => render(<Harness connection="online" api={api} />, host));
    await flush();
    click(host.querySelector(".update-pill"));
    click(button("Update"));
    await flush();
    expect(host.querySelector("[role=alert]")?.textContent).toContain("checksum mismatch");
    click(button("OK"));
    expect(host.querySelector(".update-pill")?.textContent).toBe("Update available");
  });

  it("gives up waiting if the new version never shows up", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const { api } = fakeApi(available);
    act(() => render(<Harness connection="online" api={api} />, host));
    await flush();
    click(host.querySelector(".update-pill"));
    click(button("Update"));
    await flush();
    await act(async () => {
      vi.advanceTimersByTime(UPDATE_TIMEOUT_MS + 1);
    });
    expect(host.querySelector("[role=alert]")?.textContent).toContain("didn't finish");
  });

  it("hides the offer while offline", async () => {
    const { api } = fakeApi(available);
    act(() => render(<Harness connection="online" api={api} />, host));
    await flush();
    act(() => render(<Harness connection="offline" api={api} />, host));
    expect(host.querySelector(".update-pill")).toBeNull();
  });

  it("checks again on reconnect", async () => {
    const { api } = fakeApi(updated);
    act(() => render(<Harness connection="online" api={api} />, host));
    await flush();
    const n = api.fetchVersion.mock.calls.length;
    act(() => render(<Harness connection="connecting" api={api} />, host));
    act(() => render(<Harness connection="online" api={api} />, host));
    await flush();
    expect(api.fetchVersion.mock.calls.length).toBe(n + 1);
  });
});
