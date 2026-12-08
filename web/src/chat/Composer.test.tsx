// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Composer, composerFocused, composerHasText, composerText, resetInputMode } from "./Composer";
import { viewportState } from "./viewport";

const setKeyboard = (keyboard: number) => {
  viewportState.value = { ...viewportState.value, keyboard };
};

let host: HTMLElement;
let sent: string[];

function mockPointer(coarse: boolean) {
  vi.stubGlobal("matchMedia", (q: string) => ({
    matches: q.includes("coarse") ? coarse : false,
    media: q,
    addEventListener() {},
    removeEventListener() {},
  }));
}

function mount() {
  act(() => render(<Composer onSend={(t) => sent.push(t)} />, host));
  return host.querySelector("textarea")!;
}

function type(ta: HTMLTextAreaElement, text: string) {
  act(() => {
    ta.value = text;
    ta.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

function key(ta: HTMLTextAreaElement, init: KeyboardEventInit & { keyCode?: number }) {
  const e = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
  if (init.keyCode !== undefined) Object.defineProperty(e, "keyCode", { value: init.keyCode });
  act(() => {
    ta.dispatchEvent(e);
  });
  return e;
}

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  sent = [];
  resetInputMode();
  setKeyboard(0);
  mockPointer(false);
});

afterEach(() => {
  act(() => render(null, host));
  host.remove();
  vi.unstubAllGlobals();
});

describe("Composer", () => {
  it("publishes its focus and text for the update machinery", () => {
    const ta = mount();
    expect([composerFocused.value, composerHasText.value]).toEqual([false, false]);
    act(() => ta.focus());
    expect(composerFocused.value).toBe(true);
    type(ta, "  ");
    expect([composerText.value, composerHasText.value]).toEqual(["  ", false]);
    type(ta, "half a thought");
    expect([composerText.value, composerHasText.value]).toEqual(["half a thought", true]);
    act(() => ta.blur());
    expect(composerFocused.value).toBe(false);
    act(() => ta.focus());
    act(() => render(null, host));
    expect([composerFocused.value, composerText.value]).toEqual([false, ""]);
  });

  it("does not send on Enter while composing", () => {
    const ta = mount();
    type(ta, "こんにちは");
    const e1 = key(ta, { key: "Enter", isComposing: true });
    const e2 = key(ta, { key: "Enter", keyCode: 229 });
    expect(sent).toEqual([]);
    expect(e1.defaultPrevented).toBe(false);
    expect(e2.defaultPrevented).toBe(false);
    expect(ta.value).toBe("こんにちは");
  });

  it("Enter sends and clears on hardware keyboard", () => {
    const ta = mount();
    ta.focus();
    type(ta, "hello there");
    const e = key(ta, { key: "Enter" });
    expect(e.defaultPrevented).toBe(true);
    expect(sent).toEqual(["hello there"]);
    expect(ta.value).toBe("");
    expect(document.activeElement).toBe(ta); // focus stays after sending
  });

  it("Shift+Enter inserts newline", () => {
    const ta = mount();
    type(ta, "line one");
    const e = key(ta, { key: "Enter", shiftKey: true });
    expect(e.defaultPrevented).toBe(false); // the browser inserts the newline
    expect(sent).toEqual([]);
  });

  it("Enter inserts newline on coarse pointer before any hardware key seen", () => {
    mockPointer(true);
    setKeyboard(300); // the software keyboard is up
    const ta = mount();
    type(ta, "on my phone");
    const e = key(ta, { key: "Enter" });
    expect(e.defaultPrevented).toBe(false);
    expect(sent).toEqual([]);

    // The send button still sends.
    act(() => {
      host.querySelector<HTMLButtonElement>("button.send")!.click();
    });
    expect(sent).toEqual(["on my phone"]);
  });

  it("Enter sends on coarse pointer once a hardware key has been seen", () => {
    mockPointer(true);
    setKeyboard(300);
    const ta = mount();
    key(ta, { key: "ArrowLeft" }); // software keyboards don't have arrow keys
    type(ta, "ipad with keyboard");
    const e = key(ta, { key: "Enter" });
    expect(e.defaultPrevented).toBe(true);
    expect(sent).toEqual(["ipad with keyboard"]);
  });

  it("whitespace-only message is not sent", () => {
    const ta = mount();
    type(ta, "   \n\t ");
    key(ta, { key: "Enter" });
    act(() => {
      host.querySelector<HTMLButtonElement>("button.send")!.click();
    });
    expect(sent).toEqual([]);
  });

  it("trims the sent text", () => {
    const ta = mount();
    type(ta, "  hi \n");
    key(ta, { key: "Enter" });
    expect(sent).toEqual(["hi"]);
  });

  it("Esc blurs", () => {
    const ta = mount();
    ta.focus();
    expect(document.activeElement).toBe(ta);
    key(ta, { key: "Escape" });
    expect(document.activeElement).not.toBe(ta);
  });

  it("the send button sends without submitting the form (S5: iOS stalls a cold form submission ~40 ms)", () => {
    const ta = mount();
    type(ta, "hello");
    const submits = vi.fn();
    host.querySelector("form")!.addEventListener("submit", submits);
    const click = new MouseEvent("click", { bubbles: true, cancelable: true });
    act(() => {
      host.querySelector<HTMLButtonElement>("button.send")!.dispatchEvent(click);
    });
    expect(sent).toEqual(["hello"]);
    expect(click.defaultPrevented).toBe(true);
    expect(submits).not.toHaveBeenCalled();
  });

  describe("backgrounding (S6/S7: iOS 27 Safari restores the keyboard with a viewport 100 px too tall)", () => {
    function setVisibility(state: "hidden" | "visible") {
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => state });
      act(() => {
        document.dispatchEvent(new Event("visibilitychange"));
      });
    }

    afterEach(() => {
      delete (document as { visibilityState?: string }).visibilityState;
    });

    it("blurs the field when the page is hidden with the software keyboard open", () => {
      mockPointer(true);
      setKeyboard(300);
      const ta = mount();
      ta.focus();
      setVisibility("hidden");
      expect(document.activeElement).not.toBe(ta);
      setVisibility("visible");
      expect(document.activeElement).not.toBe(ta);
    });

    it("blurs on a touch device even if the keyboard height is not known yet", () => {
      mockPointer(true);
      const ta = mount();
      ta.focus();
      setVisibility("hidden");
      expect(document.activeElement).not.toBe(ta);
    });

    it("keeps focus on desktop, where switching tabs should not lose the caret", () => {
      mockPointer(false);
      const ta = mount();
      ta.focus();
      setVisibility("hidden");
      expect(document.activeElement).toBe(ta);
    });
  });

  it("send button is never disabled", () => {
    mount();
    expect(host.querySelector<HTMLButtonElement>("button.send")!.disabled).toBe(false);
  });
});
