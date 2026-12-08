import { afterEach, describe, expect, it } from "vitest";
import { apiFetch, needsLogin } from "./api";

const reply = (status: number, body?: string) => async () => new Response(body ?? null, { status });

afterEach(() => {
  needsLogin.value = false;
});

describe("apiFetch", () => {
  it("returns the JSON body, or undefined without one", async () => {
    expect(await apiFetch<{ a: number }>("/x", { fetch: reply(200, '{"a":1}') })).toEqual({ a: 1 });
    expect(await apiFetch<unknown>("/x", { fetch: reply(204) })).toBeUndefined();
  });

  it("throws the body's error, else the fallback with the status", async () => {
    await expect(apiFetch("/x", { fetch: reply(400, '{"error":"Bad title."}') })).rejects.toThrow("Bad title.");
    await expect(apiFetch("/x", { fetch: reply(500, "oops"), fallback: "Couldn't save" })).rejects.toThrow(
      "Couldn't save (HTTP 500).",
    );
    expect(needsLogin.value).toBe(false);
  });

  it("notes a 401 as a missing login", async () => {
    await expect(apiFetch("/x", { fetch: reply(401) })).rejects.toThrow();
    expect(needsLogin.value).toBe(true);
  });
});
