import { describe, expect, it } from "vitest";
import { timeOf } from "./time";

describe("timeOf", () => {
  it("is the ISO time in ms", () => {
    expect(timeOf("2026-12-08T10:00:00.000Z")).toBe(Date.UTC(2026, 11, 8, 10));
  });

  it("is 0 for a missing or unparsable time", () => {
    expect(timeOf(undefined)).toBe(0);
    expect(timeOf("")).toBe(0);
    expect(timeOf("not a time")).toBe(0);
  });
});
