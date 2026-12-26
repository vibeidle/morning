import { describe, expect, it } from "vitest";
import { chooseLocale } from "@/locales/locale-state";
import type { Message } from "./api";
import { applyFrame, buildRows, countUnknownOutcomes, formatBinaryBytes, formatClock, kindsSentence, runningElapsed, summaryBucketOf, toolSummarySentence, turnHeadline, turnHeadlineParts, turnOf, turnPayloadOf, turnToolSummaryOf } from "./turn";
import { builtinDomains, originalCall } from "./chat-workspace-history";
import { formatSpan } from "./utils";

function msg(id: string, time: string, over: Partial<Message> = {}): Message {
  return { id, channelID: "ch", sessionID: "s", sessionName: "", senderID: "u", senderName: "", isSelf: true, isMentionSelf: false, time, type: "text", content: "", media: [], mentions: [], ...over };
}

const summary = (over: Record<string, unknown> = {}) => ({ turn: { durationMs: 72000, changedFileCount: 0, ...over } });

describe("turnOf", () => {
  it("reads the summary and drops zero kinds", () => {
    const turn = turnOf({ turn: { durationMs: 72000, stats: { steps: 5, tools: 3, failedTools: 1, kinds: { read: 2, command: 1, edit: 0 } }, changedFileCount: 0 } });
    expect(turn?.stats?.kinds).toEqual({ read: 2, command: 1 });
    expect(turn?.durationMs).toBe(72000);
  });

  it("accepts a summary without a status and rejects non-turn payloads", () => {
    expect(turnOf(summary())?.durationMs).toBe(72000);
    expect(turnOf(undefined)).toBeUndefined();
    expect(turnOf({ taskIDs: [] })).toBeUndefined();
    expect(turnOf({ turn: "nope" })).toBeUndefined();
  });

  it("parses usage and optional fields", () => {
    const turn = turnOf(summary({ startedAt: "2026-10-16T10:00:00Z", model: "m", error: "boom", usage: { input: 10, output: 2, cacheRead: 3, cacheWrite: 0, reasoning: 1, total: 15 } }));
    expect(turn).toMatchObject({ startedAt: "2026-10-16T10:00:00Z", model: "m", error: "boom", usage: { input: 10, output: 2, cacheRead: 3, reasoning: 1, total: 15 } });
  });
});

describe("buildRows", () => {
  it("keeps a system wake as a notification when reopening Chat", () => {
    const wake = msg("wake", "2026-10-16T10:00:00Z", { channelID: "", isSelf: false, senderID: "system", status: "unconsumed" });
    expect(buildRows([wake])[0].type).toBe("message");
    expect(buildRows([{ ...wake, channelID: "ch" }])[0].type).toBe("turn");
  });
  it("orders by time and keys rows by message ID", () => {
    const user = msg("u1", "2026-10-16T10:00:00Z");
    const turn = msg("t1", "2026-10-16T10:00:00.000001Z", { isSelf: false, status: "succeeded", replyTo: "u1", payload: summary() });
    const rows = buildRows([turn, user]);
    expect(rows.map((r) => [r.type, r.id])).toEqual([["user", "u1"], ["turn", "t1"]]);
    const earlier = msg("z", "2026-10-16T10:00:00.000001Z", { isSelf: false });
    const later = msg("a", "2026-10-16T10:00:00.000002Z", { isSelf: false });
    expect(buildRows([later, earlier]).map((r) => r.id)).toEqual(["z", "a"]);
  });

  it("attaches steer messages to the latest running turn and keeps triggers standalone", () => {
    const trigger = msg("u1", "2026-10-16T10:00:00Z");
    const turn = msg("t1", "2026-10-16T10:00:01Z", { isSelf: false, status: "running", replyTo: "u1", payload: summary() });
    const steer = msg("u2", "2026-10-16T10:00:05Z");
    const nextTrigger = msg("u3", "2026-10-16T10:01:00Z");
    const next = msg("t2", "2026-10-16T10:01:01Z", { isSelf: false, status: "succeeded", replyTo: "u3", payload: summary() });
    const rows = buildRows([steer, turn, nextTrigger, next, trigger]);
    expect(rows.map((r) => [r.type, r.id])).toEqual([["user", "u1"], ["turn", "t1"], ["user", "u3"], ["turn", "t2"]]);
    expect(rows[1].type === "turn" && rows[1].steers.map((m) => m.id)).toEqual(["u2"]);
  });

  it("keeps input reported after the turn finished as its own message", () => {
    const trigger = msg("u1", "2026-03-01T17:00:00Z", { content: "三月的问题" });
    const turn = msg("t1", "2026-03-01T17:00:02Z", { isSelf: false, status: "succeeded", replyTo: "u1", payload: summary() });
    const later = msg("u2", "2026-10-30T09:00:00Z", { content: "十月的新问题" });
    const rows = buildRows([later, turn, trigger]);
    expect(rows.map((r) => [r.type, r.id])).toEqual([
      ["user", "u1"],
      ["turn", "t1"],
      ["user", "u2"],
    ]);
    expect(rows[1].type === "turn" && rows[1].steers).toEqual([]);
  });

  it("stops taking input once the latest turn is in any terminal status", () => {
    const terminal = ["succeeded", "failed", "canceled", "interrupted"];
    const steer = msg("u2", "2026-10-16T10:00:05Z");
    for (const status of terminal) {
      const trigger = msg("u1", "2026-10-16T10:00:00Z");
      const turn = msg("t1", "2026-10-16T10:00:01Z", { isSelf: false, status, replyTo: "u1", payload: summary() });
      const rows = buildRows([steer, turn, trigger]);
      expect(rows.map((r) => [r.type, r.id])).toEqual([
        ["user", "u1"],
        ["turn", "t1"],
        ["user", "u2"],
      ]);
    }
    const trigger = () => msg("u1", "2026-10-16T10:00:00Z");
    const running = (over: Partial<Message> = {}) =>
      msg("t1", "2026-10-16T10:00:01Z", { isSelf: false, status: "running", replyTo: "u1", payload: summary({ durationMs: 0 }), ...over });
    const input = (id: string, time: string, over: Partial<Message> = {}) => msg(id, time, { content: "再补充一点", ...over });
    const controls: { where: string; items: Message[]; rows: [string, string][]; steers: [string, string[]][] }[] = [
      { where: "刚开启，无正文且零时长", items: [trigger(), running(), input("u2", "2026-10-16T10:00:05Z")], rows: [["user", "u1"], ["turn", "t1"]], steers: [["t1", ["u2"]]] },
      { where: "已流出部分正文", items: [trigger(), running({ content: "Working", payload: summary({ durationMs: 0, stats: { steps: 1, texts: 1 } }) }), input("u2", "2026-10-16T10:00:05Z")], rows: [["user", "u1"], ["turn", "t1"]], steers: [["t1", ["u2"]]] },
      { where: "来源写入 12s 已运行时长，输入晚 30s", items: [trigger(), running({ payload: summary({ durationMs: 12000 }) }), input("u2", "2026-10-16T10:00:31Z")], rows: [["user", "u1"], ["turn", "t1"]], steers: [["t1", ["u2"]]] },
      { where: "长回合，输入晚 24 分钟", items: [trigger(), running(), input("u2", "2026-10-16T10:24:01Z")], rows: [["user", "u1"], ["turn", "t1"]], steers: [["t1", ["u2"]]] },
      { where: "连续两条补充输入", items: [trigger(), running(), input("u2", "2026-10-16T10:00:05Z"), input("u3", "2026-10-16T10:00:09Z", { content: "还要补充" })], rows: [["user", "u1"], ["turn", "t1"]], steers: [["t1", ["u2", "u3"]]] },
      { where: "媒体型补充输入无正文", items: [trigger(), running(), input("u2", "2026-10-16T10:00:05Z", { type: "image", content: "", media: [{ type: "image", url: "media://file_1" }] })], rows: [["user", "u1"], ["turn", "t1"]], steers: [["t1", ["u2"]]] },
      { where: "段回复已消费的补充输入", items: [trigger(), msg("t1", "2026-10-16T10:00:01Z", { isSelf: false, status: "succeeded", replyTo: "u1", payload: summary() }), input("u2", "2026-10-16T10:00:05Z"), msg("t2", "2026-10-16T10:00:06Z", { isSelf: false, status: "running", replyTo: "u2", payload: summary({ durationMs: 0 }) }), input("u3", "2026-10-16T10:00:09Z")], rows: [["user", "u1"], ["turn", "t1"], ["user", "u2"], ["turn", "t2"]], steers: [["t1", []], ["t2", ["u3"]]] },
    ];
    for (const c of controls) {
      const rows = buildRows(c.items);
      expect(rows.map((r) => [r.type, r.id]), c.where).toEqual(c.rows);
      expect(rows.flatMap((r) => (r.type === "turn" ? [[r.id, r.steers.map((m) => m.id)] as [string, string[]]] : [])), c.where).toEqual(c.steers);
    }
  });

  it("keeps later input standalone while the following turn still takes its own steers", () => {
    const trigger = msg("u1", "2026-10-16T10:00:00Z");
    const done = msg("t1", "2026-10-16T10:00:01Z", { isSelf: false, status: "succeeded", replyTo: "u1", payload: summary() });
    const late = msg("u2", "2026-10-16T10:05:00Z");
    const nextTrigger = msg("u3", "2026-10-16T10:06:00Z");
    const running = msg("t2", "2026-10-16T10:06:01Z", { isSelf: false, status: "running", replyTo: "u3", payload: summary() });
    const steer = msg("u4", "2026-10-16T10:06:05Z");
    const rows = buildRows([steer, running, nextTrigger, late, done, trigger]);
    expect(rows.map((r) => [r.type, r.id])).toEqual([
      ["user", "u1"],
      ["turn", "t1"],
      ["user", "u2"],
      ["user", "u3"],
      ["turn", "t2"],
    ]);
    expect(rows[1].type === "turn" && rows[1].steers).toEqual([]);
    expect(rows[4].type === "turn" && rows[4].steers.map((m) => m.id)).toEqual(["u4"]);
  });

  it("keeps an orphan user message standalone", () => {
    const turn = msg("t1", "2026-10-16T10:00:01Z", { isSelf: false, status: "succeeded", payload: summary() });
    const orphan = msg("u0", "2026-10-16T09:00:00Z");
    const rows = buildRows([turn, orphan]);
    expect(rows.map((r) => r.id)).toEqual(["u0", "t1"]);
  });

  it("renders assistant messages without a status as plain messages", () => {
    expect(buildRows([msg("d", "2026-10-16T10:00:00Z", { isSelf: false, content: "报告" })])[0].type).toBe("message");
  });
});

describe("wording", () => {
  it("builds the kinds sentence in fixed order without tool names", () => {
    expect(kindsSentence({ command: 3, read: 4 })).toBe("读取 4 项，执行 3 条命令");
    expect(kindsSentence({})).toBe("");
    expect(kindsSentence({ edit: 1 }, true)).toBe("正在修改 1 项");
  });

  it("renders ordered natural-language summaries from payload.toolSummary", () => {
    const parsed = turnToolSummaryOf({
      toolSummary: {
        items: [
          { kind: "search", name: "channel.history", count: 2, failed: 1 },
          { kind: "read", name: "table.read", count: 1, failed: 0 },
          { kind: "edit", name: "table.upsert", count: 3, failed: 1 },
        ],
        totalTools: 6,
        failedTools: 2,
      },
    });
    expect(parsed).toBeDefined();
    expect(toolSummarySentence(parsed)).toBe("检索群聊 2 次、读取表格 1 次、更新表格 3 次");
    const base = { durationMs: 16000, changedFileCount: 0 };
    expect(turnHeadlineParts(base, "succeeded", parsed)).toEqual({
      main: "已处理 16 秒 · 检索群聊 2 次、读取表格 1 次、更新表格 3 次",
      suffix: "2 项自愈",
      suffixTone: "healed",
    });
    expect(turnHeadlineParts(base, "failed", parsed)).toEqual({
      main: "处理失败 16 秒 · 检索群聊 2 次、读取表格 1 次、更新表格 3 次",
      suffix: "2 项失败",
      suffixTone: "failed",
    });
  });

  it("distinguishes outbox read/draft/send, table schema vs data updates, and automation reads in zh-Hans and en", () => {
    const summary = turnToolSummaryOf({
      toolSummary: {
        items: [
          { kind: "read", name: "outbox.list", count: 1, failed: 0 },
          { kind: "command", name: "outbox.draft", count: 1, failed: 0 },
          { kind: "edit", name: "table.create", count: 1, failed: 0 },
          { kind: "edit", name: "table.upsert", count: 2, failed: 1 },
          { kind: "read", name: "automation.list", count: 1, failed: 0 },
          { kind: "command", name: "outbox.send", count: 1, failed: 0 },
        ],
        totalTools: 7,
        failedTools: 1,
      },
    });
    expect(toolSummarySentence(summary)).toBe(
      "查看发件箱 1 次、草拟 1 条消息、调整表格结构 1 次、更新表格 2 次、查看自动化 1 次、请求外发 1 次",
    );
    expect(turnHeadlineParts({ durationMs: 5000, changedFileCount: 0 }, "succeeded", summary)).toEqual({
      main: "已处理 5 秒 · 查看发件箱 1 次、草拟 1 条消息、调整表格结构 1 次、更新表格 2 次、查看自动化 1 次、请求外发 1 次",
      suffix: "1 项自愈",
      suffixTone: "healed",
    });

    chooseLocale("en");
    try {
      expect(toolSummarySentence(summary)).toBe(
        "checked outbox 1 time, drafted 1 message, updated table schema 1 time, updated tables 2 times, checked automations 1 time, requested outbound 1 time",
      );
      expect(turnHeadlineParts({ durationMs: 5000, changedFileCount: 0 }, "succeeded", summary)).toEqual({
        main: "Processed 5 s · checked outbox 1 time, drafted 1 message, updated table schema 1 time, updated tables 2 times, checked automations 1 time, requested outbound 1 time",
        suffix: "1 recovered",
        suffixTone: "healed",
      });
    } finally {
      chooseLocale("zh-Hans");
    }
  });

  it("reports denied or retried outbox.send calls as outbound requests rather than sent messages", () => {
    const denied = turnToolSummaryOf({
      toolSummary: {
        items: [{ kind: "command", name: "outbox.send", count: 1, failed: 1 }],
        totalTools: 1,
        failedTools: 1,
      },
    });
    expect(turnHeadlineParts({ durationMs: 4000, changedFileCount: 0 }, "succeeded", denied)).toEqual({
      main: "已处理 4 秒 · 请求外发 1 次",
      suffix: "1 项自愈",
      suffixTone: "healed",
    });

    const retried = turnToolSummaryOf({
      toolSummary: {
        items: [{ kind: "command", name: "outbox.send", count: 2, failed: 1 }],
        totalTools: 2,
        failedTools: 1,
      },
    });
    chooseLocale("en");
    try {
      expect(turnHeadlineParts({ durationMs: 4000, changedFileCount: 0 }, "succeeded", denied)).toEqual({
        main: "Processed 4 s · requested outbound 1 time",
        suffix: "1 recovered",
        suffixTone: "healed",
      });
      expect(turnHeadlineParts({ durationMs: 6000, changedFileCount: 0 }, "succeeded", retried)).toEqual({
        main: "Processed 6 s · requested outbound 2 times",
        suffix: "1 recovered",
        suffixTone: "healed",
      });
    } finally {
      chooseLocale("zh-Hans");
    }
  });

  it("renders the collapsed headline per status with graceful legacy fallback", () => {
    const base = { durationMs: 72000, changedFileCount: 0 };
    expect(turnHeadline({ ...base, stats: { steps: 14, texts: 1, reasoning: 0, tools: 13, failedTools: 0, kinds: { command: 3, read: 10 } } }, "succeeded")).toBe("已处理 1 分 12 秒 · 读取 10 项，执行 3 条命令");
    expect(turnHeadline({ ...base, stats: { steps: 14, texts: 1, reasoning: 0, tools: 13, failedTools: 0, kinds: {} } }, "succeeded")).toBe("已处理 1 分 12 秒 · 13 次工具调用");
    expect(turnHeadline({ ...base, stats: { steps: 2, texts: 0, reasoning: 0, tools: 2, failedTools: 1, kinds: { edit: 2 } } }, "failed")).toBe("处理失败 1 分 12 秒 · 修改 2 项 · 1 项失败");
    expect(turnHeadline({ ...base, stats: { steps: 2, texts: 1, reasoning: 0, tools: 2, failedTools: 1, kinds: { edit: 2 } } }, "succeeded")).toBe("已处理 1 分 12 秒 · 修改 2 项 · 1 项自愈");
    expect(turnHeadline({ ...base, changedFileCount: 3 }, "succeeded")).toBe("已处理 1 分 12 秒 · 修改 3 个文件");
    expect(turnHeadline(base, "canceled")).toBe("已停止 1 分 12 秒");
    expect(turnHeadline(base, "interrupted")).toBe("已中断 1 分 12 秒");
    expect(turnHeadline(base, "running")).toBe("处理中");
    expect(turnHeadline(base, "")).toBe("");
  });

  it("formats spans and clocks", () => {
    expect(formatSpan(9_400)).toBe("9 秒");
    expect(formatSpan(65_000)).toBe("1 分 5 秒");
    expect(formatSpan(3_720_000)).toBe("1 小时 2 分");
    expect(formatClock(23_900)).toBe("0:23");
  });

  it("continues a running duration on the client clock", () => {
    const started = Date.parse("2026-10-16T10:00:00Z");
    const turn = { startedAt: "2026-10-16T10:00:00Z", durationMs: 1000, changedFileCount: 0 };
    expect(runningElapsed(turn, started + 23_000)).toBe(23_000);
    expect(runningElapsed({ ...turn, startedAt: undefined }, started)).toBe(1000);
  });

  it("categorizes mcp.* tools into the mcp summary bucket and formats zh-Hans and en headlines", () => {
    expect(summaryBucketOf({ kind: "command", name: "mcp.kb.doc_write", count: 1, failed: 0 })).toBe("mcp");
    expect(summaryBucketOf({ kind: "read", name: "mcp.list", count: 1, failed: 0 })).toBe("mcp");
    expect(summaryBucketOf({ kind: "read", name: "mcp.resource_read", count: 1, failed: 0 })).toBe("mcp");

    const oneMcp = turnToolSummaryOf({
      toolSummary: {
        items: [{ kind: "command", name: "mcp.kb.doc_write", count: 1, failed: 0 }],
        totalTools: 1,
        failedTools: 0,
      },
    });
    const multiMcp = turnToolSummaryOf({
      toolSummary: {
        items: [
          { kind: "command", name: "mcp.kb.doc_write", count: 1, failed: 0 },
          { kind: "read", name: "mcp.resource_read", count: 2, failed: 0 },
        ],
        totalTools: 3,
        failedTools: 0,
      },
    });

    expect(toolSummarySentence(oneMcp)).toBe("调用 1 次 MCP 工具");
    expect(toolSummarySentence(multiMcp)).toBe("调用 3 次 MCP 工具");

    chooseLocale("en");
    try {
      expect(toolSummarySentence(oneMcp)).toBe("called 1 MCP tool");
      expect(toolSummarySentence(multiMcp)).toBe("called 3 MCP tools");
    } finally {
      chooseLocale("zh-Hans");
    }
  });

  it("preserves outcome and truncatedBytes in turnPayloadOf and counts unique unknown outcomes", () => {
    const meta = turnPayloadOf({
      projectionVersion: 2,
      callCards: [
        { blockID: "b1", name: "mcp.kb.flaky_write", status: "failed", outcome: "unknown" },
        { blockID: "b2", name: "mcp.kb.big_read", status: "succeeded", output: "head...tail", outputTruncated: true, truncatedBytes: 67584 },
      ],
    });
    expect(meta.callCards).toHaveLength(2);
    expect(meta.callCards[0]).toMatchObject({ blockID: "b1", outcome: "unknown", truncatedBytes: undefined });
    expect(meta.callCards[1]).toMatchObject({ blockID: "b2", outcome: undefined, truncatedBytes: 67584 });

    expect(
      countUnknownOutcomes(meta.callCards, [
        { id: "b1", position: 0, type: "tool", data: { name: "mcp.kb.flaky_write", outcome: "unknown" } },
      ]),
    ).toBe(1);
    expect(
      countUnknownOutcomes(meta.callCards, [
        { id: "b1", position: 0, type: "tool", data: { name: "mcp.kb.flaky_write", outcome: "unknown" } },
        { id: "b3", position: 2, type: "tool", data: { name: "mcp.kb.other_write", outcome: "unknown" } },
      ]),
    ).toBe(2);

    expect(formatBinaryBytes(512)).toBe("512 B");
    expect(formatBinaryBytes(67584)).toBe("66 KiB");
    expect(formatBinaryBytes(1048576)).toBe("1.0 MiB");
  });

  it("surfaces unknown outcomes in turnHeadlineParts without marking them as self-healed (U-10)", () => {
    const base = { durationMs: 4000, changedFileCount: 0 };
    const singleUnknown = turnToolSummaryOf({
      toolSummary: {
        items: [{ kind: "command", name: "mcp.kb.flaky_write", count: 1, failed: 1 }],
        totalTools: 1,
        failedTools: 1,
      },
    });
    const mixedSummary = turnToolSummaryOf({
      toolSummary: {
        items: [
          { kind: "command", name: "mcp.kb.flaky_write", count: 1, failed: 1 },
          { kind: "edit", name: "table.upsert", count: 2, failed: 1 },
        ],
        totalTools: 3,
        failedTools: 2,
      },
    });

    expect(turnHeadlineParts(base, "succeeded", singleUnknown, undefined, 1)).toEqual({
      main: "已处理 4 秒 · 调用 1 次 MCP 工具",
      suffix: "1 项结果未知",
      suffixTone: "warning",
    });
    expect(turnHeadline(base, "succeeded", singleUnknown, 1)).toBe("已处理 4 秒 · 调用 1 次 MCP 工具 · 1 项结果未知");
    expect(turnHeadlineParts(base, "succeeded", mixedSummary, undefined, 1)).toEqual({
      main: "已处理 4 秒 · 调用 1 次 MCP 工具、更新表格 2 次",
      suffix: "1 项结果未知 · 1 项自愈",
      suffixTone: "warning",
    });

    chooseLocale("en");
    try {
      expect(turnHeadlineParts(base, "succeeded", singleUnknown, undefined, 1)).toEqual({
        main: "Processed 4 s · called 1 MCP tool",
        suffix: "1 outcome unknown",
        suffixTone: "warning",
      });
      expect(turnHeadlineParts(base, "succeeded", singleUnknown, undefined, 2)).toEqual({
        main: "Processed 4 s · called 1 MCP tool",
        suffix: "2 outcomes unknown",
        suffixTone: "warning",
      });
      expect(turnHeadlineParts(base, "succeeded", mixedSummary, undefined, 1)).toEqual({
        main: "Processed 4 s · called 1 MCP tool, updated tables 2 times",
        suffix: "1 outcome unknown · 1 recovered",
        suffixTone: "warning",
      });
    } finally {
      chooseLocale("zh-Hans");
    }
  });

  it("includes mcp in builtinDomains so mcp.* tools are never misclassified as plugin functions", () => {
    expect(builtinDomains.has("mcp")).toBe(true);
    expect(originalCall({ name: "mcp.kb.doc_write", output: JSON.stringify({ ok: true }) }, "succeeded")).toBeUndefined();
    expect(originalCall({ name: "mcp.list", output: JSON.stringify({ items: [] }) }, "succeeded")).toBeUndefined();
    expect(originalCall({ name: "custom_plugin.sync", output: JSON.stringify({ ok: true }) }, "succeeded")).toBeDefined();
  });
});

describe("live streaming model", () => {
  it("accumulates typed text deltas and ignores unrelated frames", () => {
    let live = applyFrame(undefined, { type: "submessage.delta", messageID: "t", submessageID: "e1.0", blockType: "text", delta: "你" });
    live = applyFrame(live, { type: "submessage.delta", messageID: "t", submessageID: "e1.0", blockType: "text", delta: "好" });
    expect(live).toEqual({
      messageID: "t",
      text: "你好",
      reasoning: "",
      activeTool: undefined,
      blocks: [{ id: "e1.0", type: "text", text: "你好" }],
    });
    expect(applyFrame(live, { type: "done" })).toEqual(live);
    expect(applyFrame(live, { type: "submessage.delta", messageID: "t2", submessageID: "e2.0", blockType: "text", delta: "a" })).toEqual({
      messageID: "t2",
      text: "a",
      reasoning: "",
      activeTool: undefined,
      blocks: [{ id: "e2.0", type: "text", text: "a" }],
    });
  });

  it("stages untyped deltas as pending so reasoning never leaks into live text before snapshot arrival", () => {
    let live = applyFrame(undefined, { type: "submessage.delta", messageID: "t", submessageID: "r1", delta: "先分析" });
    expect(live?.text).toBe("");
    expect(live?.reasoning).toBe("");
    expect(live?.blocks).toEqual([{ id: "r1", type: "pending", text: "先分析" }]);
    live = applyFrame(live, { type: "submessage", messageID: "t", submessage: { id: "r1", position: 0, type: "reasoning", content: "先分析原因", media: [], mentions: [] } });
    expect(live?.text).toBe("");
    expect(live?.reasoning).toBe("先分析原因");
    expect(live?.blocks[0]).toMatchObject({ id: "r1", type: "reasoning", text: "先分析原因" });
  });

  it("appends text deltas, separates reasoning, tracks activeTool, and replaces from complete submessage", () => {
    let live = applyFrame(undefined, { type: "submessage.delta", messageID: "t", submessageID: "r1", blockType: "reasoning", delta: "思考中" });
    expect(live?.text).toBe("");
    expect(live?.reasoning).toBe("思考中");

    live = applyFrame(live, {
      type: "submessage",
      messageID: "t",
      submessage: { id: "tool1", position: 1, type: "tool", status: "running", data: { name: "table.read", title: "读取表格", kind: "read" } as never },
    });
    expect(live?.activeTool).toEqual({ id: "tool1", name: "table.read", title: "读取表格", kind: "read", status: "running" });

    live = applyFrame(live, {
      type: "submessage",
      messageID: "t",
      submessage: { id: "tool1", position: 1, type: "tool", status: "succeeded", data: { name: "table.read", title: "读取表格", kind: "read" } as never },
    });
    expect(live?.activeTool).toBeUndefined();

    live = applyFrame(live, { type: "submessage", messageID: "t", submessage: { id: "e1.0", position: 2, type: "text", content: "你好", media: [], mentions: [] } });
    live = applyFrame(live, { type: "submessage.delta", messageID: "t", submessageID: "e1.0", blockType: "text", delta: "，完成" });
    expect(live?.text).toBe("你好，完成");
    expect(live?.reasoning).toBe("思考中");

    live = applyFrame(live, { type: "submessage", messageID: "t", submessage: { id: "e1.0", position: 2, type: "text", content: "终态", media: [], mentions: [] } });
    expect(live?.text).toBe("终态");
  });
});
