import { describe, expect, it } from "vitest";
import { renderMarkdown } from "./markdown";
import { findRefs, refLabel, renderRich } from "./refs";

describe("findRefs", () => {
  it("finds a file ref and leaves trailing punctuation outside", () => {
    const text = "see @file:/tmp/a/notes.txt.";
    const refs = findRefs(text);
    expect(refs).toHaveLength(1);
    expect(refs[0].ref).toEqual({ kind: "file", value: "/tmp/a/notes.txt", raw: "@file:/tmp/a/notes.txt" });
    expect(text.slice(refs[0].start, refs[0].end)).toBe("@file:/tmp/a/notes.txt");
  });

  it("reads a quoted value", () => {
    expect(findRefs('@file:"/a b/c d.md"').map((r) => r.ref.value)).toEqual(["/a b/c d.md"]);
    expect(findRefs("@file:'/a b' and @line:`x y:3`").map((r) => r.ref.value)).toEqual(["/a b", "x y:3"]);
  });

  it("starts only at a word start", () => {
    expect(findRefs("mail me@url:x")).toEqual([]);
  });

  it("starts after an opening paren and leaves an unbalanced one outside", () => {
    expect(findRefs("(@url:https://example.com/x)").map((r) => r.ref.value)).toEqual(["https://example.com/x"]);
    expect(findRefs("@url:https://e.example/a_(b)").map((r) => r.ref.value)).toEqual(["https://e.example/a_(b)"]);
  });

  it("finds a session ref with its profile", () => {
    expect(findRefs("@session:default/9f3a2c11").map((r) => r.ref)).toEqual([
      { kind: "session", value: "default/9f3a2c11", raw: "@session:default/9f3a2c11" },
    ]);
  });

  it("ignores unknown kinds and empty values", () => {
    expect(findRefs("@foo:bar @file: @file:\"\" @url:.")).toEqual([]);
  });
});

describe("refLabel", () => {
  it("labels each kind", () => {
    expect(refLabel({ kind: "file", value: "/tmp/a/notes.txt", raw: "" })).toBe("notes.txt");
    expect(refLabel({ kind: "folder", value: "/tmp/a/", raw: "" })).toBe("a");
    expect(refLabel({ kind: "line", value: "src/app.ts:42", raw: "" })).toBe("app.ts:42");
    expect(refLabel({ kind: "url", value: "https://example.com/docs/", raw: "" })).toBe("example.com/docs");
    expect(refLabel({ kind: "session", value: "default/9f3a2c11", raw: "" })).toBe("Session · 9f3a2c");
    expect(refLabel({ kind: "session", value: "9f3a2c11", raw: "" }, "")).toBe("Session · 9f3a2c");
    expect(refLabel({ kind: "session", value: "default/9f3a2c11", raw: "" }, "Trip planning")).toBe("Trip planning");
    expect(refLabel({ kind: "image", value: "/x/shot.png", raw: "" })).toBe("Image");
  });
});

describe("renderRich", () => {
  it("makes chips outside code only", () => {
    const html = renderRich("`@file:/x/y.txt` and @file:/x/y.txt");
    expect(html).toContain("<code>@file:/x/y.txt</code>");
    expect(html.match(/class="ref-chip ref-file"/g)).toHaveLength(1);
    expect(html).toContain('<span class="ref-chip ref-file" title="/x/y.txt"><span class="ref-label">y.txt</span></span>');
  });

  it("makes no chip in a fenced block", () => {
    expect(renderRich("```\n@url:https://a.example\n```")).not.toContain("ref-chip");
  });

  it("makes a url chip a safe link", () => {
    expect(renderRich("@url:https://a.example/p")).toContain(
      '<a class="ref-chip ref-url" href="https://a.example/p" target="_blank" rel="noopener noreferrer"><span class="ref-label">a.example/p</span></a>',
    );
  });

  it("never links an unsafe url", () => {
    const html = renderRich("@url:javascript:alert(1)");
    expect(html).not.toContain("<a");
    expect(html).not.toContain("href");
  });

  it("escapes values", () => {
    const html = renderRich('@file:"/x/<b>&.txt"');
    expect(html).toContain('title="/x/&lt;b&gt;&amp;.txt"');
    expect(html).not.toContain("<b>");
  });

  it("keeps ordinary links and text without refs as renderMarkdown does", () => {
    expect(renderRich("[x](https://b.example)")).toContain('<a href="https://b.example" target="_blank" rel="noopener noreferrer">x</a>');
    for (const t of ["plain **bold** text", "mail me@url:x", "a `code` b\n\n- item", "[x](https://b.example)"]) {
      expect(renderRich(t)).toBe(renderMarkdown(t));
    }
  });

  it("makes no chip in the middle of a word", () => {
    expect(renderRich("**me**@file:/x")).not.toContain("ref-chip");
  });
});
