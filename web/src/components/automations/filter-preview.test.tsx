// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterAll, afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
import { AutomationForm } from "@/components/automation-form";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import { AutomationTrialDrawer } from "@/components/automations/automation-trial-drawer";
import { client, type Automation } from "@/lib/api";
import { automationsText } from "@/locales/automations";
import { chooseLocale } from "@/locales/locale-state";
import { workbenchText } from "@/locales/workbench";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, className }: { children?: ReactNode; className?: string }) => (
    <a href="#mock" className={className}>
      {children}
    </a>
  ),
  useRouter: () => undefined,
}));

beforeAll(() => {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  Element.prototype.scrollIntoView = vi.fn();
});

afterAll(() => {
  vi.unstubAllGlobals();
});

beforeEach(() => {
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

function mockFormAPIs(previewHandler?: (body: unknown) => unknown) {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({
        items: [{ id: "ch_1", type: "telegram", name: "acme_support_bot", online: true }],
        pagination: {},
      });
    }
    if (path === "/api/v1/bots") {
      return ok({
        items: [{ id: "bot_1", name: "Acme 客服 L2", slug: "acme-cs-l2", enabled: false }],
      });
    }
    if (path === "/api/v1/plugins") {
      return ok({ items: [] });
    }
    return ok({ items: [] });
  }) as never);

  return vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: unknown }) => {
    if (path === "/api/v1/automations/preview-history") {
      if (previewHandler) return previewHandler(init?.body);
      return ok({
        scannedCount: 500,
        truncated: true,
        oldestTime: "2026-12-27T08:00:00+08:00",
        newestTime: "2027-01-02T01:30:00+08:00",
        evaluatedAsEnabled: true,
        baselineEnabled: false,
        botDisabled: true,
        hasContentFilters: true,
        directUnresolvedCount: 3,
        counts: { baseline: 12, proposed: 47, added: 38, removed: 3, unchanged: 9, overlapped: 5 },
        totalAffectedSessions: 2,
        bySession: [
          {
            channelID: "ch_1",
            channelName: "acme_support_bot",
            sessionID: "grp_1",
            sessionName: "运维告警群",
            baseline: 0,
            proposed: 32,
            added: 32,
            removed: 0,
            overlapped: 2,
            directUnresolved: false,
          },
          {
            channelID: "ch_1",
            channelName: "acme_support_bot",
            sessionID: "oc_guest",
            sessionName: "oc_guest",
            baseline: 0,
            proposed: 0,
            added: 0,
            removed: 0,
            overlapped: 0,
            directUnresolved: true,
          },
        ],
        samples: {
          added: [
            {
              sequence: 901,
              eventID: "evt_01JGK7Q1",
              messageID: "msg_88131",
              time: "2027-01-02T01:27:01+08:00",
              channelID: "ch_1",
              channelName: "acme_support_bot",
              sessionID: "grp_1",
              sessionName: "运维告警群",
              senderID: "tg_5519",
              senderName: "值班人员",
              isSelf: false,
              isMentionSelf: true,
              overlappingAutomations: [{ id: "tsk_other", name: "全群日报" }],
            },
          ],
          removed: [],
          overlapped: [
            {
              sequence: 901,
              eventID: "evt_01JGK7Q1",
              messageID: "msg_88131",
              time: "2027-01-02T01:27:01+08:00",
              channelID: "ch_1",
              channelName: "acme_support_bot",
              sessionID: "grp_1",
              sessionName: "运维告警群",
              senderID: "tg_5519",
              senderName: "值班人员",
              isSelf: false,
              isMentionSelf: true,
              overlappingAutomations: [{ id: "tsk_other", name: "全群日报" }],
            },
          ],
        },
      });
    }
    return ok({});
  }) as never);
}

function makeTask(overrides: Record<string, unknown> = {}): Automation {
  return {
    id: "tsk_1",
    name: "客户群退款分诊",
    botID: "bot_1",
    trigger: "message",
    enabled: false,
    sessionRules: [{ channelID: "ch_1", sessionIDs: ["grp_1"], self: "exclude" }],
    action: { kind: "agent", prompt: "分析客户退款原因" },
    senders: { allow: [], deny: [] },
    permissionMode: "standard",
    messageFilters: [],
    createdAt: "2026-12-01T00:00:00Z",
    updatedAt: "2026-12-01T00:00:00Z",
    subject: "local_admin",
    scheduleError: "",
    everySeconds: 0,
    cron: "",
    events: [],
    ...overrides,
  } as unknown as Automation;
}

function renderWithQuery(ui: React.ReactElement) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  return render(<QueryClientProvider client={query}>{ui}</QueryClientProvider>);
}

it("round-trips 'Direct chats or mentions' preset, preserves trailing space in prefixes, and enforces empty OR group guard", async () => {
  mockFormAPIs();
  const onSubmit = vi.fn(async () => undefined);

  const existingTask = makeTask({
    messageFilters: [
      { mentionSelf: true, contains: ["退款"], prefixes: ["/ask "], ignorePrefixes: ["#"] },
      { directOnly: true, contains: ["退款"], prefixes: ["/ask "], ignorePrefixes: ["#"] },
    ],
  });
  renderWithQuery(<AutomationForm task={existingTask} onSubmit={onSubmit} />);

  const targetGroup = screen.getByRole("radiogroup", { name: automationsText.filterTargetLabel });
  expect(
    within(targetGroup).getByRole("radio", { name: automationsText.filterTargetEither }).getAttribute("aria-checked"),
  ).toBe("true");

  const prefixInput = screen.getByLabelText(automationsText.filterPrefixesLabel) as HTMLInputElement;
  expect(prefixInput.getAttribute("autocapitalize")).toBe("none");
  expect(prefixInput.getAttribute("autocorrect")).toBe("off");
  expect(prefixInput.getAttribute("spellcheck")).toBe("false");
  expect(prefixInput.getAttribute("autocomplete")).toBe("off");
  const prefixField = prefixInput.closest("[data-tag-input]")!;
  expect(prefixField.textContent).toContain("/ask␣");

  fireEvent.change(prefixInput, { target: { value: "/工单 " } });
  fireEvent.keyDown(prefixInput, { key: "Enter" });
  expect(prefixField.textContent).toContain("/工单␣");

  fireEvent.click(screen.getByRole("button", { name: new RegExp(automationsText.save) }));
  await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
  expect(onSubmit).toHaveBeenCalledWith({
    messageFilters: [
      { mentionSelf: true, contains: ["退款"], prefixes: ["/ask ", "/工单 "], ignorePrefixes: ["#"] },
      { directOnly: true, contains: ["退款"], prefixes: ["/ask ", "/工单 "], ignorePrefixes: ["#"] },
    ],
  });

  onSubmit.mockClear();
  fireEvent.click(screen.getByRole("button", { name: automationsText.filterAddOrGroup }));
  const groups = document.querySelectorAll("[data-filter-group]");
  expect(groups.length).toBe(3);

  fireEvent.click(screen.getByRole("button", { name: automationsText.previewHistoryBtn }));
  expect(screen.getByText(automationsText.filterEmptyGroupError)).toBeTruthy();
  expect(document.querySelector("[data-history-preview]")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: new RegExp(automationsText.save) }));
  expect(onSubmit).not.toHaveBeenCalled();

  fireEvent.click(screen.getByRole("button", { name: "删除条件组 3" }));
  fireEvent.click(screen.getByRole("button", { name: "删除条件组 2" }));
  expect(document.querySelectorAll("[data-filter-group]").length).toBe(0);
  expect(
    within(screen.getByRole("radiogroup", { name: automationsText.filterTargetLabel }))
      .getByRole("radio", { name: automationsText.filterTargetAt })
      .getAttribute("aria-checked"),
  ).toBe("true");
});

it("opens HistoryPreviewDrawer, shows 4 caveats in order, detects stale edits, expands samples inline without links, and closes on Escape", async () => {
  const postSpy = mockFormAPIs();
  const initialHref = window.location.href;
  const onDirtyChange = vi.fn();

  renderWithQuery(
    <AutomationForm
      task={makeTask({
        messageFilters: [{ directOnly: true, contains: ["退款"] }],
      })}
      onDirtyChange={onDirtyChange}
      onSubmit={vi.fn(async () => undefined)}
    />,
  );

  const previewBtn = screen.getByRole("button", { name: automationsText.previewHistoryBtn });
  fireEvent.click(previewBtn);

  await waitFor(() => expect(postSpy).toHaveBeenCalledWith("/api/v1/automations/preview-history", expect.anything()));
  const drawer = await screen.findByRole("dialog", { name: automationsText.previewHistoryTitle });
  expect(drawer).toBeTruthy();

  const notesBox = drawer.querySelector("[data-preview-notes]")!;
  const noteTexts = Array.from(notesBox.querySelectorAll("p")).map((p) => p.textContent ?? "");
  expect(noteTexts).toHaveLength(4);
  expect(noteTexts[0]).toContain("当前规则已停用");
  expect(noteTexts[1]).toContain("Acme 客服 L2");
  expect(noteTexts[2]).toBe("实际触发数可能更少");
  expect(noteTexts[3]).toContain("3 条消息的会话类型未知");
  expect(within(drawer).getByText("仅包含最近 500 条")).toBeTruthy();
  expect(screen.queryByText(/不调用模型/)).toBeNull();
  expect(screen.queryByText(/用近期已记录的消息元数据估算/)).toBeNull();

  expect(within(drawer).getByText(automationsText.previewHistoryUnknownTypeBadge)).toBeTruthy();

  const containsInput = screen.getByLabelText(automationsText.filterContainsLabel);
  fireEvent.change(containsInput, { target: { value: "故障" } });
  fireEvent.keyDown(containsInput, { key: "Enter" });
  expect(within(drawer).getByText(automationsText.previewHistoryStaleNotice)).toBeTruthy();

  fireEvent.click(within(drawer).getByRole("tab", { name: automationsText.previewHistoryTabSamples }));
  const sampleBtn = within(drawer).getByRole("button", { name: /运维告警群/ });
  expect(sampleBtn.getAttribute("aria-expanded")).toBe("false");
  fireEvent.click(sampleBtn);
  expect(sampleBtn.getAttribute("aria-expanded")).toBe("true");
  const detail = drawer.querySelector("[data-sample-detail]")!;
  expect(detail.textContent).toContain("evt_01JGK7Q1");
  expect(detail.textContent).toContain("msg_88131");
  expect(detail.textContent).toContain("全群日报");
  expect(detail.textContent).toContain(automationsText.previewHistoryNoBodyNote);
  expect(drawer.querySelectorAll("a").length).toBe(0);
  expect(window.location.href).toBe(initialHref);

  postSpy.mockClear();
  fireEvent.click(within(drawer).getByRole("radio", { name: automationsText.previewHistoryWindow24h }));
  await waitFor(() => expect(postSpy).toHaveBeenCalledOnce());
  expect((postSpy.mock.calls[0][1] as { body: { lookbackHours: number } }).body.lookbackHours).toBe(24);

  fireEvent.keyDown(window, { key: "Escape" });
  await waitFor(() => expect(document.querySelector("[data-history-preview]")).toBeNull());
});

it("displays active message filters and directOnly hint in AutomationTrialDrawer", async () => {
  mockFormAPIs();
  const task = makeTask({
    messageFilters: [
      { directOnly: true, contains: ["退款"], prefixes: ["/ask "] },
    ],
  });
  renderWithQuery(<AutomationTrialDrawer task={task} open={true} onOpenChange={vi.fn()} />);

  const activeFilters = document.querySelector("[data-trial-active-filters]")!;
  expect(activeFilters).toBeTruthy();
  expect(activeFilters.textContent).toContain(automationsText.filterTargetDirect);
  expect(activeFilters.textContent).toContain("退款");
  expect(activeFilters.textContent).toContain("/ask␣");
  expect(activeFilters.textContent).toContain(workbenchText.trialDirectOnlyHint);
});

it("M2 regression: blocks preview and save when a tag input has an over-limit draft and focuses the invalid input", async () => {
  const postSpy = mockFormAPIs();
  const onSubmit = vi.fn(async () => undefined);
  const existing = makeTask({
    enabled: true,
    messageFilters: [{ mentionSelf: true }],
  });
  renderWithQuery(<AutomationForm task={existing} onSubmit={onSubmit} />);

  const targetGroup = screen.getByRole("radiogroup", { name: automationsText.filterTargetLabel });
  fireEvent.click(within(targetGroup).getByRole("radio", { name: automationsText.filterTargetAll }));

  const containsInput = screen.getByLabelText(automationsText.filterContainsLabel) as HTMLInputElement;
  fireEvent.change(containsInput, { target: { value: "报".repeat(129) } });
  fireEvent.keyDown(containsInput, { key: "Enter" });
  expect(containsInput.getAttribute("aria-invalid")).toBe("true");
  expect(screen.getAllByText("每项最多 128 个字").length).toBeGreaterThanOrEqual(1);

  fireEvent.click(screen.getByRole("button", { name: automationsText.previewHistoryBtn }));
  expect(postSpy).not.toHaveBeenCalled();
  expect(document.querySelector("[data-history-preview]")).toBeNull();
  await waitFor(() => expect(document.activeElement).toBe(containsInput));

  fireEvent.click(screen.getByRole("button", { name: new RegExp(automationsText.save) }));
  expect(onSubmit).not.toHaveBeenCalled();
  await waitFor(() => expect(document.activeElement).toBe(containsInput));

  fireEvent.change(containsInput, { target: { value: "报价" } });
  fireEvent.keyDown(containsInput, { key: "Enter" });
  expect(containsInput.getAttribute("aria-invalid")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(automationsText.save) }));
  await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
  expect(onSubmit).toHaveBeenCalledWith({ messageFilters: [{ contains: ["报价"] }] });
});

it("M3/M4/M5 regressions: renders directUnresolved label when baseline>0, portals drawer to workbench body above subnav, and blocks window switch on invalid draft", async () => {
  const postSpy = mockFormAPIs(() =>
    ok({
      scannedCount: 21,
      truncated: false,
      oldestTime: "2026-12-27T08:00:00+08:00",
      newestTime: "2027-01-02T01:30:00+08:00",
      evaluatedAsEnabled: true,
      baselineEnabled: true,
      botDisabled: false,
      hasContentFilters: false,
      directUnresolvedCount: 21,
      counts: { baseline: 21, proposed: 0, added: 0, removed: 0, unchanged: 0, overlapped: 0 },
      totalAffectedSessions: 1,
      bySession: [
        {
          channelID: "ch_1",
          channelName: "acme_support_bot",
          sessionID: "cold",
          sessionName: "Cold Session",
          baseline: 21,
          proposed: 0,
          added: 0,
          removed: 0,
          overlapped: 0,
          directUnresolved: true,
        },
      ],
      samples: { added: [], removed: [], overlapped: [] },
    }),
  );

  renderWithQuery(
    <AutomationWorkbenchLayout activeView="automations" mode="create" headerTitle="编辑规则">
      <AutomationForm
        task={makeTask({
          messageFilters: [{ mentionSelf: true }, { directOnly: true }],
        })}
        onSubmit={vi.fn(async () => undefined)}
      />
    </AutomationWorkbenchLayout>,
  );

  fireEvent.click(screen.getByRole("button", { name: automationsText.previewHistoryBtn }));
  const drawer = await screen.findByRole("dialog", { name: automationsText.previewHistoryTitle });

  const workbenchBody = document.querySelector("[data-automation-body]") as HTMLElement;
  const workbenchLibrary = document.querySelector("[data-automation-library]") as HTMLElement;
  const backdrop = document.querySelector("[data-history-preview-backdrop]") as HTMLElement;
  expect(drawer.parentElement).toBe(workbenchBody);
  expect(backdrop.parentElement).toBe(workbenchBody);
  expect(workbenchLibrary.contains(drawer)).toBe(false);

  expect(within(drawer).getByText(/acme_support_bot · 未计入命中/)).toBeTruthy();
  expect(within(drawer).getByText(automationsText.previewHistoryUnknownTypeBadge)).toBeTruthy();
  expect(postSpy).toHaveBeenCalledTimes(1);

  fireEvent.click(screen.getByRole("button", { name: automationsText.filterAddOrGroup }));
  const win24 = within(drawer).getByRole("radio", { name: automationsText.previewHistoryWindow24h });
  const win7d = within(drawer).getByRole("radio", { name: automationsText.previewHistoryWindow7d });
  fireEvent.click(win24);
  expect(postSpy).toHaveBeenCalledTimes(1);
  expect(win7d.getAttribute("aria-checked")).toBe("true");
  expect(win24.getAttribute("aria-checked")).toBe("false");

  fireEvent.click(screen.getByRole("button", { name: "删除条件组 3" }));
  expect(win7d.getAttribute("aria-checked")).toBe("true");

  fireEvent.click(backdrop);
  expect(document.querySelector("[data-history-preview]")).toBeNull();
  expect(screen.getByLabelText(new RegExp(automationsText.name))).toBeTruthy();
});

it("M7 & no-false-dirty regression: displays compound mentionSelf+directOnly explicitly and keeps clicking active target idempotent without dirtying form", async () => {
  mockFormAPIs();
  const onSubmit = vi.fn(async () => undefined);
  const onDirtyChange = vi.fn();

  const compoundTask = makeTask({
    messageFilters: [{ mentionSelf: true, directOnly: true, contains: ["退款"] }],
  });
  renderWithQuery(
    <AutomationForm task={compoundTask} onDirtyChange={onDirtyChange} onSubmit={onSubmit} />,
  );

  const targetGroup = screen.getByRole("radiogroup", { name: automationsText.filterTargetLabel });
  const compoundRadio = within(targetGroup).getByRole("radio", {
    name: automationsText.filterTargetAtAndDirect,
  });
  expect(compoundRadio.getAttribute("aria-checked")).toBe("true");
  expect(
    within(targetGroup).getByRole("radio", { name: automationsText.filterTargetAt }).getAttribute("aria-checked"),
  ).toBe("false");

  onDirtyChange.mockClear();
  fireEvent.click(compoundRadio);
  expect(onDirtyChange).not.toHaveBeenCalledWith(true);

  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), {
    target: { value: "客户群退款分诊 v2" },
  });
  fireEvent.click(screen.getByRole("button", { name: new RegExp(automationsText.save) }));
  await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
  expect(onSubmit).toHaveBeenCalledWith({ name: "客户群退款分诊 v2" });

  cleanup();
  const normalDirty = vi.fn();
  renderWithQuery(
    <AutomationForm
      task={makeTask({ messageFilters: [{ mentionSelf: true }] })}
      onDirtyChange={normalDirty}
      onSubmit={vi.fn(async () => undefined)}
    />,
  );
  const normalGroup = screen.getByRole("radiogroup", { name: automationsText.filterTargetLabel });
  expect(within(normalGroup).queryByRole("radio", { name: automationsText.filterTargetAtAndDirect })).toBeNull();
  normalDirty.mockClear();
  fireEvent.click(within(normalGroup).getByRole("radio", { name: automationsText.filterTargetAt }));
  expect(normalDirty).not.toHaveBeenCalledWith(true);
});

it("M9 regression: collapsing multi-group back to single clears remounted tagErrors while preserving multi-group error blocking and error-group deletion recovery", async () => {
  const postSpy = mockFormAPIs();
  const onSubmit = vi.fn(async () => undefined);
  const existing = makeTask({
    enabled: true,
    messageFilters: [{ mentionSelf: true }],
  });
  renderWithQuery(<AutomationForm task={existing} onSubmit={onSubmit} />);

  fireEvent.click(screen.getByRole("button", { name: automationsText.filterAddOrGroup }));
  const cards = Array.from(document.querySelectorAll<HTMLElement>("[data-filter-group]"));
  expect(cards).toHaveLength(2);

  fireEvent.click(within(cards[0]).getByRole("radio", { name: automationsText.filterTargetDirect }));
  const g1Contains = within(cards[0]).getByLabelText(automationsText.filterContainsLabel) as HTMLInputElement;
  fireEvent.change(g1Contains, { target: { value: "报".repeat(129) } });
  fireEvent.keyDown(g1Contains, { key: "Enter" });
  expect(g1Contains.getAttribute("aria-invalid")).toBe("true");

  fireEvent.click(within(cards[1]).getByRole("radio", { name: automationsText.filterTargetAt }));
  fireEvent.click(screen.getByRole("button", { name: automationsText.previewHistoryBtn }));
  expect(postSpy).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(automationsText.save) }));
  expect(onSubmit).not.toHaveBeenCalled();

  fireEvent.click(within(cards[1]).getByRole("button", { name: "删除条件组 2" }));
  expect(document.querySelectorAll("[data-filter-group]")).toHaveLength(0);

  const singleContains = screen.getByLabelText(automationsText.filterContainsLabel) as HTMLInputElement;
  expect(singleContains.value).toBe("");
  expect(singleContains.getAttribute("aria-invalid")).toBeNull();
  expect(screen.queryByText("每项最多 128 个字")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: automationsText.previewHistoryBtn }));
  await screen.findByRole("dialog", { name: automationsText.previewHistoryTitle });
  expect(postSpy).toHaveBeenCalledTimes(1);
  expect(postSpy.mock.calls[0]?.[1]).toMatchObject({
    body: {
      messageFilters: [{ directOnly: true }],
    },
  });

  fireEvent.click(screen.getByRole("button", { name: new RegExp(automationsText.save) }));
  await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
  expect(onSubmit).toHaveBeenCalledWith({ messageFilters: [{ directOnly: true }] });

  cleanup();
  const postSpy2 = mockFormAPIs();
  postSpy2.mockClear();
  const onSubmit2 = vi.fn(async () => undefined);
  renderWithQuery(<AutomationForm task={existing} onSubmit={onSubmit2} />);

  fireEvent.click(screen.getByRole("button", { name: automationsText.filterAddOrGroup }));
  fireEvent.click(screen.getByRole("button", { name: automationsText.filterAddOrGroup }));
  const threeCards = Array.from(document.querySelectorAll<HTMLElement>("[data-filter-group]"));
  expect(threeCards).toHaveLength(3);

  fireEvent.click(within(threeCards[1]).getByRole("radio", { name: automationsText.filterTargetDirect }));
  const g2Contains = within(threeCards[1]).getByLabelText(automationsText.filterContainsLabel) as HTMLInputElement;
  fireEvent.change(g2Contains, { target: { value: "超".repeat(129) } });
  fireEvent.keyDown(g2Contains, { key: "Enter" });
  expect(g2Contains.getAttribute("aria-invalid")).toBe("true");

  fireEvent.click(within(threeCards[2]).getByRole("radio", { name: automationsText.filterTargetDirect }));
  fireEvent.click(screen.getByRole("button", { name: automationsText.previewHistoryBtn }));
  expect(postSpy2).not.toHaveBeenCalled();

  fireEvent.click(within(threeCards[1]).getByRole("button", { name: "删除条件组 2" }));
  fireEvent.click(screen.getByRole("button", { name: automationsText.previewHistoryBtn }));
  await screen.findByRole("dialog", { name: automationsText.previewHistoryTitle });
  expect(postSpy2).toHaveBeenCalledTimes(1);
});
