// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client, type Schemas } from "@/lib/api";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { isQuestionActive, QuestionCard, QuestionReceipt } from "./chat-questions";

beforeEach(() => chooseLocale("zh-Hans"));

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const multiStepCard: Schemas["http.ChatQuestionResp"] = {
  id: "question",
  sessionID: "session",
  messageID: "message",
  status: "pending",
  canAnswer: true,
  canResume: false,
  questions: [
    {
      id: "one",
      header: "发布范围",
      question: "选择来源",
      type: "single",
      options: [
        { id: "a", label: "同名 A", description: "first" },
        { id: "b", label: "同名 B", description: "second" },
      ],
    },
    {
      id: "many",
      header: "标签",
      question: "选择标签",
      type: "multi",
      options: [
        { id: "x", label: "甲", description: "" },
        { id: "y", label: "乙", description: "" },
      ],
    },
    { id: "text", header: "详情", question: "补充内容", type: "text" },
  ],
};

it("classifies active vs resolved question states strictly", () => {
  expect(isQuestionActive(multiStepCard)).toBe(true);
  expect(isQuestionActive({ ...multiStepCard, status: "answered", canResume: true, resumeError: "boom" })).toBe(true);
  expect(isQuestionActive({ ...multiStepCard, status: "answered", canResume: false, resumeError: "boom" })).toBe(false);
  expect(isQuestionActive({ ...multiStepCard, status: "answered", canResume: true })).toBe(false);
  expect(isQuestionActive({ ...multiStepCard, status: "canceled" })).toBe(false);
  expect(isQuestionActive({ ...multiStepCard, status: "superseded" })).toBe(false);
  expect(isQuestionActive({ ...multiStepCard, status: "expired" })).toBe(false);
});

it("supports step progression, 1-9 quick select, 200ms single-select auto-advance with re-click cancellation, custom input preservation, and submits stable IDs", async () => {
  vi.useFakeTimers();
  const post = vi.spyOn(client, "POST").mockResolvedValue({ data: { code: "ok", data: {} }, response: new Response(null) } as never);
  const changed = vi.fn();
  const view = render(<QuestionCard card={multiStepCard} onChanged={changed} dock />);

  expect(screen.getByText("1 / 3")).toBeTruthy();

  const customInput = screen.getByRole("textbox", { name: assistantText.customAnswer }) as HTMLInputElement;
  fireEvent.change(customInput, { target: { value: "自定义备注" } });
  expect(customInput.value).toBe("自定义备注");
  fireEvent.keyDown(customInput, { key: "1" });
  expect(customInput.value).toBe("自定义备注");

  const optB = screen.getByRole("button", { name: /同名 B/ });
  fireEvent.click(optB);
  expect(customInput.value).toBe("自定义备注");
  expect(optB.getAttribute("aria-pressed")).toBe("true");

  act(() => {
    vi.advanceTimersByTime(100);
  });
  fireEvent.click(optB);
  act(() => {
    vi.advanceTimersByTime(300);
  });
  expect(screen.getByText("1 / 3")).toBeTruthy();

  fireEvent.click(optB);
  act(() => {
    vi.advanceTimersByTime(210);
  });
  expect(screen.getByText("2 / 3")).toBeTruthy();

  const section = view.container.querySelector("section")!;
  fireEvent.keyDown(section, { key: "2" });
  act(() => {
    vi.advanceTimersByTime(500);
  });
  expect(screen.getByText("2 / 3")).toBeTruthy();
  expect(screen.getByRole("button", { name: /乙/ }).getAttribute("aria-pressed")).toBe("true");

  fireEvent.click(screen.getByRole("button", { name: assistantText.nextQuestion }));
  expect(screen.getByText("3 / 3")).toBeTruthy();

  fireEvent.change(screen.getByRole("textbox", { name: "补充内容" }), { target: { value: "原样\n\"引号\"\\" } });
  vi.useRealTimers();
  fireEvent.click(screen.getByRole("button", { name: assistantText.submitAnswers }));

  await waitFor(() => expect(changed).toHaveBeenCalled());
  const [path, options] = (post.mock.calls as unknown as [string, unknown][])[0];
  expect(path).toBe("/api/v1/chat/sessions/{sessionID}/questions/{questionID}/answer");
  const expectedAnswers = [
    { questionID: "one", optionIDs: ["b"], text: "" },
    { questionID: "many", optionIDs: ["y"], text: "" },
    { questionID: "text", optionIDs: [], text: "原样\n\"引号\"\\" },
  ];
  expect(options).toMatchObject({
    params: { path: { sessionID: "session", questionID: "question" } },
    body: { answers: expectedAnswers },
  });

  view.rerender(<QuestionCard card={{ ...multiStepCard, status: "answered", canAnswer: false, answers: expectedAnswers }} onChanged={changed} />);
  expect(screen.queryByRole("button", { name: assistantText.submitAnswers })).toBeNull();
  expect(screen.getByRole("status").textContent).toBe(assistantText.answered);
  expect(screen.getByText(/同名 B/)).toBeTruthy();
});

it("locks double submission until request settles and releases on error for retry", async () => {
  let rejectReq: (() => void) | undefined;
  const post = vi.spyOn(client, "POST").mockImplementation(
    (() =>
      new Promise((resolve) => {
        rejectReq = () => resolve({ error: { code: "common.internal", message: "Server busy" }, response: new Response(null, { status: 500 }) });
      })) as never,
  );
  const singleCard: Schemas["http.ChatQuestionResp"] = {
    ...multiStepCard,
    questions: [multiStepCard.questions[0]],
  };
  render(<QuestionCard card={singleCard} onChanged={vi.fn()} dock />);
  fireEvent.click(screen.getByRole("button", { name: /同名 A/ }));
  const submitBtn = screen.getByRole("button", { name: assistantText.submitAnswers });
  fireEvent.click(submitBtn);
  expect(post).toHaveBeenCalledTimes(1);
  expect((screen.getByRole("button", { name: assistantText.submitting }) as HTMLButtonElement).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: assistantText.submitting }));
  expect(post).toHaveBeenCalledTimes(1);

  rejectReq?.();
  expect((await screen.findByRole("alert")).textContent).toContain("Server busy");
  expect((screen.getByRole("button", { name: assistantText.submitAnswers }) as HTMLButtonElement).disabled).toBe(false);
});

it("collapses to a single-line recovery bar on Esc while preserving draft state", () => {
  let collapsed = false;
  const onCollapsedChange = vi.fn((next: boolean) => {
    collapsed = next;
  });
  const view = render(
    <QuestionCard card={multiStepCard} onChanged={vi.fn()} dock collapsed={collapsed} onCollapsedChange={onCollapsedChange} />,
  );
  const customInput = screen.getByRole("textbox", { name: assistantText.customAnswer }) as HTMLInputElement;
  fireEvent.change(customInput, { target: { value: "保留草稿" } });
  fireEvent.keyDown(view.container.querySelector("section")!, { key: "Escape" });
  expect(onCollapsedChange).toHaveBeenCalledWith(true);

  view.rerender(
    <QuestionCard card={multiStepCard} onChanged={vi.fn()} dock collapsed={true} onCollapsedChange={onCollapsedChange} />,
  );
  expect(screen.getByText(`${assistantText.waitingForYourAnswer} · 1 / 3`)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: assistantText.expand }));
  expect(onCollapsedChange).toHaveBeenLastCalledWith(false);

  view.rerender(
    <QuestionCard card={multiStepCard} onChanged={vi.fn()} dock collapsed={false} onCollapsedChange={onCollapsedChange} />,
  );
  expect((screen.getByRole("textbox", { name: assistantText.customAnswer }) as HTMLInputElement).value).toBe("保留草稿");
});

it("prevents other principals from answering and exposes a saved-answer resume failure with retry", async () => {
  const post = vi.spyOn(client, "POST").mockResolvedValue({ data: { code: "ok", data: {} }, response: new Response(null) } as never);
  const changed = vi.fn();
  const view = render(<QuestionCard card={{ ...multiStepCard, canAnswer: false }} onChanged={changed} />);
  expect(screen.queryByRole("button", { name: assistantText.submitAnswers })).toBeNull();
  expect(screen.queryByRole("button", { name: assistantText.cancelQuestion })).toBeNull();

  view.rerender(
    <QuestionCard
      card={{ ...multiStepCard, status: "answered", canAnswer: false, canResume: true, resumeError: "Model unavailable" }}
      onChanged={changed}
      dock
    />,
  );
  expect(screen.getByRole("alert").textContent).toBe(assistantText.questionResumeFailed);
  fireEvent.click(screen.getByRole("button", { name: assistantText.retry }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/chat/sessions/{sessionID}/questions/{questionID}/resume", expect.anything()));
  expect(changed).toHaveBeenCalled();
});

it("asks a secret through a password field, sends it once, never shows it again, and renders stored in receipts", async () => {
  const post = vi.spyOn(client, "POST").mockResolvedValue({ data: { code: "ok", data: {} }, response: new Response(null) } as never);
  const changed = vi.fn();
  const secret: Schemas["http.ChatQuestionResp"] = {
    id: "question",
    sessionID: "session",
    messageID: "message",
    status: "pending",
    canAnswer: true,
    canResume: false,
    questions: [{ id: "key", header: "API Key", question: "粘贴密钥", type: "secret", target: { kind: "modelProviderAPIKey", providerID: "openai-main" } }],
  };
  const view = render(<QuestionCard card={secret} onChanged={changed} />);
  const field = screen.getByLabelText("粘贴密钥") as HTMLInputElement;
  expect(field.type).toBe("password");
  expect(screen.getByText(formatMessage(assistantText.secretSavedTo, { provider: "openai-main" }))).toBeTruthy();
  expect(screen.queryByRole("textbox")).toBeNull();
  fireEvent.change(field, { target: { value: "sk-test-secret-999" } });
  fireEvent.click(screen.getByRole("button", { name: assistantText.submitAnswers }));
  await waitFor(() => expect(changed).toHaveBeenCalled());
  const [, options] = (post.mock.calls as unknown as [string, unknown][])[0];
  expect(options).toMatchObject({ body: { answers: [{ questionID: "key", optionIDs: [], text: "sk-test-secret-999" }] } });
  expect(field.value).toBe("");

  const answeredSecret: Schemas["http.ChatQuestionResp"] = {
    ...secret,
    status: "answered",
    canAnswer: false,
    answers: [{ questionID: "key", optionIDs: [], text: "", secret: "stored" }],
  };
  view.rerender(<QuestionCard card={answeredSecret} onChanged={changed} />);
  expect(screen.getByText(assistantText.secretStored)).toBeTruthy();
  expect(view.container.innerHTML).not.toContain("sk-test-secret-999");
  expect(screen.queryByLabelText("粘贴密钥")).toBeNull();

  const receipt = render(<QuestionReceipt card={answeredSecret} />);
  expect(receipt.getByText(assistantText.secretStoredShort)).toBeTruthy();
  expect(receipt.container.innerHTML).not.toContain("sk-test-secret-999");
});

it("maintains real keyboard focus across Dock mount, 200ms auto-advance to different option IDs, and Esc collapse (M8)", async () => {
  const user = userEvent.setup();
  let collapsed = false;
  const onCollapsedChange = vi.fn((next: boolean) => {
    collapsed = next;
  });
  const view = render(
    <QuestionCard
      card={multiStepCard}
      onChanged={vi.fn()}
      dock
      collapsed={collapsed}
      onCollapsedChange={onCollapsedChange}
    />,
  );

  const section = view.container.querySelector("section")!;
  await waitFor(() => expect(section.contains(document.activeElement)).toBe(true));

  await user.keyboard("1");
  await waitFor(() => expect(screen.getByText("2 / 3")).toBeTruthy(), { timeout: 1000 });
  expect(section.contains(document.activeElement)).toBe(true);

  await user.keyboard("2");
  expect(screen.getByRole("button", { name: /乙/ }).getAttribute("aria-pressed")).toBe("true");

  await user.keyboard("{Escape}");
  expect(onCollapsedChange).toHaveBeenCalledWith(true);

  view.rerender(
    <QuestionCard
      card={multiStepCard}
      onChanged={vi.fn()}
      dock
      collapsed={true}
      onCollapsedChange={onCollapsedChange}
    />,
  );
  await user.click(screen.getByRole("button", { name: assistantText.expand }));
  expect(onCollapsedChange).toHaveBeenLastCalledWith(false);

  view.rerender(
    <QuestionCard
      card={multiStepCard}
      onChanged={vi.fn()}
      dock
      collapsed={false}
      onCollapsedChange={onCollapsedChange}
    />,
  );
  const expandedSection = view.container.querySelector("section")!;
  await waitFor(() => expect(expandedSection.contains(document.activeElement)).toBe(true));
  await user.keyboard("{Escape}");
  expect(onCollapsedChange).toHaveBeenLastCalledWith(true);
});

it("shows all questions in a read-only disabled view for non-originating admins with zero POSTs (M10)", () => {
  const post = vi.spyOn(client, "POST");
  render(<QuestionCard card={{ ...multiStepCard, canAnswer: false }} onChanged={vi.fn()} />);

  expect(screen.getByText(/选择来源/)).toBeTruthy();
  expect(screen.getByText(/选择标签/)).toBeTruthy();
  expect(screen.getByText(/补充内容/)).toBeTruthy();
  expect(screen.getByText("同名 A")).toBeTruthy();
  expect(screen.getByText("甲")).toBeTruthy();
  expect(screen.queryByRole("button", { name: assistantText.submitAnswers })).toBeNull();
  expect(screen.queryByRole("button", { name: assistantText.cancelQuestion })).toBeNull();
  expect(post).not.toHaveBeenCalled();
});
