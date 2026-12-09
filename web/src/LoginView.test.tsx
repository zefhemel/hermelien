// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { LoginView } from "./LoginView";
import { login } from "./login";
import { fetchSession, needsLogin, session } from "./server";

let host: HTMLElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  render(null, host);
  host.remove();
  needsLogin.value = false;
  session.value = null;
});

async function flush() {
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0));
  });
}

function type(el: HTMLInputElement, value: string) {
  act(() => {
    el.value = value;
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

const field = (name: string) => host.querySelector<HTMLInputElement>(`input[name=${name}]`)!;
const button = () => host.querySelector<HTMLButtonElement>("button[type=submit]")!;
const submit = () => act(() => void host.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true })));

describe("LoginView", () => {
  it("logs in with what was typed, then hands over", async () => {
    const api = { login: vi.fn(async () => {}) };
    const onLoggedIn = vi.fn();
    act(() => render(<LoginView onLoggedIn={onLoggedIn} api={api} />, host));
    expect(host.querySelector("h1")?.textContent).toBe("Hermelien");
    expect(host.querySelector(".face")).not.toBeNull();
    expect(field("password").type).toBe("password");
    expect(field("username").getAttribute("autocomplete")).toBe("username");
    expect(button().disabled).toBe(true);
    type(field("username"), "zef");
    type(field("password"), "s3cret");
    expect(button().disabled).toBe(false);
    submit();
    await flush();
    expect(api.login).toHaveBeenCalledWith("zef", "s3cret");
    expect(onLoggedIn).toHaveBeenCalledOnce();
  });

  it("shows the server's error and clears the password", async () => {
    const api = { login: vi.fn(async () => Promise.reject(new Error("Wrong username or password."))) };
    const onLoggedIn = vi.fn();
    act(() => render(<LoginView onLoggedIn={onLoggedIn} api={api} />, host));
    type(field("username"), "zef");
    type(field("password"), "nope");
    submit();
    await flush();
    expect(host.querySelector("[role=alert]")?.textContent).toBe("Wrong username or password.");
    expect(field("password").value).toBe("");
    expect(onLoggedIn).not.toHaveBeenCalled();
  });
});

function respond(status: number, body: unknown) {
  return vi.fn(async () => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));
}

describe("server session API", () => {
  it("asks for a login when the server has one and we have no session", async () => {
    const f = respond(200, { auth: true, authenticated: false });
    expect(await fetchSession(f as unknown as typeof fetch)).toEqual({ auth: true, authenticated: false });
    expect(needsLogin.value).toBe(true);
  });

  it("doesn't when the login is off or we're logged in, or the server is unreachable", async () => {
    await fetchSession(respond(200, { auth: false, authenticated: true }) as unknown as typeof fetch);
    await fetchSession(respond(200, { auth: true, authenticated: true }) as unknown as typeof fetch);
    expect(await fetchSession((async () => Promise.reject(new TypeError("offline"))) as unknown as typeof fetch)).toBeNull();
    expect(needsLogin.value).toBe(false);
    expect(session.value).toEqual({ auth: true, authenticated: true });
  });

  it("passes the server's message on a failed login", async () => {
    const f = respond(429, { error: "Too many attempts. Try again in a moment." });
    await expect(login("zef", "x", f as unknown as typeof fetch)).rejects.toThrow("Too many attempts");
    const [, init] = f.mock.calls[0] as unknown as [string, RequestInit];
    expect(init.method).toBe("POST");
    expect(JSON.parse(String(init.body))).toEqual({ username: "zef", password: "x" });
  });
});
