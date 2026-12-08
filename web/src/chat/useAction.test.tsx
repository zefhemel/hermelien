// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { SyncError } from "../sync/actions";
import { OFFLINE_COPY } from "./copy";
import { useAction, type Action } from "./useAction";

let host: HTMLElement;
let action: Action;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  render(null, host);
  host.remove();
});

function Probe() {
  action = useAction();
  return <p>{`${action.pending ?? "-"}|${action.error ?? "-"}`}</p>;
}

const mount = () => act(() => render(<Probe />, host));
const shown = () => host.textContent;

function deferred() {
  let resolve!: () => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<void>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

describe("useAction", () => {
  it("marks the key pending until the action settles", async () => {
    mount();
    const d = deferred();
    let done: Promise<void> = Promise.resolve();
    act(() => {
      done = action.run("send", () => d.promise, "Nope.");
    });
    expect(shown()).toBe("send|-");
    await act(async () => {
      d.resolve();
      await done;
    });
    expect(shown()).toBe("-|-");
  });

  it("shows the error copy, or the fallback, when the action fails", async () => {
    mount();
    await act(() => action.run("a", () => Promise.reject(new Error("Bad things")), "Nope."));
    expect(shown()).toBe("-|Bad things");
    await act(() => action.run("a", () => Promise.reject(new SyncError("offline")), "Nope."));
    expect(shown()).toBe(`-|${OFFLINE_COPY}`);
    await act(() => action.run("a", () => Promise.reject("??"), "Nope."));
    expect(shown()).toBe("-|Nope.");
  });

  it("clears the last error when a new action starts", async () => {
    mount();
    await act(() => action.run("a", () => Promise.reject(new Error("Bad things")), "Nope."));
    const d = deferred();
    act(() => {
      void action.run("b", () => d.promise, "Nope.");
    });
    expect(shown()).toBe("b|-");
    await act(async () => d.resolve());
  });

  it("leaves a newer action pending when an older one settles", async () => {
    mount();
    const first = deferred();
    const second = deferred();
    act(() => {
      void action.run("stop", () => first.promise, "Nope.");
      void action.run("steer", () => second.promise, "Nope.");
    });
    await act(async () => first.resolve());
    expect(shown()).toBe("steer|-");
    await act(async () => second.resolve());
    expect(shown()).toBe("-|-");
  });

  it("keeps an older action pending when a newer one settles first", async () => {
    mount();
    const first = deferred();
    const second = deferred();
    act(() => {
      void action.run("save", () => first.promise, "Nope.");
      void action.run("picture", () => second.promise, "Nope.");
    });
    expect(shown()).toBe("picture|-");
    expect(action.isPending("save")).toBe(true);
    expect(action.isPending("picture")).toBe(true);
    await act(async () => second.resolve());
    expect(shown()).toBe("save|-");
    expect(action.isPending("save")).toBe(true);
    expect(action.isPending("picture")).toBe(false);
    await act(async () => first.resolve());
    expect(shown()).toBe("-|-");
    expect(action.isPending("save")).toBe(false);
  });

  it("does nothing after unmount", async () => {
    mount();
    const d = deferred();
    const run = action.run;
    let done: Promise<void> = Promise.resolve();
    act(() => {
      done = run("a", () => d.promise, "Nope.");
    });
    act(() => render(null, host));
    d.reject(new Error("late"));
    await expect(done).resolves.toBeUndefined();
    let called = false;
    await run("b", async () => {
      called = true;
    }, "Nope.");
    expect(called).toBe(false);
  });
});
