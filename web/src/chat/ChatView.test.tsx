import { afterEach, describe, expect, it } from "vitest";
import { connection, resetChat, setStatus } from "../store/chat";
import { OFFLINE_STATUS, shouldDismissKeyboard, statusLine } from "./ChatView";

afterEach(() => resetChat());

describe("ChatView helpers", () => {
  it("dismisses the keyboard only on a downward drag at the bottom while focused", () => {
    expect(shouldDismissKeyboard(40, true, true)).toBe(true);
    expect(shouldDismissKeyboard(20, true, true)).toBe(false); // a tap or small wobble
    expect(shouldDismissKeyboard(40, false, true)).toBe(false);
    expect(shouldDismissKeyboard(40, true, false)).toBe(false); // scrolling history
    expect(shouldDismissKeyboard(-80, true, true)).toBe(false);
  });

  it("status line shows the agent status, or the offline hint while disconnected", () => {
    setStatus("default", "Thinking…");
    connection.value = "online";
    expect(statusLine("default")).toBe("Thinking…");
    connection.value = "offline";
    expect(statusLine("default")).toBe(OFFLINE_STATUS);
    connection.value = "connecting";
    expect(statusLine("default")).toBe("Thinking…");
  });
});
