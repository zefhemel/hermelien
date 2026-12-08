// @vitest-environment happy-dom
import { afterEach, describe, expect, it } from "vitest";
import { otherFieldFocused } from ".";

afterEach(() => {
  document.body.innerHTML = "";
});

describe("otherFieldFocused", () => {
  it("is true for a focused input when no composer is mounted (the login form)", () => {
    const input = document.createElement("input");
    document.body.appendChild(input);
    input.focus();
    expect(otherFieldFocused(document)).toBe(true);
  });

  it("is false with nothing focused", () => {
    document.body.appendChild(document.createElement("input"));
    expect(otherFieldFocused(document)).toBe(false);
  });

  it("is false once a composer is mounted: its own signals decide", () => {
    const composer = document.createElement("div");
    composer.setAttribute("data-composer", "");
    const other = document.createElement("input");
    document.body.append(composer, other);
    other.focus();
    expect(otherFieldFocused(document)).toBe(false);
  });
});
