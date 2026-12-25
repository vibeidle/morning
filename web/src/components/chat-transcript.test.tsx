// @vitest-environment jsdom
import { chatText } from "@/locales/chat";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { shared } from "@/locales/shared";
import { chooseLocale } from "@/locales/locale-state";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { beforeEach, afterEach, expect, it, vi } from "vitest";
import { AgentTranscript } from "./agent-transcript";
import { ChatTranscript, defaultTranscriptStyle } from "./chat-transcript";
import { ApiError, client, type Message } from "@/lib/api";

beforeEach(() => chooseLocale("zh-Hans"));

const base = { channelID: "ch_1", sessionID: "s1", type: "text" as const, time: "2026-10-20T10:00:00Z" };
const prompt: Message = { ...base, id: "u1", senderID: "alice", senderName: "Alice", isSelf: true, content: "请总结这次改动" };
const turn = {
  ...base,
  id: "t1",
  time: "2026-10-20T10:00:01Z",
  senderID: "assistant",
  senderName: "Morning",
  isSelf: false,
  status: "succeeded",
  replyTo: "u1",
  content: "最终回答",
  payload: { turn: { durationMs: 62000, changedFileCount: 0, stats: { steps: 3, texts: 1, reasoning: 0, tools: 1, failedTools: 0, kinds: { read: 1 } } } },
} satisfies Message;

/** renderWithQuery provides the query client the transcript's blocks and threads need. */
function renderWithQuery(node: ReactNode) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={query}>{node}</QueryClientProvider>);
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("defaults local agent channel types and legacy morning-cli to the agent style and every other type to IM", () => {
  expect(defaultTranscriptStyle("claude-code")).toBe("agent");
  expect(defaultTranscriptStyle("codex")).toBe("agent");
  expect(defaultTranscriptStyle("opencode")).toBe("agent");
  expect(defaultTranscriptStyle("pi")).toBe("agent");
  expect(defaultTranscriptStyle("antigravity")).toBe("agent");
  expect(defaultTranscriptStyle("morning-cli")).toBe("agent");
  expect(defaultTranscriptStyle("example-im")).toBe("im");
  expect(defaultTranscriptStyle("mock")).toBe("im");
  expect(defaultTranscriptStyle(undefined)).toBe("im");
  expect(defaultTranscriptStyle("custom-bot", "agent-turn")).toBe("agent");
  expect(defaultTranscriptStyle("claude-code", "conversation")).toBe("im");
});

it("renders morning-cli history as input plus a collapsed reply segment", async () => {
  renderWithQuery(<ChatTranscript channelID="ch_1" channelType="morning-cli" items={[prompt, turn]} />);
  expect(screen.getByText("请总结这次改动")).toBeTruthy();
  await waitFor(() => expect(screen.getByText("最终回答")).toBeTruthy());
  const duration = `${shared.durationMinutes(1)} ${shared.durationSeconds(2)}`;
  const read = formatMessage(assistantText.readCount, { count: 1 });
  const headline = screen.getByRole("button", { name: formatMessage(assistantText.activityDisclosure, { headline: `${assistantText.processed} ${duration} · ${read}`, action: assistantText.expand }) });
  expect(headline.getAttribute("aria-expanded")).toBe("false");
  expect(screen.queryByText("Alice")).toBeNull();
});

it("keeps retired opencode history in the local agent transcript view instead of IM bubbles", async () => {
  renderWithQuery(<ChatTranscript channelID="ch_oc" channelType="opencode" items={[prompt, turn]} />);
  expect(screen.getByText("请总结这次改动")).toBeTruthy();
  await waitFor(() => expect(screen.getByText("最终回答")).toBeTruthy());
  const duration = `${shared.durationMinutes(1)} ${shared.durationSeconds(2)}`;
  const read = formatMessage(assistantText.readCount, { count: 1 });
  const headline = screen.getByRole("button", { name: formatMessage(assistantText.activityDisclosure, { headline: `${assistantText.processed} ${duration} · ${read}`, action: assistantText.expand }) });
  expect(headline.getAttribute("aria-expanded")).toBe("false");
  expect(screen.queryByText("Alice")).toBeNull();
});

it("shows input reported after a finished reply as its own message behind it", async () => {
  const later: Message = { ...base, id: "u2", time: "2026-10-30T10:00:00Z", senderID: "alice", senderName: "Alice", isSelf: true, content: "十月的新问题" };
  renderWithQuery(<ChatTranscript channelID="ch_1" channelType="morning-cli" items={[prompt, turn, later]} />);
  await waitFor(() => expect(screen.getByText("最终回答")).toBeTruthy());
  expect(screen.getByText("十月的新问题")).toBeTruthy();
  const question = screen.getByText("请总结这次改动");
  const answer = screen.getByText("最终回答");
  const nextQuestion = screen.getByText("十月的新问题");
  expect(question.compareDocumentPosition(answer) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  expect(answer.compareDocumentPosition(nextQuestion) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  expect(screen.queryByText("补充要求")).toBeNull();
});

// A running reply segment keeps later input as a steer whatever else it carries: the body may be
// empty or already partial, payload.turn.durationMs is the elapsed time at write rather than a
// deadline, a long turn stays open, the segment replies to the input that triggered it, and the
// Input carries neither status nor replyTo (see pkg/channel/model/message.go). Only `status` decides.
// Keep stats from the base payload: morning-cli provider/project.go emits them for running too.
// "assistant" here is a fixture ID, not a role requirement; providers use agent:<provider>[/<name>].
const alice = { senderID: "alice", senderName: "Alice", isSelf: true, type: "text" as const };
const running = (over: Partial<Message> = {}): Message => ({ ...turn, status: "running", content: "", payload: { ...turn.payload, turn: { ...turn.payload.turn, durationMs: 0 } }, ...over });
const input = (id: string, time: string, over: Partial<Message> = {}): Message => ({ ...base, ...alice, id, time, content: "再补充一点", ...over });
const steerStates: { name: string; items: Message[]; labels: number }[] = [
  { name: "刚开启，无正文且零时长", items: [prompt, running(), input("u2", "2026-10-20T10:00:05Z")], labels: 1 },
  { name: "已流出部分正文", items: [prompt, running({ content: "Working" }), input("u2", "2026-10-20T10:00:05Z")], labels: 1 },
  { name: "来源写入 12s 已运行时长，输入晚 30s", items: [prompt, running({ payload: { ...turn.payload, turn: { ...turn.payload.turn, durationMs: 12000 } } }), input("u2", "2026-10-20T10:00:31Z")], labels: 1 },
  { name: "长回合，输入晚 24 分钟", items: [prompt, running(), input("u2", "2026-10-20T10:24:01Z")], labels: 1 },
  { name: "连续两条补充输入", items: [prompt, running(), input("u2", "2026-10-20T10:00:05Z"), input("u3", "2026-10-20T10:00:09Z")], labels: 2 },
  { name: "媒体型补充输入无正文", items: [prompt, running(), input("u2", "2026-10-20T10:00:05Z", { type: "image", content: "", media: [{ type: "image", url: "media://file_1" }] })], labels: 1 },
  { name: "段回复已消费的补充输入", items: [prompt, { ...turn, content: "第一段" }, input("u2", "2026-10-20T10:00:05Z"), running({ id: "t2", time: "2026-10-20T10:00:06Z", replyTo: "u2" }), input("u3", "2026-10-20T10:00:09Z")], labels: 1 },
];
it.each(steerStates)("labels input that arrives while the reply is still running ($name) as a steer", ({ items, labels }) => {
  renderWithQuery(<ChatTranscript channelID="ch_1" channelType="morning-cli" items={items} />);
  expect(screen.getAllByText("补充要求")).toHaveLength(labels);
  const bodies = items.flatMap((m) => (m.isSelf && m.content ? [m.content] : []));
  for (const body of new Set(bodies)) expect(screen.getAllByText(body)).toHaveLength(bodies.filter((b) => b === body).length);
});

it("keeps example-im history in the IM stream", async () => {
  vi.spyOn(client, "GET").mockRejectedValue(new ApiError(404, "not found"));
  renderWithQuery(<ChatTranscript channelID="ch_1" channelType="example-im" items={[prompt, turn]} />);
  expect(screen.getByText("Alice")).toBeTruthy();
  await waitFor(() => expect(screen.getByText("最终回答")).toBeTruthy());
  expect(screen.queryByRole("button", { name: new RegExp(formatMessage(assistantText.activityDisclosure, { headline: "", action: assistantText.expand }).trim()) })).toBeNull();
});

it("loads reply blocks page by page in the agent style", async () => {
  const get = vi
    .spyOn(client, "GET")
    .mockResolvedValueOnce({
      data: { code: "ok", data: { items: [{ id: "b1", position: 0, type: "text", content: "第一步" }], pagination: { has_more_before: false, has_more_after: true, after_cursor: "next" } } },
      response: new Response(null),
    } as never)
    .mockResolvedValueOnce({
      data: { code: "ok", data: { items: [{ id: "b2", position: 1, type: "text", content: "第二步" }], pagination: { has_more_before: true, has_more_after: false } } },
      response: new Response(null),
    } as never);
  renderWithQuery(<ChatTranscript channelID="ch_1" channelType="morning-cli" items={[prompt, turn]} />);
  fireEvent.click(screen.getByRole("button", { name: new RegExp(formatMessage(assistantText.activityDisclosure, { headline: "", action: assistantText.expand }).trim()) }));
  await waitFor(() => expect(screen.getByText("第一步")).toBeTruthy());
  expect(screen.getByText(assistantText.moreStepsNotLoaded)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: shared.loadMore }));
  await waitFor(() => expect(screen.getByText("第二步")).toBeTruthy());
  expect(screen.queryByRole("button", { name: shared.loadMore })).toBeNull();
  const second = get.mock.calls[1] as unknown as [string, { params: { query: { after?: string; limit: number } } }];
  expect(second[1].params.query).toEqual({ after: "next", limit: 100 });
});

it("shows a restart notice in the collapsed Chat turn and keeps it in step order when expanded", async () => {
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: [
      { id: "notice", position: 0, type: "notice", content: "Resumed after restart" },
      { id: "answer", position: 1, type: "text", content: "最终回答" },
    ], pagination: { has_more_before: false, has_more_after: false } } },
    response: new Response(null),
  } as never);
  const projectedTurn: Message = {
    ...turn,
    payload: { ...turn.payload, projectionVersion: 2, notices: ["Resumed after restart"] },
  };
  renderWithQuery(<AgentTranscript rows={[{ type: "turn", id: turn.id, message: projectedTurn, turn: turn.payload.turn, steers: [] }]} />);
  expect(await screen.findByText("Resumed after restart")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(formatMessage(assistantText.activityDisclosure, { headline: "", action: assistantText.expand }).trim()) }));
  const notice = await screen.findByText("Resumed after restart");
  const answer = screen.getByText("最终回答");
  expect(notice.compareDocumentPosition(answer) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
});

it("opens a child thread from an agent-style chat reply", async () => {
  const threaded: Message = { ...turn, subsessions: [{ id: "sub1", name: "探索", replyCount: 2 }] };
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: [{ ...base, id: "r1", isSelf: false, content: "线程回复" }], pagination: {} } },
    response: new Response(null),
  } as never);
  renderWithQuery(<ChatTranscript channelID="ch_1" channelType="morning-cli" items={[prompt, threaded]} />);
  fireEvent.click(screen.getByRole("button", { name: /探索/ }));
  await waitFor(() => expect(screen.getByText("线程回复")).toBeTruthy());
  expect(screen.getByText(`2 ${assistantText.replies}`)).toBeTruthy();
});

it("keeps the assistant page's pending and busy placeholders in the shared transcript", () => {
  renderWithQuery(<AgentTranscript channelID="ch_1" rows={[{ type: "user", id: "u2", message: { ...prompt, id: "u2", content: "新问题" } }]} pending={{ content: "刚刚发送" }} busy />);
  expect(screen.getByText("刚刚发送")).toBeTruthy();
  expect(screen.getByText(assistantText.sending)).toBeTruthy();
  expect(screen.getByText(chatText.working)).toBeTruthy();
});
