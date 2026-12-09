// @vitest-environment happy-dom
// @session chips naming a served profile are buttons that open that chat
// (through the chats chunk's openRef); other chips stay plain.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Agent } from "../protocol";
import { replaceAgents, resetChat } from "../store/chat";
import { installChipClicks } from "./chipClicks";
import { RefText } from "./RefText";
import { renderRich, richRenderer } from "./refs";

vi.mock("../api", () => ({ apiFetch: vi.fn(() => new Promise(() => {})) }));
const openRef = vi.fn();
vi.mock("../chats/chats", () => ({ openRef: (a: string, s: string) => openRef(a, s) }));

const agent = (id: string): Agent => ({ id, name: id, title: "", avatar: "", status: "", unread: 0 });

let host: HTMLElement;
let uninstall = () => {};
beforeEach(() => {
  resetChat();
  replaceAgents([agent("a"), agent("b")]);
  openRef.mockClear();
  host = document.createElement("div");
  document.body.appendChild(host);
  uninstall = installChipClicks();
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  uninstall();
});

const flush = () =>
  act(async () => {
    for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0));
  });

describe("@session chips", () => {
  it("in user text: a served profile's chip (or a bare id, the message's agent) is a button opening that chat", async () => {
    act(() => render(<RefText text="see @session:b/s9 and @session:s2 and @session:zed/s1" agentId="a" />, host));
    const buttons = [...host.querySelectorAll<HTMLButtonElement>("button.ref-chip.ref-session")];
    expect(buttons.map((b) => [b.dataset.agent, b.dataset.session])).toEqual([
      ["b", "s9"],
      ["a", "s2"],
    ]);
    expect(buttons[0].type).toBe("button");
    // An unserved profile's chip stays a plain chip.
    const plain = host.querySelectorAll("span.ref-chip.ref-session");
    expect(plain).toHaveLength(1);
    expect(plain[0].getAttribute("title")).toBe("zed/s1");

    buttons[0].click();
    await flush();
    expect(openRef).toHaveBeenCalledWith("b", "s9");
  });

  it("in agent markdown: the same buttons, opened by a tap", async () => {
    expect(renderRich("@session:b/s9/x", "a")).not.toContain("<button");
    const html = renderRich("see @session:b/s9, @session:s2 and @session:zed/s1", "a");
    expect(html).toContain('<button type="button" class="ref-chip ref-session" title="b/s9" data-agent="b" data-session="s9">');
    expect(html).toContain('data-agent="a" data-session="s2"');
    expect(html).toContain('<span class="ref-chip ref-session" title="zed/s1">');
    host.innerHTML = html;
    host.querySelector<HTMLElement>('[data-session="s2"] .ref-label')!.click();
    await flush();
    expect(openRef).toHaveBeenCalledWith("a", "s2");
  });

  it("a profile served later turns its chips into buttons", () => {
    const r = richRenderer("a");
    expect(r("@session:c/s1")).not.toContain("<button");
    act(() => replaceAgents([agent("a"), agent("b"), agent("c")]));
    const r2 = richRenderer("a");
    expect(r2).not.toBe(r);
    expect(r2("@session:c/s1")).toContain('data-agent="c"');
    // A status change of a served agent re-renders nothing.
    act(() => replaceAgents([agent("a"), agent("b"), { ...agent("c"), status: "busy" }]));
    expect(richRenderer("a")).toBe(r2);
  });

  it("other clicks do nothing", async () => {
    host.innerHTML = renderRich("@file:/x/y.txt", "a");
    host.querySelector<HTMLElement>(".ref-chip")!.click();
    await flush();
    expect(openRef).not.toHaveBeenCalled();
  });
});
