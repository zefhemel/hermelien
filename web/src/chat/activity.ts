// Plain-language labels for what an agent did while working on a reply (its
// tool calls, see protocol Step). Hermes tool names are mapped to short
// phrases a regular person understands; unknown tools fall back to their name.

import type { Step } from "../protocol";

/** [while running, when done]. */
type Phrases = readonly [string, string];

const TOOLS: Record<string, Phrases> = {
  terminal: ["Running a command", "Ran a command"],
  shell: ["Running a command", "Ran a command"],
  process: ["Checking a process", "Checked a process"],
  execute_code: ["Running code", "Ran code"],
  web_search: ["Searching the web", "Searched the web"],
  web_extract: ["Reading a web page", "Read a web page"],
  web_fetch: ["Reading a web page", "Read a web page"],
  read_file: ["Reading a file", "Read a file"],
  search_files: ["Searching files", "Searched files"],
  write_file: ["Writing a file", "Wrote a file"],
  patch: ["Editing a file", "Edited a file"],
  memory: ["Updating memory", "Updated memory"],
  session_search: ["Searching past chats", "Searched past chats"],
  todo: ["Planning", "Updated the plan"],
  delegate_task: ["Asking a helper", "Asked a helper"],
  vision_analyze: ["Looking at an image", "Looked at an image"],
  image_generate: ["Making an image", "Made an image"],
  text_to_speech: ["Recording audio", "Recorded audio"],
  send_message: ["Sending a message", "Sent a message"],
  cronjob: ["Scheduling", "Scheduled a job"],
  clarify: ["Asking you", "Asked you"],
  skill_view: ["Checking a skill", "Checked a skill"],
  skills_list: ["Checking skills", "Checked skills"],
};

function phrases(tool: string): Phrases {
  const known = TOOLS[tool];
  if (known) return known;
  if (tool.startsWith("browser")) return ["Browsing", "Browsed the web"];
  const name = tool.replace(/^mcp_/, "").replace(/[_-]+/g, " ").trim() || "a tool";
  return [`Using ${name}`, `Used ${name}`];
}

/** "Running a command" while the step runs, "Ran a command" once done. */
export function stepLabel(step: Step): string {
  const [running, done] = phrases(step.tool);
  return step.state === "running" ? running : done;
}

/**
 * Tools whose detail is words for a person (a question, a goal, a plan, a
 * search). Every other tool's detail is a command, a path or code: machinery
 * the user never sees (spec: "terminal → Working on it…", no command shown).
 */
const PROSE_DETAIL = new Set(["clarify", "delegate_task", "todo", "send_message", "web_search"]);

/** The words to show next to a step's label; "" when its detail is machinery. */
export function stepDetail(step: Step): string {
  return PROSE_DETAIL.has(step.tool) ? (step.detail ?? "") : "";
}

/** "0.4s", "12s", "2m 5s"; "" for no or tiny durations. */
export function formatDuration(ms: number | undefined): string {
  if (!ms || ms < 100) return "";
  if (ms < 10_000) return `${(ms / 1000).toFixed(1)}s`;
  const s = Math.round(ms / 1000);
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m ${s % 60}s`;
}

/** One line for a finished reply's activity: "Ran a command", "Used 3 tools · 1 failed". */
export function activitySummary(steps: readonly Step[]): string {
  if (steps.length === 0) return "";
  let head: string;
  if (steps.length === 1) head = stepLabel({ ...steps[0], state: "done" });
  else if (steps.every((s) => s.tool === steps[0].tool) && phrases(steps[0].tool)[1] === "Ran a command")
    head = `Ran ${steps.length} commands`;
  else head = `Used ${steps.length} tools`;
  const failed = steps.filter((s) => s.state === "failed").length;
  return failed > 0 ? `${head} · ${failed} failed` : head;
}

/**
 * The step to show on the live line under a reply in progress: the newest
 * running step, else (while no text has arrived) the newest finished one.
 */
export function currentStep(steps: readonly Step[] | undefined, hasText: boolean): Step | undefined {
  if (!steps) return undefined;
  for (let i = steps.length - 1; i >= 0; i--) if (steps[i].state === "running") return steps[i];
  return hasText ? undefined : steps[steps.length - 1];
}
