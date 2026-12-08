// @vitest-environment happy-dom
import { describe, expect, it } from "vitest";
import { renderMarkdown, splitBlocks } from "./markdown";

function dom(html: string): HTMLElement {
  const el = document.createElement("div");
  el.innerHTML = html;
  return el;
}

describe("renderMarkdown", () => {
  it("escapes raw html", () => {
    const src = "hi <img src=x onerror=alert(1)> there";
    const el = dom(renderMarkdown(src));
    expect(el.querySelector("img")).toBeNull();
    expect(el.textContent).toContain("<img src=x onerror=alert(1)>");
  });

  it("escapes block-level raw html", () => {
    const src = '<div onclick="x()">\n<script>alert(1)</script>\n</div>\n\nafter';
    const el = dom(renderMarkdown(src));
    expect(el.querySelector("script")).toBeNull();
    expect(el.querySelector("div[onclick]")).toBeNull();
    expect(el.textContent).toContain("<script>alert(1)</script>");
  });

  it("drops javascript: links", () => {
    for (const src of [
      "[click](javascript:alert(1))",
      "[click](JaVaScRiPt:alert(1))",
      "[click]( javascript:alert(1))",
      "[click](java&#115;cript:alert(1))",
      "[click](data:text/html,<script>alert(1)</script>)",
      "[click](vbscript:msgbox)",
      "<javascript:alert(1)>",
      "[ref][1]\n\n[1]: javascript:alert(1)",
    ]) {
      const el = dom(renderMarkdown(src));
      for (const a of el.querySelectorAll("a")) {
        const href = a.getAttribute("href");
        expect(href === null || /^(https?:|mailto:)/i.test(href), `${src} -> ${href}`).toBe(true);
      }
      expect(el.innerHTML.toLowerCase(), src).not.toMatch(/(href|src)="[^"]*(javascript|data|vbscript)/);
      if (src.startsWith("[click]")) expect(el.textContent, src).toContain("click");
    }
  });

  it("drops javascript: and relative image sources", () => {
    const el = dom(renderMarkdown("![x](javascript:alert(1)) ![y](/local.png) ![z](https://example.com/a.png)"));
    const srcs = [...el.querySelectorAll("img")].map((i) => i.getAttribute("src"));
    expect(srcs).toEqual(["https://example.com/a.png"]);
    expect(el.textContent).toContain("x");
  });

  it("keeps http, https and mailto links", () => {
    const el = dom(renderMarkdown("[a](http://a.example) [b](https://b.example/x?y=1) [c](mailto:c@example.com)"));
    const hrefs = [...el.querySelectorAll("a")].map((a) => a.getAttribute("href"));
    expect(hrefs).toEqual(["http://a.example", "https://b.example/x?y=1", "mailto:c@example.com"]);
  });

  it("opens links in new tab with noopener", () => {
    const el = dom(renderMarkdown("see https://example.com and [docs](https://docs.example)"));
    const links = [...el.querySelectorAll("a")];
    expect(links.length).toBe(2);
    for (const a of links) {
      expect(a.getAttribute("target")).toBe("_blank");
      expect(a.getAttribute("rel")).toBe("noopener noreferrer");
    }
  });

  it("renders gfm table inside table-scroll", () => {
    const el = dom(renderMarkdown("| a | b |\n|---|---|\n| 1 | 2 |\n"));
    const table = el.querySelector("table");
    expect(table).not.toBeNull();
    expect(table!.parentElement!.classList.contains("table-scroll")).toBe(true);
    expect(el.querySelectorAll("td").length).toBe(2);
  });

  it("renders fenced code as pre>code", () => {
    const el = dom(renderMarkdown("```js\nconst a = '<b>';\n```"));
    const code = el.querySelector("pre > code");
    expect(code).not.toBeNull();
    expect(code!.textContent).toBe("const a = '<b>';\n");
    expect(el.querySelector("b")).toBeNull();
  });

  it("escapes attribute quotes in titles and urls", () => {
    const el = dom(renderMarkdown('[a](https://x.example/"onmouseover="alert(1) "t\\"itle")'));
    const a = el.querySelector("a");
    expect(a?.hasAttribute("onmouseover")).not.toBe(true);
  });

  it("handles unfinished markdown while streaming", () => {
    expect(() => renderMarkdown("```js\nconst a = 1")).not.toThrow();
    expect(() => renderMarkdown("| a | b |\n|---")).not.toThrow();
    expect(dom(renderMarkdown("**bold")).textContent).toContain("bold");
  });
});

describe("splitBlocks", () => {
  it("splits at blank lines between top-level blocks, losslessly", () => {
    const src = "# Title\n\nFirst para\nstill first.\n\n\nSecond para.\n\n- a\n- b";
    const blocks = splitBlocks(src);
    expect(blocks.join("")).toBe(src);
    expect(blocks).toHaveLength(4);
    expect(blocks[0]).toBe("# Title\n\n");
    expect(blocks[3]).toBe("- a\n- b");
  });

  it("never splits inside fenced code, an indented continuation or a list", () => {
    const fence = "```\na\n\nb\n```\n\nafter";
    expect(splitBlocks(fence)).toEqual(["```\na\n\nb\n```\n\n", "after"]);
    const open = "intro\n\n```\ncode\n\nmore";
    expect(splitBlocks(open)).toEqual(["intro\n\n", "```\ncode\n\nmore"]);
    const list = "- a\n\n- b\n\n  more of b\n\n1. c";
    expect(splitBlocks(list)).toEqual([list]);
  });

  it("renders block by block as the whole renders", () => {
    const src = "# T\n\nSome *text*.\n\n```js\nx\n\ny\n```\n\n> quote\n\n| a | b |\n|---|---|\n| 1 | 2 |";
    expect(splitBlocks(src).map(renderMarkdown).join("")).toBe(renderMarkdown(src));
  });
});
