// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client, type Schemas } from "@/lib/api";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { pluginsChinese } from "@/locales/plugins";
import { ApprovalReceipt, ChatApprovalCard, isApprovalActive } from "./chat-approvals";

beforeEach(() => chooseLocale("zh-Hans"));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const baseCard: Schemas["http.ChatApprovalResp"] = {
  id: "ae_01approval",
  sessionID: "sess_1",
  messageID: "msg_1",
  toolID: "channel.ch_1.react",
  toolTitle: "React to message",
  op: "add",
  args: { emoji: "thumbsup", token: "[REDACTED]" } as unknown as Schemas["http.ChatApprovalResp"]["args"],
  argsDigest: "sha_1",
  descriptorDigest: "desc_1",
  status: "pending",
  canDecide: true,
  canResume: false,
  createdAt: "2026-12-17T00:00:00Z",
};

it("classifies active vs resolved approval states strictly", () => {
  expect(isApprovalActive(baseCard)).toBe(true);
  expect(isApprovalActive({ ...baseCard, status: "dispatching" })).toBe(true);
  expect(isApprovalActive({ ...baseCard, status: "answered", canResume: true, resumeError: "timeout" })).toBe(true);
  expect(isApprovalActive({ ...baseCard, status: "answered", canResume: false, resumeError: "timeout" })).toBe(false);
  expect(isApprovalActive({ ...baseCard, status: "answered", decisionMode: "approve_once" })).toBe(false);
  expect(isApprovalActive({ ...baseCard, status: "canceled" })).toBe(false);
  expect(isApprovalActive({ ...baseCard, status: "superseded" })).toBe(false);
  expect(isApprovalActive({ ...baseCard, status: "expired" })).toBe(false);
});

it("renders 3-tier approval controls with default-collapsed redacted parameters, lazy reject reason input, and zero fabricated claims", async () => {
  const calls: Array<{ path: string; body: Record<string, unknown> }> = [];
  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Record<string, unknown> }) => {
    calls.push({ path, body: opts?.body ?? {} });
    return { data: { code: "ok", data: { ...baseCard, status: "answered" } }, response: new Response(null) };
  }) as never);
  const onChanged = vi.fn();

  const { unmount, container } = render(<ChatApprovalCard card={baseCard} onChanged={onChanged} dock />);
  expect(screen.getByText("React to message")).toBeTruthy();
  expect(screen.getByText("channel.ch_1.react")).toBeTruthy();
  expect(screen.getByText("add")).toBeTruthy();
  expect(container.textContent).not.toContain("可回滚");
  expect(screen.queryByText(/\[REDACTED\]/)).toBeNull();
  expect(screen.queryByPlaceholderText(assistantText.approvalRejectReasonPlaceholder)).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: assistantText.parameters }));
  expect(screen.getByText(/\[REDACTED\]/)).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: assistantText.approvalAllowOnce }));
  await waitFor(() => expect(calls.length).toBe(1));
  expect(calls[0].path).toBe("/api/v1/chat/sessions/{sessionID}/approvals/{entryID}");
  expect(calls[0].body.decision).toBe("approve_once");
  expect(typeof calls[0].body.requestID).toBe("string");
  expect(onChanged).toHaveBeenCalledTimes(1);
  unmount();

  const r2 = render(<ChatApprovalCard card={baseCard} onChanged={onChanged} dock />);
  fireEvent.click(screen.getByRole("button", { name: assistantText.approvalAllowSession }));
  await waitFor(() => expect(calls.length).toBe(2));
  expect(calls[1].body.decision).toBe("approve_session");
  r2.unmount();

  render(<ChatApprovalCard card={baseCard} onChanged={onChanged} dock />);
  fireEvent.click(screen.getByRole("button", { name: assistantText.approvalReject }));
  const reasonInput = screen.getByPlaceholderText(assistantText.approvalRejectReasonPlaceholder);
  fireEvent.change(reasonInput, { target: { value: "不需要表情" } });
  fireEvent.click(screen.getByRole("button", { name: assistantText.approvalConfirmReject }));
  await waitFor(() => expect(calls.length).toBe(3));
  expect(calls[2].body.decision).toBe("reject");
  expect(calls[2].body.rejectReason).toBe("不需要表情");
});

it("renders 100% English with zero CJK characters in EN locale across pending, dispatching, resumeError, and receipt views", () => {
  chooseLocale("en");
  const cjk = /[\u4e00-\u9fff]/;

  const v1 = render(<ChatApprovalCard card={baseCard} onChanged={vi.fn()} dock />);
  expect(v1.container.textContent).not.toMatch(cjk);
  fireEvent.click(screen.getByRole("button", { name: assistantText.parameters }));
  fireEvent.click(screen.getByRole("button", { name: assistantText.approvalReject }));
  expect(v1.container.textContent).not.toMatch(cjk);
  v1.unmount();

  const v2 = render(<ChatApprovalCard card={{ ...baseCard, status: "dispatching", canDecide: false }} onChanged={vi.fn()} dock />);
  expect(v2.container.textContent).not.toMatch(cjk);
  v2.unmount();

  const v3 = render(
    <ChatApprovalCard card={{ ...baseCard, status: "answered", canDecide: false, canResume: true, resumeError: "timed out" }} onChanged={vi.fn()} dock />,
  );
  expect(v3.container.textContent).not.toMatch(cjk);
  v3.unmount();

  const v4 = render(
    <ApprovalReceipt
      card={{
        ...baseCard,
        status: "answered",
        decisionMode: "reject",
        result: { reason: "Needs QA check" } as unknown as Schemas["http.ChatApprovalResp"]["result"],
      }}
    />,
  );
  expect(v4.container.textContent).not.toMatch(cjk);
});

it("shows dispatching status without decision buttons, displays 409 conflict alerts, and retries resume via W1 approval resume endpoint", async () => {
  const { unmount } = render(
    <ChatApprovalCard card={{ ...baseCard, status: "dispatching", canDecide: false }} onChanged={vi.fn()} dock />,
  );
  expect(screen.getByRole("status").textContent).toContain(assistantText.approvalDispatching);
  expect(screen.queryByRole("button", { name: assistantText.approvalAllowOnce })).toBeNull();
  unmount();

  const post = vi.spyOn(client, "POST").mockResolvedValueOnce({
    error: { code: "common.conflict", message: "Approval is already dispatching" },
    response: new Response(null, { status: 409 }),
  } as never);
  const onChanged = vi.fn();
  const v2 = render(<ChatApprovalCard card={baseCard} onChanged={onChanged} dock />);
  fireEvent.click(screen.getByRole("button", { name: assistantText.approvalAllowOnce }));
  expect((await screen.findByRole("alert")).textContent).toContain("Approval is already dispatching");
  expect(onChanged).toHaveBeenCalledTimes(1);
  v2.unmount();

  post.mockResolvedValueOnce({ data: { code: "ok", data: { ...baseCard, status: "answered" } }, response: new Response(null) } as never);
  render(
    <ChatApprovalCard
      card={{ ...baseCard, status: "answered", decisionMode: "approve_once", canDecide: false, canResume: true, resumeError: "network timeout" }}
      onChanged={onChanged}
      dock
    />,
  );
  expect(screen.getByRole("alert").textContent).toBe(assistantText.approvalResumeFailed);
  fireEvent.click(screen.getByRole("button", { name: assistantText.retry }));
  await waitFor(() =>
    expect(post).toHaveBeenLastCalledWith("/api/v1/chat/sessions/{sessionID}/approvals/{entryID}/resume", {
      params: { path: { sessionID: "sess_1", entryID: "ae_01approval" } },
    }),
  );
});

it("handles Esc layered exit (rejecting -> pending -> collapsed) and renders expandable in-stream shield receipts", () => {
  const onCollapsedChange = vi.fn();
  const view = render(
    <ChatApprovalCard card={baseCard} onChanged={vi.fn()} dock collapsed={false} onCollapsedChange={onCollapsedChange} />,
  );
  fireEvent.click(screen.getByRole("button", { name: assistantText.approvalReject }));
  fireEvent.change(screen.getByPlaceholderText(assistantText.approvalRejectReasonPlaceholder), { target: { value: "暂缓" } });
  fireEvent.keyDown(view.container.querySelector("section")!, { key: "Escape" });
  expect(onCollapsedChange).not.toHaveBeenCalled();
  expect(screen.queryByPlaceholderText(assistantText.approvalRejectReasonPlaceholder)).toBeNull();
  fireEvent.keyDown(view.container.querySelector("section")!, { key: "Escape" });
  expect(onCollapsedChange).toHaveBeenCalledWith(true);

  fireEvent.click(screen.getByRole("button", { name: assistantText.approvalReject }));
  expect((screen.getByPlaceholderText(assistantText.approvalRejectReasonPlaceholder) as HTMLTextAreaElement).value).toBe("暂缓");
  view.unmount();

  render(<ApprovalReceipt card={{ ...baseCard, status: "answered", decisionMode: "approve_session" }} />);
  expect(screen.getByRole("status").textContent).toBe(assistantText.approvalAllowed);
  expect(screen.queryByText(/\[REDACTED\]/)).toBeNull();
  fireEvent.click(screen.getByRole("button"));
  expect(screen.getByText(/\[REDACTED\]/)).toBeTruthy();
});

it("handles real userEvent focus flow, layered Esc restore, and safe Enter boundaries in Dock mode (M8)", async () => {
  const user = userEvent.setup();
  const post = vi.spyOn(client, "POST").mockResolvedValue({
    data: { code: "ok", data: { ...baseCard, status: "answered" } },
    response: new Response(null),
  } as never);
  const onCollapsedChange = vi.fn();
  const view = render(
    <ChatApprovalCard card={baseCard} onChanged={vi.fn()} dock collapsed={false} onCollapsedChange={onCollapsedChange} />,
  );

  const section = view.container.querySelector("section")!;
  await waitFor(() => expect(document.activeElement).toBe(section));

  const paramsBtn = screen.getByRole("button", { name: assistantText.parameters });
  paramsBtn.focus();
  await user.keyboard("{Enter}");
  expect(screen.getByText(/\[REDACTED\]/)).toBeTruthy();
  expect(post).not.toHaveBeenCalled();

  const rejectBtn = screen.getByRole("button", { name: assistantText.approvalReject });
  await user.click(rejectBtn);
  const reasonBox = screen.getByPlaceholderText(assistantText.approvalRejectReasonPlaceholder);
  await user.type(reasonBox, "先核实");
  await user.keyboard("{Escape}");
  expect(screen.queryByPlaceholderText(assistantText.approvalRejectReasonPlaceholder)).toBeNull();
  expect(onCollapsedChange).not.toHaveBeenCalled();
  expect(section.contains(document.activeElement)).toBe(true);

  await user.keyboard("{Escape}");
  expect(onCollapsedChange).toHaveBeenCalledWith(true);
  view.unmount();

  const view2 = render(<ChatApprovalCard card={baseCard} onChanged={vi.fn()} dock />);
  const section2 = view2.container.querySelector("section")!;
  await waitFor(() => expect(document.activeElement).toBe(section2));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
  expect(post).toHaveBeenCalledWith(
    "/api/v1/chat/sessions/{sessionID}/approvals/{entryID}",
    expect.objectContaining({
      body: expect.objectContaining({ decision: "approve_once" }),
    }),
  );
});

it("shows execWarning, capabilities, and findings while hiding approve_session when disableSessionAllow is true", () => {
  const privCard: Schemas["http.ChatApprovalResp"] = {
    ...baseCard,
    toolID: "plugin.install",
    toolTitle: "Install or update plugin",
    op: "update",
    disableSessionAllow: true,
    execWarning: "This plugin can run arbitrary programs on your machine",
    capabilities: {
      packages: [
        {
          name: "local-exec",
          digest: "abcdef1234567890",
          capabilities: { execution: "privileged", exec: true, domains: ["api.example.com"] },
        },
      ],
    } as unknown as Schemas["http.ChatApprovalResp"]["capabilities"],
    findings: [
      { severity: "warn", category: "external_network", file: "local-exec:run.js", line: 3, message: "External network host" },
    ] as unknown as Schemas["http.ChatApprovalResp"]["findings"],
  };

  const view = render(<ChatApprovalCard card={privCard} onChanged={vi.fn()} dock />);
  expect(view.container.querySelector("[data-approval-exec-warning]")).toBeTruthy();
  expect(screen.getByText("This plugin can run arbitrary programs on your machine")).toBeTruthy();
  expect(view.container.querySelector("[data-approval-capabilities]")?.textContent).toContain("local-exec");
  expect(view.container.querySelector("[data-approval-capabilities]")?.textContent).toContain("api.example.com");
  const findingsBox = view.container.querySelector<HTMLElement>("[data-approval-findings]");
  expect(findingsBox).toBeTruthy();
  expect(findingsBox?.textContent).toContain("External network host");
  expect(findingsBox?.textContent).not.toContain("local-exec:run.js:3");
  fireEvent.click(within(findingsBox!).getByRole("button", { name: formatMessage(pluginsChinese.ScanViewCodeLocations, { count: 1 }) }));
  expect(findingsBox?.textContent).toContain("local-exec:run.js:3");
  expect(screen.queryByRole("button", { name: assistantText.approvalAllowSession })).toBeNull();
  expect(screen.getByRole("button", { name: assistantText.approvalAllowOnce })).toBeTruthy();
  view.unmount();

  chooseLocale("en");
  const enView = render(<ChatApprovalCard card={privCard} onChanged={vi.fn()} dock />);
  expect(enView.container.textContent).not.toMatch(/[\u4e00-\u9fff]/);
  expect(screen.queryByRole("button", { name: assistantText.approvalAllowSession })).toBeNull();
  enView.unmount();
});

it("renders active inUse resource warning counts on plugin disable/uninstall approval cards (M7)", () => {
  chooseLocale("zh-Hans");
  const inUseCard = {
    ...baseCard,
    toolID: "plugin.control",
    toolTitle: "Control plugin",
    op: "disable",
    disableSessionAllow: true,
    inUse: {
      activeAutomations: 2,
      pinnedPages: 1,
      acceptedMounts: 3,
      ownTables: 4,
    },
  } as Schemas["http.ChatApprovalResp"];

  const zhView = render(<ChatApprovalCard card={inUseCard} onChanged={vi.fn()} dock />);
  const zhNotice = zhView.container.querySelector("[data-approval-in-use]");
  expect(zhNotice).toBeTruthy();
  expect(zhNotice?.textContent).toContain("2 个活跃定时/自动化任务");
  expect(zhNotice?.textContent).toContain("1 个侧边栏固定页");
  expect(zhNotice?.textContent).toContain("3 个已确认槽位挂载");
  expect(zhNotice?.textContent).toContain("4 张插件自有数据表");
  zhView.unmount();

  chooseLocale("en");
  const enView = render(<ChatApprovalCard card={inUseCard} onChanged={vi.fn()} dock />);
  const enNotice = enView.container.querySelector("[data-approval-in-use]");
  expect(enNotice).toBeTruthy();
  expect(enNotice?.textContent).toContain("2 active automation(s)");
  expect(enNotice?.textContent).toContain("1 pinned sidebar page(s)");
  expect(enNotice?.textContent).toContain("3 confirmed slot mount(s)");
  expect(enNotice?.textContent).toContain("4 plugin table(s)");
  expect(enNotice?.textContent).not.toMatch(/[\u4e00-\u9fff]/);
  enView.unmount();
});
