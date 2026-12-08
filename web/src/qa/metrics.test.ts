// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from "vitest";
import { startQA, type QAHandle } from "./metrics";

interface Posted {
  url: string;
  body: { scenario: string; ua: string; standalone: boolean; build: string; samples: { k: string; t: number; v: number }[] };
}

let fetchMock: Mock;
let qa: QAHandle | null = null;

function posted(): Posted[] {
  return fetchMock.mock.calls.map(([url, init]) => ({
    url: String(url),
    body: JSON.parse(String((init as RequestInit).body)),
  }));
}

beforeEach(() => {
  vi.useFakeTimers();
  fetchMock = vi.fn(async () => new Response(null, { status: 204 }));
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("matchMedia", (q: string) => ({
    matches: q.includes("standalone"),
    media: q,
    addEventListener() {},
    removeEventListener() {},
  }));
});

afterEach(() => {
  qa?.stop();
  qa = null;
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("startQA", () => {
  it("metrics batches and posts", async () => {
    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "boot" });
    qa.record("gap", 0);
    qa.record("scrollY", 3);
    qa.record("frame", 34);
    expect(fetchMock).not.toHaveBeenCalled(); // batched, not sent per sample

    await vi.advanceTimersByTimeAsync(500);
    const p = posted();
    expect(p).toHaveLength(1);
    expect(p[0].url).toBe("/debug/metrics");
    expect(fetchMock.mock.calls[0][1]).toMatchObject({ method: "POST" });
    expect(p[0].body.scenario).toBe("boot");
    expect(p[0].body.standalone).toBe(true);
    expect(typeof p[0].body.ua).toBe("string");
    expect(p[0].body.build).toBe(__BUILD_ID__); // which build recorded these samples
    expect(p[0].body.samples.map((s) => [s.k, s.v])).toEqual([
      ["gap", 0],
      ["scrollY", 3],
      ["frame", 34],
    ]);
    for (const s of p[0].body.samples) expect(typeof s.t).toBe("number");

    // Nothing new: nothing posted.
    await vi.advanceTimersByTimeAsync(2000);
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("labels samples with the scenario current when recorded", async () => {
    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "default" });
    qa.record("gap", 1);
    window.__qa!.setScenario("S1-keyboard-open");
    expect(qa.scenario()).toBe("S1-keyboard-open");
    qa.record("gap", 2);
    await vi.advanceTimersByTimeAsync(500);
    const p = posted();
    const gaps = (x: Posted) => x.body.samples.filter((s) => s.k === "gap").map((s) => s.v);
    expect(p.map((x) => [x.body.scenario, gaps(x)])).toEqual([
      ["default", [1]],
      ["S1-keyboard-open", [2]],
    ]);
    // A new scenario starts with a fresh scrollY baseline.
    expect(p[1].body.samples.some((s) => s.k === "scrollY" && s.v === 0)).toBe(true);
  });

  it("requeues samples when the post fails", async () => {
    fetchMock.mockRejectedValueOnce(new TypeError("offline"));
    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "s" });
    qa.record("longtask", 70);
    await vi.advanceTimersByTimeAsync(500);
    await vi.advanceTimersByTimeAsync(500);
    const p = posted();
    expect(p).toHaveLength(2);
    expect(p[1].body.samples.map((s) => s.v)).toEqual([70]);
  });

  it("records visualViewport changes", async () => {
    const vv = Object.assign(new EventTarget(), { height: 844, offsetTop: 0, width: 390 });
    vi.stubGlobal("visualViewport", vv);
    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "s" });
    vv.height = 400;
    vv.offsetTop = 10;
    vv.dispatchEvent(new Event("resize"));
    vv.dispatchEvent(new Event("scroll")); // unchanged: not recorded twice
    await vi.advanceTimersByTimeAsync(500);
    const vvSamples = posted().flatMap((x) => x.body.samples.filter((s) => s.k === "vv"));
    expect(vvSamples.map((s) => [s.v, (s as unknown as { top: number }).top])).toEqual([
      [844, 0],
      [400, 10],
    ]);
  });

  it("stop removes window.__qa and stops posting", async () => {
    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "s" });
    expect(window.__qa).toBeDefined();
    qa.stop();
    expect(window.__qa).toBeUndefined();
    qa.record("gap", 5);
    await vi.advanceTimersByTimeAsync(1000);
    expect(fetchMock).not.toHaveBeenCalled();
    qa = null;
  });
});
