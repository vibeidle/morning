// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Schemas } from "@/lib/api";
import { assistantText } from "@/locales/assistant";
import { chooseLocale } from "@/locales/locale-state";
import { ChatDock } from "./chat-dock";

beforeEach(() => chooseLocale("zh-Hans"));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const pendingQuestion: Schemas["http.ChatQuestionResp"] = {
  id: "q_1",
  sessionID: "sess_1",
  messageID: "msg_1",
  status: "pending",
  canAnswer: true,
  canResume: false,
  questions: [
    {
      id: "scope",
      header: "范围",
      question: "发布范围？",
      type: "single",
      options: [{ id: "ios", label: "仅 iOS", description: "" }],
    },
    {
      id: "notify",
      header: "通知",
      question: "通知方式？",
      type: "multi",
      options: [{ id: "group", label: "群消息", description: "" }],
    },
  ],
};

const pendingApproval: Schemas["http.ChatApprovalResp"] = {
  id: "ap_1",
  sessionID: "sess_1",
  messageID: "msg_1",
  toolID: "channel.send",
  toolTitle: "向核心产品群发送消息",
  op: "send",
  args: {} as unknown as Schemas["http.ChatApprovalResp"]["args"],
  argsDigest: "a1",
  descriptorDigest: "d1",
  status: "pending",
  canDecide: true,
  canResume: false,
  createdAt: "2026-12-21T09:00:00Z",
};

it("aligns ChatDock to 896px (--doc-width) and collapses/expands both question and approval recovery bars", () => {
  const onCollapsedChange = vi.fn();
  const view = render(
    <ChatDock
      activeQuestions={[pendingQuestion]}
      activeApprovals={[]}
      collapsed={false}
      onCollapsedChange={onCollapsedChange}
      onQuestionsChanged={vi.fn()}
      onApprovalsChanged={vi.fn()}
    />,
  );
  const dock = view.container.querySelector<HTMLElement>("[data-chat-dock]")!;
  expect(dock.firstElementChild?.className).toContain("max-w-(--doc-width)");
  expect(screen.getByText("发布范围？")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: assistantText.collapse }));
  expect(onCollapsedChange).toHaveBeenCalledWith(true);

  view.rerender(
    <ChatDock
      activeQuestions={[pendingQuestion]}
      activeApprovals={[]}
      collapsed={true}
      onCollapsedChange={onCollapsedChange}
      onQuestionsChanged={vi.fn()}
      onApprovalsChanged={vi.fn()}
    />,
  );
  expect(screen.getByText(`${assistantText.waitingForYourAnswer} · 1 / 2`)).toBeTruthy();

  view.rerender(
    <ChatDock
      activeQuestions={[]}
      activeApprovals={[pendingApproval]}
      collapsed={true}
      onCollapsedChange={onCollapsedChange}
      onQuestionsChanged={vi.fn()}
      onApprovalsChanged={vi.fn()}
    />,
  );
  expect(screen.getByText(`${assistantText.waitingForApproval} · 向核心产品群发送消息`)).toBeTruthy();
});

it("prioritizes pending approval over answered resumeError question and returns null when empty", () => {
  const resumeErrQ: Schemas["http.ChatQuestionResp"] = {
    ...pendingQuestion,
    status: "answered",
    canAnswer: false,
    canResume: true,
    resumeError: "upstream 503",
  };
  const view = render(
    <ChatDock
      activeQuestions={[resumeErrQ]}
      activeApprovals={[pendingApproval]}
      collapsed={false}
      onCollapsedChange={vi.fn()}
      onQuestionsChanged={vi.fn()}
      onApprovalsChanged={vi.fn()}
    />,
  );
  expect(screen.getByText("向核心产品群发送消息")).toBeTruthy();

  view.rerender(
    <ChatDock
      activeQuestions={[]}
      activeApprovals={[]}
      collapsed={false}
      onCollapsedChange={vi.fn()}
      onQuestionsChanged={vi.fn()}
      onApprovalsChanged={vi.fn()}
    />,
  );
  expect(view.container.firstElementChild).toBeNull();
});

it("renders load-error recovery bar with Retry button and loading status when awaiting cards fail or load (M2)", () => {
  const onRetry = vi.fn();
  const view = render(
    <ChatDock
      activeQuestions={[]}
      activeApprovals={[]}
      collapsed={false}
      onCollapsedChange={vi.fn()}
      onQuestionsChanged={vi.fn()}
      onApprovalsChanged={vi.fn()}
      loadError="500 Internal Server Error"
      onRetryLoad={onRetry}
    />,
  );
  expect(view.container.querySelector("[data-dock-load-error]")).toBeTruthy();
  expect(screen.getByRole("alert").textContent).toBe(assistantText.pendingLoadFailed);
  fireEvent.click(screen.getByRole("button", { name: assistantText.retry }));
  expect(onRetry).toHaveBeenCalledTimes(1);

  view.rerender(
    <ChatDock
      activeQuestions={[]}
      activeApprovals={[]}
      collapsed={false}
      onCollapsedChange={vi.fn()}
      onQuestionsChanged={vi.fn()}
      onApprovalsChanged={vi.fn()}
      loadingPending
    />,
  );
  expect(view.container.querySelector("[data-dock-loading]")).toBeTruthy();
  expect(screen.getByRole("status").textContent).toContain(assistantText.loading);
});
