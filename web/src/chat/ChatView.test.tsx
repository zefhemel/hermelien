import { afterEach, describe, expect, it } from "vitest";
import { resetChat } from "../store/chat";
import { shouldDismissKeyboard } from "./ChatView";

afterEach(() => resetChat());

describe("ChatView helpers", () => {
  it("dismisses the keyboard only on a downward drag at the bottom while focused", () => {
    expect(shouldDismissKeyboard(40, true, true)).toBe(true);
    expect(shouldDismissKeyboard(20, true, true)).toBe(false); // a tap or small wobble
    expect(shouldDismissKeyboard(40, false, true)).toBe(false);
    expect(shouldDismissKeyboard(40, true, false)).toBe(false); // scrolling history
    expect(shouldDismissKeyboard(-80, true, true)).toBe(false);
  });
});
