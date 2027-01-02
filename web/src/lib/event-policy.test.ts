import { describe, expect, it } from "vitest";
import { eventsChinese, eventsEnglish } from "@/locales/events";
import {
  domainOf,
  durableEventType,
  eventVisualKind,
  isAllowedChannelEvent,
  matchPattern,
  packDotMatrix,
  patternDomains,
  validateEventPattern,
  validEventName,
  type EventDomain,
  type OutcomeDotItem,
} from "./event-policy";

// Exact list matching internal/base/event/policy.go BuiltinEvents()
const VISIBLE_BUILTIN_EVENTS = [
  "message.created",
  "message.updated",
  "message.removed",
  "subsession.updated",
  "channel.updated",
  "channel.status",
  "channel.offline",
  "directory.updated",
  "run.finished",
  "pending_action.updated",
  "outbox.drafted",
  "outbox.updated",
  "outbox.finished",
  "bot.updated",
  "plugin.changed",
  "plugin.config_changed",
  "plugin.view_event",
  "system.alert",
  "system.attention_reminder",
  "system.custom_notification",
] as const;

describe("event-policy (Go parity)", () => {
  it("has both EN and ZH translations for every visible builtin event (M8)", () => {
    for (const name of VISIBLE_BUILTIN_EVENTS) {
      expect(validEventName(name), name).toBe(true);
      expect(eventsEnglish.eventNames[name], `EN missing ${name}`).toBeTruthy();
      expect(eventsChinese.eventNames[name], `ZH missing ${name}`).toBeTruthy();
    }
    for (const removed of [
      "contact.updated",
      "contact.removed",
      "group.updated",
      "group.removed",
      "group.membersChanged",
    ]) {
      expect(eventsEnglish.eventNames[removed], `EN still has ${removed}`).toBeUndefined();
      expect(eventsChinese.eventNames[removed], `ZH still has ${removed}`).toBeUndefined();
    }
  });

  it("classifies domains strictly by unified prefix table", () => {
    const cases: Array<[string, EventDomain]> = [
      ["run.finished", "automation"],
      ["run.failed", "automation"],
      ["outbox.drafted", "automation"],
      ["outbox.finished", "automation"],
      ["pending_action.updated", "automation"],
      ["automation.updated", "automation"],
      ["bot.updated", "system"],
      ["plugin.changed", "system"],
      ["plugin.config_changed", "system"],
      ["system.health", "system"],
      ["system.alert", "system"],
      ["system.attention_reminder", "system"],
      ["system.custom_notification", "system"],
      ["system.notification_desktop", "system"],
      ["system.notification_health", "system"],
      ["chat.approval.updated", "system"],
      ["chat.session.updated", "system"],
      ["view.kv_changed", "system"],
      ["event.outcome_updated", "system"],
      ["morning.events.gap", "system"],
      ["webhook.test", "system"],
      ["directory.updated", "channel"],
      ["message.created", "channel"],
      ["subsession.updated", "channel"],
      ["channel.updated", "channel"],
      ["channel.status", "channel"],
      ["slack.database.changed", "channel"],
      ["rpa.invoice.failed", "channel"],
    ];
    for (const [name, want] of cases) {
      expect(domainOf(name), name).toBe(want);
    }
  });

  it("enforces strict event name grammar and closed standard prefixes (M3)", () => {
    for (const name of [
      "message.created",
      "subsession.updated",
      "channel.updated",
      "discord.process.changed",
      "slack.database.changed",
      "rpa.invoice.failed",
      "a.b.c.d",
    ]) {
      expect(validEventName(name), name).toBe(true);
      expect(isAllowedChannelEvent(name), name).toBe(true);
    }

    for (const bad of [
      "",
      "custom",
      "a.b.c.d.e",
      "group.membersChanged",
      "Slack.event",
      "slack.事件",
      "rpa_1.step-2",
      "1a.b",
    ]) {
      expect(validEventName(bad), bad).toBe(false);
      expect(isAllowedChannelEvent(bad), bad).toBe(false);
    }

    for (const closedOrReserved of [
      "message.create",
      "contact.foo",
      "contact.updated",
      "group.updated",
      "session.updated",
      "submessage.updated",
      "channel.status",
      "channel.offline",
      "webhook.test",
      "directory.updated",
      "outbox.updated",
      "chat.session.updated",
    ]) {
      expect(isAllowedChannelEvent(closedOrReserved), closedOrReserved).toBe(false);
    }
  });

  it("matches Go path.Match patterns case-sensitively", () => {
    expect(matchPattern("slack.*", "slack.database.changed")).toBe(true);
    expect(matchPattern("slack.*", "Slack.database.changed")).toBe(false);
    expect(matchPattern("*.failed", "rpa.invoice.failed")).toBe(true);
    expect(matchPattern("rpa.step_?", "rpa.step_1")).toBe(true);
    expect(matchPattern("rpa.step_?", "rpa.step_12")).toBe(false);
    expect(matchPattern("bad[", "bad[")).toBe(false);
  });

  it("validates webhook and automation patterns identically to Go ValidatePattern (M7)", () => {
    const webhookValid = [
      "message.created",
      "message.*",
      "message[.]*",
      "slack.*",
      "run.*",
      "run[.]*",
      "automation.*",
      "system.*",
      "directory.*",
      "directory.updated",
      "outbox.updated",
      "*.failed",
      "*",
      "rpa.step_?",
      "bot.updated",
      "plugin.changed",
      "channel.updated",
      "channel.status",
      "channel.offline",
      "channel.off*",
      "channel.stat*",
      "channel.*",
      "subsession.updated",
      "subsession.*",
    ];
    for (const p of webhookValid) {
      expect(validateEventPattern(p, "webhook"), p).toBeNull();
    }

    const webhookInvalid = [
      "",
      " ",
      "a b",
      "a/b",
      "bad[",
      "custom",
      "Slack.Event",
      "message.create",
      "channel.foo",
      "sync.delta",
      "sync.*",
      "sync.delt[a]",
      "tools.changed",
      "tools.*",
      "resources.changed",
      "resources.*",
      "event.outcome_updated",
      "event.*",
      "event.outcome_update[d]",
      "morning.events.gap",
      "morning.*",
      "plugin.view_event",
      "view.kv_changed",
      "view.*",
      "webhook.test",
      "webhook.*",
      "chat.approval.updated",
      "chat.session.updated",
      "chat.*",
      "ch[a]t.*",
      "chat.foo.*",
      "chat.[a-z][a-z]",
      "ch[a]t.[a-z][a-z]",
      "contact.*",
      "contact.updated",
      "group.*",
      "group.updated",
      "session.*",
      "submessage.*",
      "message.delet*",
      "subsession.create*",
      "channel.foo*",
      "message[.]delet*",
      "subsession[.]create*",
      "message\\.delet*",
      "chat[.]*",
    ];
    for (const p of webhookInvalid) {
      expect(validateEventPattern(p, "webhook"), p).not.toBeNull();
    }

    const autoValid = [
      "slack.alert",
      "slack.*",
      "rpa.*",
      "rpa.invoice.*",
      "channel.*",
      "channel.updated",
      "channel.offline",
      "channel.off*",
      "channel.offlin[e]",
      "subsession.updated",
      "subsession.*",
    ];
    for (const p of autoValid) {
      expect(validateEventPattern(p, "automation"), p).toBeNull();
    }

    const autoInvalid = [
      "",
      "*",
      "*.failed",
      "we*",
      "we*.failed",
      ".foo",
      "?foo.bar",
      "bad[",
      "a/b",
      "custom",
      "Slack.*",
      "message.created",
      "message.*",
      "run.*",
      "run.finished",
      "automation.*",
      "outbox.*",
      "outbox.updated",
      "pending_action.*",
      "bot.*",
      "plugin.*",
      "system.*",
      "directory.*",
      "directory.updated",
      "chat.*",
      "view.*",
      "event.*",
      "morning.*",
      "webhook.*",
      "sync.*",
      "tools.*",
      "resources.*",
      "contact.*",
      "group.*",
      "session.*",
      "submessage.*",
      "channel.status",
      "channel.foo",
      "channel.stat*",
      "message.delet*",
      "subsession.create*",
      "message[.]delet*",
      "subsession[.]create*",
      "run.[a-z][a-z]",
      "[r]un.[a-z][a-z]",
      "outbox.[a-z][a-z]",
      "chat.[a-z][a-z]",
      "message.[a-z][a-z]",
      "sync.delta",
      "sync.delt[a]",
      "channel.statu[s]",
      "tools.changed",
      "resources.changed",
      "event.outcome_updated",
      "plugin.view_event",
      "view.kv_changed",
    ];
    for (const p of autoInvalid) {
      expect(validateEventPattern(p, "automation"), p).not.toBeNull();
    }
  });

  it("matches Go TestPatternDomains matrix 100% (excluding non-deliverable prefixes)", () => {
    const cases: Array<[string, EventDomain[]]> = [
      ["slack.*", ["channel"]],
      ["slack.alert", ["channel"]],
      ["message.*", ["channel"]],
      ["directory.*", ["channel"]],
      ["run.*", ["automation"]],
      ["run.finished", ["automation"]],
      ["outbox.*", ["automation"]],
      ["pending_action.*", ["automation"]],
      ["automation.*", ["automation"]],
      ["bot.*", ["system"]],
      ["plugin.*", ["system"]],
      ["system.*", ["system"]],
      ["run*", ["channel", "automation"]],
      ["out*", ["channel", "automation"]],
      ["a*", ["channel", "automation"]],
      ["b*", ["channel", "system"]],
      ["s*", ["channel", "system"]],
      ["p*", ["channel", "automation", "system"]],
      ["c*", ["channel"]],
      ["v*", ["channel"]],
      ["e*", ["channel"]],
      ["m*", ["channel"]],
      ["w*", ["channel"]],
      ["we*", ["channel"]],
      ["[cw]*", ["channel"]],
      ["[rb]*", ["channel", "automation", "system"]],
      ["[r]un.*", ["automation"]],
      ["run[.]*", ["automation"]],
      ["run\\.*", ["automation"]],
      ["[r][u][n][.]*", ["automation"]],
      ["run[._]*", ["channel", "automation"]],
      ["[b]ot.*", ["system"]],
      ["bot[.]*", ["system"]],
      ["????.*", ["channel"]],
      ["???.*", ["channel", "automation", "system"]],
      ["*", ["channel", "automation", "system"]],
      ["*.failed", ["channel", "automation", "system"]],
    ];
    for (const [pattern, want] of cases) {
      expect(patternDomains(pattern), pattern).toEqual(want);
    }
  });

  it("packs 3x3 outcome dot matrices with exact layout and overflow priority", () => {
    const makeDot = (id: string, state: OutcomeDotItem["state"]): OutcomeDotItem => ({
      id,
      name: id,
      state,
      detail: state,
    });

    expect(packDotMatrix([makeDot("a", "ok")]).cols).toBe(1);
    expect(packDotMatrix([makeDot("a", "ok"), makeDot("b", "bad")]).cols).toBe(2);
    expect(packDotMatrix([makeDot("a", "ok"), makeDot("b", "bad"), makeDot("c", "run")]).cols).toBe(3);

    const four = packDotMatrix([
      makeDot("1", "ok"),
      makeDot("2", "ok"),
      makeDot("3", "ok"),
      makeDot("4", "bad"),
    ]);
    expect(four.cols).toBe(2);
    expect(four.overflow).toBe(0);
    expect(four.visible.map((d) => d.id)).toEqual(["1", "2", "3", "4"]);

    const thirteen: OutcomeDotItem[] = [
      makeDot("ok1", "ok"),
      makeDot("m1", "merged"),
      makeDot("ok2", "ok"),
      makeDot("ok3", "ok"),
      makeDot("warn1", "warn"),
      makeDot("ok4", "ok"),
      makeDot("bad1", "bad"),
      makeDot("ok5", "ok"),
      makeDot("run1", "run"),
      makeDot("ok6", "ok"),
      makeDot("bad2", "bad"),
      makeDot("ok7", "ok"),
      makeDot("ok8", "ok"),
    ];
    const packed = packDotMatrix(thirteen);
    expect(packed.cols).toBe(3);
    expect(packed.overflow).toBe(5);
    expect(packed.visible).toHaveLength(8);
    expect(packed.visible.map((d) => d.state)).toEqual([
      "bad",
      "bad",
      "run",
      "warn",
      "ok",
      "ok",
      "ok",
      "ok",
    ]);
  });

  it("enforces Go path.Match class negation, Unicode ? rune matching, and 128-byte limit", () => {
    expect(matchPattern("[!r]un.*", "run.finished")).toBe(true);
    expect(matchPattern("[!r]un.*", "!un.finished")).toBe(true);
    expect(matchPattern("[!r]un.*", "sun.finished")).toBe(false);

    expect(matchPattern("[^r]un.*", "run.finished")).toBe(false);
    expect(matchPattern("[^r]un.*", "sun.finished")).toBe(true);

    expect(matchPattern("rpa.?", "rpa.😀")).toBe(true);
    expect(matchPattern("rpa.?", "rpa.😀😀")).toBe(false);

    const name128 = `slack.${"a".repeat(122)}`;
    expect(name128.length).toBe(128);
    expect(validateEventPattern(name128, "webhook")).toBeNull();
    expect(validateEventPattern(name128, "automation")).toBeNull();

    const name129 = `slack.${"a".repeat(123)}`;
    expect(name129.length).toBe(129);
    expect(validateEventPattern(name129, "webhook")).toBe("invalid");
    expect(validateEventPattern(name129, "automation")).toBe("invalid");

    expect(durableEventType("message.created")).toBe(true);
    expect(durableEventType("subsession.updated")).toBe(true);
    expect(durableEventType("channel.updated")).toBe(true);
    expect(durableEventType("channel.offline")).toBe(true);
    expect(durableEventType("slack.database.changed")).toBe(true);
    expect(durableEventType("channel.status")).toBe(false);
    expect(durableEventType("directory.updated")).toBe(false);
    expect(durableEventType("outbox.updated")).toBe(false);
    expect(eventVisualKind("channel.offline")).toBe("channel");
    expect(eventVisualKind("directory.updated")).toBe("people");
    expect(eventVisualKind("outbox.updated")).toBe("outbox");
    expect(durableEventType("contact.updated")).toBe(false);
    expect(durableEventType("sync.delta")).toBe(false);
    expect(durableEventType("run.finished")).toBe(false);
    expect(durableEventType("plugin.view_event")).toBe(false);
    expect(durableEventType("event.outcome_updated")).toBe(false);
  });

  it("supports plugin v2 custom events (including 132/136-byte names and durability) while reserving internal remote and channel lifecycle events", () => {
    const long132 = `plugin.${"p".repeat(60)}.${"a".repeat(64)}`;
    const long136 = `plugin.${"p".repeat(64)}.${"a".repeat(64)}`;
    const tooLong137 = `plugin.${"p".repeat(65)}.${"a".repeat(64)}`;
    expect(long132.length).toBe(132);
    expect(long136.length).toBe(136);

    for (const name of ["plugin.daily-chat-analyst.digest_ready", "plugin.cycle-guard.ping", long132, long136]) {
      expect(durableEventType(name)).toBe(true);
      expect(validateEventPattern(name, "automation")).toBeNull();
      expect(validateEventPattern(name, "webhook")).toBeNull();
    }
    expect(durableEventType(tooLong137)).toBe(false);
    expect(validateEventPattern(tooLong137, "automation")).toBe("invalid");
    expect(validateEventPattern(tooLong137, "webhook")).toBe("invalid");

    expect(durableEventType("plugin.changed")).toBe(false);
    expect(durableEventType("plugin.config_changed")).toBe(false);
    expect(durableEventType("plugin.view_event")).toBe(false);
    expect(validateEventPattern("plugin.changed", "automation")).toBe("excluded");
    expect(validateEventPattern("plugin.*", "automation")).toBe("excluded");
    expect(validateEventPattern("remote.updated", "webhook")).toBe("excluded");
    expect(validateEventPattern("channel.directory.updated", "webhook")).toBe("excluded");
    expect(validateEventPattern("channel.removed", "webhook")).toBe("excluded");
  });
});
