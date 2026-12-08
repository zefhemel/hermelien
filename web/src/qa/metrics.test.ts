// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from "vitest";
import { viewportState } from "../chat/viewport";
import { startQA, type QAHandle } from "./metrics";

interface Posted {
  url: string;
  body: { scenario: string; ua: string; standalone: boolean; build: string; samples: { k: string; t: number; v: number }[] };
}

let fetchMock: Mock;
let qa: QAHandle | null = null;

function posted(): Posted[] {
  return fetchMock.mock.calls.filter(([, init]) => (init as RequestInit | undefined)?.body).map(([url, init]) => ({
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
  document.body.innerHTML = "";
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

  it("takes the scenario label from the simulator driver endpoint", async () => {
    let driver = "";
    fetchMock.mockImplementation(async (url: string) =>
      String(url) === "/debug/scenario"
        ? new Response(JSON.stringify({ scenario: driver }), { status: 200 })
        : new Response(null, { status: 204 }),
    );
    qa = startQA({ endpoint: "/debug/metrics", driver: "/debug/scenario", scenario: () => "default" });
    await vi.advanceTimersByTimeAsync(500);
    expect(qa.scenario()).toBe("default"); // empty driver label: unchanged
    driver = "S2-safari-iphone";
    await vi.advanceTimersByTimeAsync(500);
    expect(qa.scenario()).toBe("S2-safari-iphone");
    qa.record("gap", 4);
    await vi.advanceTimersByTimeAsync(500);
    const metrics = posted().filter((p) => p.url === "/debug/metrics");
    const last = metrics[metrics.length - 1];
    expect(last.body.scenario).toBe("S2-safari-iphone");
    expect(last.body.samples.map((x) => [x.k, x.v])).toContainEqual(["gap", 4]);
  });

  it("shows a QA badge with the build ID and scenario", async () => {
    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "default", badge: true });
    const badge = document.querySelector<HTMLElement>("[data-qa-badge]");
    expect(badge).not.toBeNull();
    expect(badge!.textContent).toContain(__BUILD_ID__);
    expect(badge!.textContent).toContain("default");
    window.__qa!.setScenario("S5-safari-ipad");
    expect(badge!.textContent).toContain("S5-safari-ipad");
    qa.stop();
    qa = null;
    expect(document.querySelector("[data-qa-badge]")).toBeNull();
  });

  it("a tap followed by a programmatic jump-and-ease is not momentum", async () => {
    // "Jump to latest": the list jumps close to the bottom, then eases in.
    // Only a drag (or wheel) leaves momentum behind; a tap does not.
    const list = document.createElement("main");
    list.className = "list";
    const content = document.createElement("div");
    content.className = "list-content";
    const row = document.createElement("div");
    row.dataset.id = "m1";
    content.appendChild(row);
    list.appendChild(content);
    document.body.appendChild(list);
    Object.defineProperty(list, "scrollHeight", { value: 5000 });
    Object.defineProperty(list, "clientHeight", { value: 500 });
    Object.defineProperty(list, "scrollTop", { value: 1000 });
    list.getBoundingClientRect = () => ({ top: 0, bottom: 500 }) as DOMRect;
    let rowBottom = 520;
    row.getBoundingClientRect = () => ({ top: rowBottom - 3000, bottom: rowBottom }) as DOMRect;

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S22" });
    await vi.advanceTimersByTimeAsync(50);
    window.dispatchEvent(new Event("touchstart"));
    window.dispatchEvent(new Event("touchend"));
    for (const d of [-658, -16, -19, -14, -12, -10, -7, -6, -5, -3, -3, -2, -1, 0, 0]) {
      rowBottom += d;
      await vi.advanceTimersByTimeAsync(17);
    }
    await vi.advanceTimersByTimeAsync(600);
    const jumps = posted().flatMap((p) => p.body.samples.filter((x) => x.k === "jump"));
    expect(jumps).toEqual([]);
    list.remove();
  });

  it("momentum after a drag that stops dead is a jump", async () => {
    const list = document.createElement("main");
    list.className = "list";
    const content = document.createElement("div");
    content.className = "list-content";
    const row = document.createElement("div");
    row.dataset.id = "m1";
    content.appendChild(row);
    list.appendChild(content);
    document.body.appendChild(list);
    Object.defineProperty(list, "scrollHeight", { value: 5000 });
    Object.defineProperty(list, "clientHeight", { value: 500 });
    Object.defineProperty(list, "scrollTop", { value: 1000 });
    list.getBoundingClientRect = () => ({ top: 0, bottom: 500 }) as DOMRect;
    let rowBottom = 520;
    row.getBoundingClientRect = () => ({ top: rowBottom - 3000, bottom: rowBottom }) as DOMRect;

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S18" });
    await vi.advanceTimersByTimeAsync(50);
    window.dispatchEvent(new Event("touchstart"));
    window.dispatchEvent(new Event("touchmove"));
    window.dispatchEvent(new Event("touchend"));
    for (const d of [100, 100, 100, 100, 100, 100, 100, 100, 0, 0, 0, 0]) {
      rowBottom += d;
      document.dispatchEvent(new Event("scroll"));
      await vi.advanceTimersByTimeAsync(17);
    }
    await vi.advanceTimersByTimeAsync(600);
    const jumps = posted().flatMap((p) => p.body.samples.filter((x) => x.k === "jump"));
    expect(jumps.length).toBeGreaterThan(0);
    list.remove();
  });

  it("momentum stopped or turned by a finger catching it is not a jump (S18: the touchstart reaches the page a frame later)", async () => {
    const list = document.createElement("main");
    list.className = "list";
    const content = document.createElement("div");
    content.className = "list-content";
    const row = document.createElement("div");
    row.dataset.id = "m1";
    content.appendChild(row);
    list.appendChild(content);
    document.body.appendChild(list);
    Object.defineProperty(list, "scrollHeight", { value: 50000 });
    Object.defineProperty(list, "clientHeight", { value: 500 });
    Object.defineProperty(list, "scrollTop", { value: 20000 });
    list.getBoundingClientRect = () => ({ top: 0, bottom: 500 }) as DOMRect;
    let rowBottom = 520;
    row.getBoundingClientRect = () => ({ top: rowBottom - 30000, bottom: rowBottom }) as DOMRect;
    const frames = async (ds: number[]) => {
      for (const d of ds) {
        rowBottom += d;
        document.dispatchEvent(new Event("scroll"));
        await vi.advanceTimersByTimeAsync(17);
      }
    };

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S18" });
    await vi.advanceTimersByTimeAsync(50);
    window.dispatchEvent(new Event("touchstart"));
    window.dispatchEvent(new Event("touchmove"));
    window.dispatchEvent(new Event("touchend"));
    // A fast fling, caught dead by the next finger: the compositor stops the
    // scroll at once, the touch events reach the page a frame later.
    await frames([400, 400, 400, 400, 400, 400, 400, 400, 400, 400, 400, 400, 0, 0, 0, 0]);
    window.dispatchEvent(new Event("touchstart"));
    window.dispatchEvent(new Event("touchmove"));
    window.dispatchEvent(new Event("touchend"));
    await frames([-150, -150, -150, -150, -140, -130, -120, -110, -100, -90, -80, -70, -60, -50, -40, -30]);
    await vi.advanceTimersByTimeAsync(600);
    const jumps = posted().flatMap((p) => p.body.samples.filter((x) => x.k === "jump"));
    expect(jumps).toEqual([]);
    list.remove();
  });

  it("a reply growing and eased into view while pinned to the bottom is not a jump (S10)", async () => {
    const list = document.createElement("main");
    list.className = "list";
    list.dataset.pinned = "1"; // MessageList: the virtualizer sticks to the bottom
    const content = document.createElement("div");
    content.className = "list-content";
    const row = document.createElement("div");
    row.dataset.id = "m1";
    content.appendChild(row);
    list.appendChild(content);
    document.body.appendChild(list);
    Object.defineProperty(list, "scrollHeight", { value: 5000 });
    Object.defineProperty(list, "clientHeight", { value: 500 });
    Object.defineProperty(list, "scrollTop", { value: 4480 }); // 20 px from the bottom, easing in
    list.getBoundingClientRect = () => ({ top: 0, bottom: 500 }) as DOMRect;
    let rowBottom = 520;
    row.getBoundingClientRect = () => ({ top: rowBottom - 3000, bottom: rowBottom }) as DOMRect;

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S10" });
    await vi.advanceTimersByTimeAsync(50);
    for (const d of [21, -5, -5, -4, -3, -3, 21, -5, -5, -4, -3, -3]) {
      rowBottom += d;
      await vi.advanceTimersByTimeAsync(17);
    }
    await vi.advanceTimersByTimeAsync(600);
    let jumps = posted().flatMap((p) => p.body.samples.filter((x) => x.k === "jump"));
    expect(jumps).toEqual([]);

    // Not pinned (the user scrolled up): the same motion is a jump.
    list.dataset.pinned = "0";
    for (const d of [21, -5, -5]) {
      rowBottom += d;
      await vi.advanceTimersByTimeAsync(17);
    }
    await vi.advanceTimersByTimeAsync(600);
    jumps = posted().flatMap((p) => p.body.samples.filter((x) => x.k === "jump"));
    expect(jumps.length).toBeGreaterThan(0);
  });

  it("a drag still being applied after touchend is not a momentum skip (S18)", async () => {
    // Simulator swipes deliver touchend before the scroll catches up: idle
    // frames, then finger-speed frames, then momentum decaying.
    const list = document.createElement("main");
    list.className = "list";
    const content = document.createElement("div");
    content.className = "list-content";
    const row = document.createElement("div");
    row.dataset.id = "m1";
    content.appendChild(row);
    list.appendChild(content);
    document.body.appendChild(list);
    Object.defineProperty(list, "scrollHeight", { value: 50000 });
    Object.defineProperty(list, "clientHeight", { value: 500 });
    Object.defineProperty(list, "scrollTop", { value: 10000 });
    list.getBoundingClientRect = () => ({ top: 0, bottom: 500 }) as DOMRect;
    let rowBottom = 520;
    row.getBoundingClientRect = () => ({ top: rowBottom - 30000, bottom: rowBottom }) as DOMRect;

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S18" });
    await vi.advanceTimersByTimeAsync(50);
    window.dispatchEvent(new Event("touchstart"));
    window.dispatchEvent(new Event("touchmove"));
    window.dispatchEvent(new Event("touchend"));
    for (const d of [0, 0, 0, 80, 80, 80, 80, 80, 78, 75, 73, 71, 68, 66, 64, 61, 60, 58, 56, 54]) {
      rowBottom += d;
      document.dispatchEvent(new Event("scroll"));
      await vi.advanceTimersByTimeAsync(17);
    }
    await vi.advanceTimersByTimeAsync(600);
    const jumps = posted().flatMap((p) => p.body.samples.filter((x) => x.k === "jump"));
    expect(jumps).toEqual([]);
  });

  it("a drag replayed in bursts after touchend, then momentum, is not a skip (S18 r7 trace)", async () => {
    // Simulator swipes replay the drag after touchend in bursts of
    // finger-speed frames with the content at rest in between, then hand
    // off to momentum at the (higher) release velocity.
    const list = document.createElement("main");
    list.className = "list";
    const content = document.createElement("div");
    content.className = "list-content";
    const row = document.createElement("div");
    row.dataset.id = "m1";
    content.appendChild(row);
    list.appendChild(content);
    document.body.appendChild(list);
    let scrollTop = 20000;
    Object.defineProperty(list, "scrollHeight", { value: 50000 });
    Object.defineProperty(list, "clientHeight", { value: 500 });
    Object.defineProperty(list, "scrollTop", { get: () => scrollTop });
    list.getBoundingClientRect = () => ({ top: 0, bottom: 500 }) as DOMRect;
    let rowBottom = 520;
    row.getBoundingClientRect = () => ({ top: rowBottom - 30000, bottom: rowBottom }) as DOMRect;

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S18" });
    await vi.advanceTimersByTimeAsync(50);
    window.dispatchEvent(new Event("touchstart"));
    window.dispatchEvent(new Event("touchmove"));
    window.dispatchEvent(new Event("touchend"));
    const trace = [
      67, 0, 0, 0, 67, 66, 67, 67, 65, 0, 0, 0, 66, 67, 67, 66, 0, 0, 0, 67, 67, 66, 67, 123, 119, 115, 111, 107, 104,
      101, 97, 94, 91, 88, 85, 83, 79, 77, 75, 72, 70,
    ];
    for (const d of trace) {
      rowBottom += d;
      scrollTop -= d;
      document.dispatchEvent(new Event("scroll"));
      await vi.advanceTimersByTimeAsync(17);
    }
    await vi.advanceTimersByTimeAsync(600);
    const jumps = posted().flatMap((p) => p.body.samples.filter((x) => x.k === "jump"));
    expect(jumps).toEqual([]);
    list.remove();
  });

  it("chained flicks and a fling stopping at the top edge are not jumps (S18)", async () => {
    const list = document.createElement("main");
    list.className = "list";
    const content = document.createElement("div");
    content.className = "list-content";
    const row = document.createElement("div");
    row.dataset.id = "m1";
    content.appendChild(row);
    list.appendChild(content);
    document.body.appendChild(list);
    let scrollTop = 3000;
    Object.defineProperty(list, "scrollHeight", { value: 50000 });
    Object.defineProperty(list, "clientHeight", { value: 500 });
    Object.defineProperty(list, "scrollTop", { get: () => scrollTop });
    list.getBoundingClientRect = () => ({ top: 0, bottom: 500 }) as DOMRect;
    let rowBottom = 520;
    row.getBoundingClientRect = () => ({ top: rowBottom - 30000, bottom: rowBottom }) as DOMRect;
    const flick = () => {
      window.dispatchEvent(new Event("touchstart"));
      window.dispatchEvent(new Event("touchmove"));
      window.dispatchEvent(new Event("touchend"));
    };
    const frames = async (ds: number[]) => {
      for (const d of ds) {
        rowBottom += d;
        scrollTop = Math.max(0, scrollTop - d);
        document.dispatchEvent(new Event("scroll"));
        await vi.advanceTimersByTimeAsync(17);
      }
    };

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S18" });
    await vi.advanceTimersByTimeAsync(50);
    flick();
    await frames([120, 120, 120, 120, 110, 100, 90, 80, 70, 60, 60, 50]);
    // A second flick lands mid-momentum (all its touch events before the
    // next frame): the fling speeds up.
    flick();
    await frames([120, 120, 400, 700, 900, 880, 300, 0, 0, 0, 0, 0]);
    await vi.advanceTimersByTimeAsync(600);
    expect(scrollTop).toBe(0); // hit the top
    const jumps = posted().flatMap((p) => p.body.samples.filter((x) => x.k === "jump"));
    expect(jumps).toEqual([]);
  });

  it("a viewport change landing mid-frame is checked next frame, not counted as a painted gap (S6)", async () => {
    const composer = document.createElement("div");
    composer.dataset.composer = "";
    document.body.appendChild(composer);
    let composerBottom = 700;
    composer.getBoundingClientRect = () => ({ top: composerBottom - 60, bottom: composerBottom }) as DOMRect;
    Object.defineProperty(window, "innerHeight", { value: 700, configurable: true, writable: true });

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S6" });
    await vi.advanceTimersByTimeAsync(50);
    // The keyboard closes: the viewport grows after this frame's callbacks
    // ran (the app sees it next frame and follows).
    requestAnimationFrame(() => {
      (window as { innerHeight: number }).innerHeight = 1000;
      requestAnimationFrame(() => {
        composerBottom = 1000;
      });
    });
    await vi.advanceTimersByTimeAsync(200);
    const gaps = () => posted().flatMap((p) => p.body.samples.filter((x) => x.k === "gap").map((x) => x.v));
    await qa.flush();
    expect(gaps()).not.toContain(300);

    // An app that never follows leaves a real gap, caught the next frame.
    (window as { innerHeight: number }).innerHeight = 1200;
    await vi.advanceTimersByTimeAsync(100);
    await qa.flush();
    expect(gaps()).toContain(200);
    (window as { innerHeight: number }).innerHeight = 768;
  });

  it("a list resize landing mid-frame is checked next frame, not counted as a painted jump (S21: rotation)", async () => {
    const list = document.createElement("main");
    list.className = "list";
    list.dataset.pinned = "0"; // scrolled to the middle
    const content = document.createElement("div");
    content.className = "list-content";
    const row = document.createElement("div");
    row.dataset.id = "m1";
    content.appendChild(row);
    list.appendChild(content);
    document.body.appendChild(list);
    let listBottom = 800;
    let rowBottom = 820;
    Object.defineProperty(list, "scrollHeight", { value: 5000 });
    Object.defineProperty(list, "clientHeight", { get: () => listBottom });
    Object.defineProperty(list, "scrollTop", { value: 2000 });
    list.getBoundingClientRect = () => ({ top: 0, bottom: listBottom }) as DOMRect;
    row.getBoundingClientRect = () => ({ top: rowBottom - 600, bottom: rowBottom }) as DOMRect;

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S21" });
    await vi.advanceTimersByTimeAsync(50);
    // Rotation: the list shrinks after this frame's callbacks ran; the app's
    // ResizeObserver restores the row next frame, before that frame paints.
    requestAnimationFrame(() => {
      listBottom = 360;
      requestAnimationFrame(() => {
        rowBottom = 380;
      });
    });
    await vi.advanceTimersByTimeAsync(200);
    await qa.flush();
    const jumps = () => posted().flatMap((p) => p.body.samples.filter((x) => x.k === "jump").map((x) => x.v));
    expect(jumps()).toEqual([]);

    // An app that never restores leaves the row moved: caught the next frame.
    listBottom = 600;
    await vi.advanceTimersByTimeAsync(100);
    await qa.flush();
    expect(jumps()).toContain(-240);
    list.remove();
  });

  it("a document pan landing mid-frame is checked next frame, not counted as a painted jump (S21: standalone rotation)", async () => {
    const list = document.createElement("main");
    list.className = "list";
    list.dataset.pinned = "0";
    const content = document.createElement("div");
    content.className = "list-content";
    const row = document.createElement("div");
    row.dataset.id = "m1";
    content.appendChild(row);
    list.appendChild(content);
    document.body.appendChild(list);
    let y = 0;
    const own = Object.getOwnPropertyDescriptor(window, "scrollY");
    Object.defineProperty(window, "scrollY", { configurable: true, get: () => y });
    Object.defineProperty(list, "scrollHeight", { value: 30000 });
    Object.defineProperty(list, "clientHeight", { value: 719 });
    Object.defineProperty(list, "clientWidth", { value: 402 });
    Object.defineProperty(list, "scrollTop", { value: 25000 });
    // The root is fixed, but iOS reports rects against the panned document,
    // and not consistently: the list by the pan, its rows by twice that.
    list.getBoundingClientRect = () => ({ top: -y, bottom: 719 - y }) as DOMRect;
    row.getBoundingClientRect = () => ({ top: 400 - 2 * y, bottom: 828 - 2 * y }) as DOMRect;

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S21" });
    await vi.advanceTimersByTimeAsync(50);
    // ~300 ms after rotating back, iOS pans the document by the status bar's
    // height after this frame's callbacks; the app scrolls it back next frame.
    requestAnimationFrame(() => {
      y = 62;
      requestAnimationFrame(() => {
        y = 0;
      });
    });
    await vi.advanceTimersByTimeAsync(200);
    await qa.flush();
    const jumps = () => posted().flatMap((p) => p.body.samples.filter((x) => x.k === "jump").map((x) => x.v));
    expect(jumps()).toEqual([]);
    if (own) Object.defineProperty(window, "scrollY", own);
    else delete (window as { scrollY?: number }).scrollY;
    list.remove();
  });

  it("a document pan the root follows is a pan, not a visible scroll (S8: iOS animates a reveal on the emoji keyboard)", async () => {
    const vv = Object.assign(new EventTarget(), { height: 324, offsetTop: 0, width: 402 });
    vi.stubGlobal("visualViewport", vv);
    const app = document.createElement("div");
    app.id = "app";
    document.body.appendChild(app);
    let y = 0;
    const own = Object.getOwnPropertyDescriptor(window, "scrollY");
    Object.defineProperty(window, "scrollY", { configurable: true, get: () => y });

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S8" });
    await vi.advanceTimersByTimeAsync(50);
    // iOS pans the visual viewport 15 px; the root follows it (--vv-top),
    // so nothing on screen moves.
    y = 19;
    vv.offsetTop = 14.66;
    app.style.setProperty("--vv-top", "14.66px");
    await vi.advanceTimersByTimeAsync(50);
    y = 0;
    vv.offsetTop = 0;
    app.style.setProperty("--vv-top", "0px");
    await vi.advanceTimersByTimeAsync(50);
    await qa.flush();
    const of = (k: string) => posted().flatMap((p) => p.body.samples.filter((x) => x.k === k).map((x) => x.v));
    expect(of("pan")).toContain(19); // the raw pan stays on record
    expect(Math.max(0, ...of("scrollY").map(Math.abs))).toBe(0);

    // A pan the root does not follow slides the whole app: a scroll.
    y = 30;
    vv.offsetTop = 30;
    await vi.advanceTimersByTimeAsync(50);
    await qa.flush();
    expect(of("scrollY")).toContain(30);

    // So does the document scrolling with the visual viewport (no pan).
    y = 0;
    await vi.advanceTimersByTimeAsync(50);
    y = 40;
    vv.offsetTop = 0;
    await vi.advanceTimersByTimeAsync(50);
    await qa.flush();
    expect(of("scrollY")).toContain(40);
    if (own) Object.defineProperty(window, "scrollY", own);
    else delete (window as { scrollY?: number }).scrollY;
  });

  it("a document pan landing mid-frame is checked next frame, not counted as a painted gap (S8)", async () => {
    const vv = Object.assign(new EventTarget(), { height: 324, offsetTop: 0, width: 402 });
    vi.stubGlobal("visualViewport", vv);
    const composer = document.createElement("div");
    composer.dataset.composer = "";
    document.body.appendChild(composer);
    let y = 0;
    let rootTop = 0;
    const own = Object.getOwnPropertyDescriptor(window, "scrollY");
    Object.defineProperty(window, "scrollY", { configurable: true, get: () => y });
    // Fixed, but iOS reports its rect relative to the scrolled document.
    composer.getBoundingClientRect = () => ({ top: rootTop + 264 - y, bottom: rootTop + 324 - y }) as DOMRect;

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S8" });
    vv.offsetTop = 1;
    rootTop = 1;
    await vi.advanceTimersByTimeAsync(50);
    // iOS scrolls 1 px (and pans 0.33 further) after this frame's callbacks;
    // the app follows in the next frame's viewport events.
    requestAnimationFrame(() => {
      y = 1;
      vv.offsetTop = 1.33;
      requestAnimationFrame(() => {
        y = 0;
        rootTop = 1.33;
      });
    });
    await vi.advanceTimersByTimeAsync(200);
    await qa.flush();
    const gaps = posted().flatMap((p) => p.body.samples.filter((x) => x.k === "gap").map((x) => x.v));
    expect(Math.max(0, ...gaps.map(Math.abs))).toBe(0);
    if (own) Object.defineProperty(window, "scrollY", own);
    else delete (window as { scrollY?: number }).scrollY;
  });

  it("a visible area shorter than the composer is no room, not a gap (S12: iPhone landscape Safari with the keyboard)", async () => {
    const vv = Object.assign(new EventTarget(), { height: 384, offsetTop: 0, width: 402 });
    vi.stubGlobal("visualViewport", vv);
    const composer = document.createElement("div");
    composer.dataset.composer = "";
    document.body.appendChild(composer);
    let bottom = 384;
    composer.getBoundingClientRect = () => ({ top: bottom - 59, bottom, height: 59 }) as DOMRect;

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S12" });
    await vi.advanceTimersByTimeAsync(50);
    // Safari's toolbar, tab bar and accessory bar outgrow the layout
    // viewport: visualViewport reports -32 px and nothing fits.
    vv.height = -32;
    bottom = 59;
    await vi.advanceTimersByTimeAsync(100);
    vv.height = 20;
    await vi.advanceTimersByTimeAsync(100);
    // Back in portrait.
    vv.height = 384;
    bottom = 384;
    await vi.advanceTimersByTimeAsync(100);
    await qa.flush();
    const of = (k: string) => posted().flatMap((p) => p.body.samples.filter((x) => x.k === k).map((x) => x.v));
    expect(Math.max(0, ...of("gap").map(Math.abs))).toBe(0);
    expect(of("noroom")).toEqual([-32, 20]);
  });

  it("measures against the layout viewport while the app ignores a stale visualViewport (S7: iOS 27 standalone resume)", async () => {
    const vv = Object.assign(new EventTarget(), { height: 392, offsetTop: 0, width: 402 });
    vi.stubGlobal("visualViewport", vv);
    Object.defineProperty(window, "innerHeight", { value: 812, configurable: true, writable: true });
    const composer = document.createElement("div");
    composer.dataset.composer = "";
    document.body.appendChild(composer);
    composer.getBoundingClientRect = () => ({ top: 753, bottom: 812, height: 59 }) as DOMRect;
    viewportState.value = { ...viewportState.value, stale: true };
    try {
      qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S7" });
      await vi.advanceTimersByTimeAsync(100);
      await qa.flush();
      const gaps = posted().flatMap((p) => p.body.samples.filter((x) => x.k === "gap").map((x) => x.v));
      expect(Math.max(0, ...gaps.map(Math.abs))).toBe(0);
    } finally {
      viewportState.value = { ...viewportState.value, stale: false };
      (window as { innerHeight: number }).innerHeight = 768;
    }
  });

  it("a document pan landing mid-frame that the root follows next frame is not a scroll (S6: resume with the keyboard up)", async () => {
    const vv = Object.assign(new EventTarget(), { height: 384, offsetTop: 0, width: 402 });
    vi.stubGlobal("visualViewport", vv);
    const app = document.createElement("div");
    app.id = "app";
    document.body.appendChild(app);
    let y = 0;
    const own = Object.getOwnPropertyDescriptor(window, "scrollY");
    Object.defineProperty(window, "scrollY", { configurable: true, get: () => y });

    qa = startQA({ endpoint: "/debug/metrics", scenario: () => "S6" });
    await vi.advanceTimersByTimeAsync(50);
    // iOS reveals the focused field after this frame's callbacks ran; the
    // viewport events (and the root following them) come next frame, when
    // the app also scrolls the document back.
    requestAnimationFrame(() => {
      y = 263;
      requestAnimationFrame(() => {
        vv.offsetTop = 263;
        app.style.setProperty("--vv-top", "263px");
        y = 0;
      });
    });
    await vi.advanceTimersByTimeAsync(200);
    await qa.flush();
    const of = (k: string) => posted().flatMap((p) => p.body.samples.filter((x) => x.k === k).map((x) => x.v));
    expect(of("pan")).toContain(263);
    expect(Math.max(0, ...of("scrollY").map(Math.abs))).toBe(0);

    // A document scroll that stays (no visual viewport pan) is caught.
    vv.offsetTop = 0;
    app.style.setProperty("--vv-top", "0px");
    y = 50;
    await vi.advanceTimersByTimeAsync(100);
    await qa.flush();
    expect(of("scrollY")).toContain(50);
    if (own) Object.defineProperty(window, "scrollY", own);
    else delete (window as { scrollY?: number }).scrollY;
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
