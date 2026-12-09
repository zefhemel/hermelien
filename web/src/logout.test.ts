// @vitest-environment happy-dom
import "fake-indexeddb/auto";
import { afterEach, expect, it, vi } from "vitest";
import { LOOK_KEY } from "./chat/look";
import { logOut } from "./logout";
import { openDB, setMeta } from "./store/db";
import type { Connection } from "./sync/connection";

afterEach(() => vi.unstubAllGlobals());

it("logs out, even offline, then forgets this device's copy and reloads", async () => {
  for (const answer of [() => Promise.resolve(new Response(null, { status: 204 })), () => Promise.reject(new TypeError("offline"))]) {
    const fetch = vi.fn(answer);
    vi.stubGlobal("fetch", fetch);
    const reload = vi.fn();
    vi.stubGlobal("location", { reload });
    const db = await openDB();
    await setMeta(db, "lastAgent", "a");
    localStorage.setItem(LOOK_KEY, "{}");
    const conn = { close: vi.fn() } as unknown as Connection;
    await logOut(conn, db);
    expect(fetch).toHaveBeenCalledWith("/api/logout", { method: "POST" });
    expect(conn.close).toHaveBeenCalled();
    expect(localStorage.getItem(LOOK_KEY)).toBeNull();
    expect(reload).toHaveBeenCalled();
    const fresh = await openDB();
    expect(await fresh.get("meta", "lastAgent")).toBeUndefined();
    fresh.close();
  }
});
