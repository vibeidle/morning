import { describe, expect, it } from "vitest";
import { Editor, defaultValueCtx, remarkStringifyOptionsCtx, rootCtx } from "@milkdown/kit/core";
import { commonmark } from "@milkdown/kit/preset/commonmark";
import { gfm } from "@milkdown/kit/preset/gfm";
import { getMarkdown } from "@milkdown/kit/utils";
import handbook from "../../testdata/design-handbook.md?raw";
import { documentMarkdownOptions, markdownRoundTrips } from "./markdown-roundtrip";

const cases = {
  heading: "# Title\n\n## Sub\n\n### H3",
  emphasis: "Some **bold**, *italic*, ~~strike~~ and `code`.",
  link: 'A [link](https://example.com "t") and <https://auto.example>.',
  bullet: "- one\n- two\n  - nested\n- three",
  ordered: "1. one\n2. two\n3. three",
  task: "- [ ] todo\n- [x] done",
  quote: "> quoted\n> line two",
  code: "```ts\nconst a = 1;\n```",
  table: "| A | B |\n| --- | ---: |\n| 1 | 2 |",
  image: "![alt](https://example.com/x.png)",
  media: "![测试图 (1).png](media://file_0000000000e008000000000000/%E6%B5%8B%E8%AF%95%E5%9B%BE%20%281%29.png)\n\n[Q4 review.pdf](media://file_0000000000e008000000000000/Q4%20review.pdf)",
  hr: "a\n\n---\n\nb",
  hardbreak: "line one  \nline two",
  html: "<details><summary>More</summary>\n\nHidden\n\n</details>",
  footnote: "Text[^1]\n\n[^1]: Note.",
  refLink: "See [docs][d].\n\n[d]: https://example.com",
  morningLink: "Open [Tasks](morning://tables/node_01abc) now.",
  starBullet: "* star bullet\n* second",
  underscoreEm: "_under_ and __strong__",
  escaped: "Literal \\*not em\\* and 2 \\< 3",
  frontmatter: "---\ntitle: x\n---\n\n# Doc",
  mathish: "Price $5 and $6",
  cjk: "中文**加粗**和`代码`。",
};

describe("markdownRoundTrips", () => {
  it.each(Object.entries({ ...cases, handbook }))("guards %s through Milkdown's serializer", async (name, markdown) => {
    const host = document.createElement("div");
    const editor = await Editor.make().config(ctx => {
      ctx.set(rootCtx, host);
      ctx.set(defaultValueCtx, markdown);
      ctx.update(remarkStringifyOptionsCtx, options => ({ ...options, ...documentMarkdownOptions }));
    }).use(commonmark).use(gfm).create();
    try {
      expect(markdownRoundTrips(markdown, () => editor.action(getMarkdown())), name).toBe(!["frontmatter", "refLink"].includes(name));
    } finally {
      await editor.destroy();
    }
  });

  it.each(["$$\nx^2\n$$", "$x^2$", ":::note\ntext\n:::"])("rejects unsupported syntax", (markdown) => {
    expect(markdownRoundTrips(markdown)).toBe(false);
  });
});
