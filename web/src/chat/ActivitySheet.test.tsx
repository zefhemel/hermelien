// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Prompt } from "../protocol";
import {
  connection,
  hydratePrompts,
  hydrateTasks,
  prompts,
  resetChat,
  upsertPrompt,
} from "../store/chat";
import { offlineConn, type Requests } from "../sync/actions";
import { answerPrompt } from "../sync/cardActions";
import { ConnectionContext } from "./ConnectionContext";
import { ActivitySheet } from "./ActivitySheet";
import { PromptCard } from "./PromptCard";
import { task } from "./testTask";

let host: HTMLElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  connection.value = "online";
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  resetChat();
  vi.useRealTimers();
});

const NOW = Date.parse("2026-12-08T12:00:00Z");
const iso = (minAgo: number) => new Date(NOW - minAgo * 60_000).toISOString();

function approval(over: Partial<Prompt> = {}): Prompt {
  return {
    id: "p:1",
    agentId: "default",
    kind: "approval",
    state: "open",
    createdAt: iso(1),
    messageId: "a1",
    title: "Hermes wants to delete a folder",
    detail: "rm -rf build",
    cautious: false,
    choices: ["once", "always", "deny"],
    answer: "",
    ...over,
  };
}

const sectionTitles = () => [...host.querySelectorAll(".activity-section h3")].map((h) => h.textContent);
const button = (label: string, root: ParentNode = host) =>
  [...root.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);

function show(handlers: { onOpenTask?: () => void; onJump?: (id: string) => void; onClose?: () => void } = {}, conn: Requests = offlineConn) {
  act(() =>
    render(
      <ConnectionContext.Provider value={conn}>
        <ActivitySheet
          agentId="default"
          onClose={handlers.onClose ?? (() => {})}
          onOpenTask={handlers.onOpenTask ?? (() => {})}
          onJump={handlers.onJump ?? (() => {})}
        />
      </ConnectionContext.Provider>,
      host,
    ),
  );
}

describe("ActivitySheet", () => {
  it("sections in order", () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(NOW);
    hydratePrompts("default", [approval(), approval({ id: "p:old", state: "answered", answer: "Allowed once" })]);
    hydrateTasks("default", [
      task({ id: "t:run", title: "Helper on cafés", startedAt: iso(5) }),
      task({ id: "t:turn", kind: "turn", title: "Working through a checklist", startedAt: iso(3) }),
      task({ id: "t:early", state: "done", title: "Finished first", startedAt: iso(60), endedAt: iso(50) }),
      task({ id: "t:late", state: "failed", title: "Finished last", startedAt: iso(30), endedAt: iso(10) }),
      task({ id: "t:stale", state: "done", title: "Yesterday's", startedAt: iso(26 * 60), endedAt: iso(25 * 60) }),
    ]);
    show();
    expect(sectionTitles()).toEqual(["Needs you", "Running", "Finished"]);
    const sections = [...host.querySelectorAll(".activity-section")];
    // Open prompts only, answerable in place.
    expect(sections[0].querySelectorAll(".prompt-card")).toHaveLength(1);
    expect(button("Allow once", sections[0])).toBeDefined();
    expect([...sections[1].querySelectorAll(".task-title")].map((t) => t.textContent)).toEqual([
      "Helper on cafés",
      "Working through a checklist",
    ]);
    // Newest first, and only the last 24 hours.
    expect([...sections[2].querySelectorAll(".task-title")].map((t) => t.textContent)).toEqual(["Finished last", "Finished first"]);
  });

  it("says when nothing is going on", () => {
    show();
    expect(host.textContent).toContain("Nothing going on.");
    expect(sectionTitles()).toEqual([]);
  });

  it("opens a task and jumps to a prompt's card", () => {
    hydratePrompts("default", [approval()]);
    hydrateTasks("default", [task()]);
    const onOpenTask = vi.fn();
    const onJump = vi.fn();
    show({ onOpenTask, onJump });
    act(() => host.querySelector<HTMLButtonElement>(".task-card")!.click());
    expect(onOpenTask).toHaveBeenCalledWith(expect.objectContaining({ id: "t:sa1" }));
    act(() => button("Jump to chat")!.click());
    expect(onJump).toHaveBeenCalledWith("p:1");
  });

  it("answering in the sheet updates the chat card", async () => {
    hydratePrompts("default", [approval()]);
    const sent: unknown[] = [];
    const conn = {
      request: async (f: unknown) => {
        sent.push(f);
        // The server journals the answered prompt before it acks.
        upsertPrompt({ ...approval(), state: "answered", answer: "Allowed once" });
        return "resolved";
      },
    } as unknown as Requests;
    // The chat's card, driven by the same store.
    const chat = document.createElement("div");
    document.body.appendChild(chat);
    function ChatCard() {
      const p = prompts("default").value[0];
      return <PromptCard prompt={p} online onAnswer={(a) => answerPrompt(conn, p, a)} />;
    }
    act(() => render(<ChatCard />, chat));
    show({}, conn);
    await act(async () => button("Allow once")!.click());
    expect(sent).toHaveLength(1);
    expect(chat.querySelector(".prompt-card.is-closed")?.textContent).toContain("You allowed this once");
    // The sheet's card collapses too; it stays listed until the sheet closes.
    expect(host.querySelector(".activity-section .prompt-card.is-closed")?.textContent).toContain("You allowed this once");
    expect(button("Allow once")).toBeUndefined();
    act(() => render(null, chat));
    chat.remove();
  });
});
