import { afterEach, describe, expect, it } from "vitest";
import { resetChat } from "../store/chat";
import { listAtBottom, shouldDismissKeyboard } from "./ChatView";

afterEach(() => resetChat());

describe("ChatView helpers", () => {
  it("dismisses the keyboard only on a downward drag at the bottom while focused", () => {
    expect(shouldDismissKeyboard(40, true, true)).toBe(true);
    expect(shouldDismissKeyboard(20, true, true)).toBe(false); // a tap or small wobble
    expect(shouldDismissKeyboard(40, false, true)).toBe(false);
    expect(shouldDismissKeyboard(40, true, false)).toBe(false); // scrolling history
    expect(shouldDismissKeyboard(-80, true, true)).toBe(false);
  });

  it("counts a list following a streaming reply as at the bottom (S11)", () => {
    const list = (behind: number) => ({ scrollHeight: 5000, clientHeight: 600, scrollTop: 4400 - behind });
    expect(listAtBottom(list(0), false)).toBe(true);
    expect(listAtBottom(list(150), true)).toBe(true); // easing behind the growth
    expect(listAtBottom(list(150), false)).toBe(false);
  });
});
