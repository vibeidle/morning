import fs from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { parsePromptSegments } from "@/lib/prompt-mentions";

type GoldenPromptMentionExpected = {
  label: string;
  kind: string;
  channelID: string;
  sourceID: string;
  targetURI: string;
};

type GoldenPromptMentionCase = {
  name: string;
  text: string;
  expected: GoldenPromptMentionExpected[];
};

type GoldenSuite = {
  promptMentions: GoldenPromptMentionCase[];
};

const goldenPath = path.resolve(
  process.cwd(),
  "../internal/morning/mention/testdata/golden_mentions.json",
);
const suite = JSON.parse(fs.readFileSync(goldenPath, "utf8")) as GoldenSuite;

describe("parsePromptSegments shared golden parity", () => {
  for (const tc of suite.promptMentions) {
    it(tc.name, () => {
      const mentions = parsePromptSegments(tc.text)
        .filter((seg) => seg.type === "mention")
        .map((seg) => ({
          label: seg.attrs.label,
          kind: seg.attrs.kind,
          channelID: seg.attrs.channelID,
          sourceID: seg.attrs.sourceID,
        }));
      const expected = tc.expected.map((item) => ({
        label: item.label,
        kind: item.kind,
        channelID: item.channelID,
        sourceID: item.sourceID,
      }));
      expect(mentions).toEqual(expected);
    });
  }
});
