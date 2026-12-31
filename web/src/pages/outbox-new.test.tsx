// @vitest-environment jsdom
import * as DialogPrimitive from "@radix-ui/react-dialog";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HeaderLocation, PageHeaderFrame } from "@/components/layout/page";
import { TooltipProvider } from "@/components/ui/menu";
import { client, type OutboxTask } from "@/lib/api";
import { events } from "@/lib/events";
import { chooseLocale } from "@/locales/locale-state";
import OutboxNewPage from "@/pages/outbox-new";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: true,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
  Element.prototype.scrollIntoView = (() => {}) as typeof Element.prototype.scrollIntoView;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

function makeTask(overrides: Partial<OutboxTask> & { id: string }): OutboxTask {
  return {
    name: overrides.name ?? "元旦值班安排",
    status: overrides.status ?? "pending",
    requested: "send",
    authorKind: "principal",
    revision: 1,
    totalCount: overrides.totalCount ?? 2,
    doneCount: 0,
    failedCount: 0,
    canceledCount: 0,
    createdAt: "2026-12-20T06:00:00Z",
    updatedAt: "2026-12-20T06:00:00Z",
    targets: overrides.targets ?? [
      { position: 0, channelID: "c1", sessionID: "s1", sessionName: "华东重点客户对接群", channelOnline: true, status: "pending" },
      { position: 1, channelID: "c1", sessionID: "s2", sessionName: "研发全员群", channelOnline: true, status: "pending" },
    ],
    candidates: overrides.candidates ?? [
      { position: 0, authorKind: "principal", candidateDigest: "d0", editVersion: 1, contents: [{ type: "text", content: "甲" }] },
    ],
    ...overrides,
  };
}

function renderOutboxNew(initialUrl = "/outbox/new") {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "admin", admin: true });

  function Shell() {
    const [host, setHost] = useState<HTMLDivElement | null>(null);
    return (
      <DialogPrimitive.Root>
        <div className="flex h-[900px] w-[1440px] flex-col">
          <PageHeaderFrame setHost={setHost} />
          <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
            <HeaderLocation.Provider value={host}>
              <Outlet />
            </HeaderLocation.Provider>
          </div>
        </div>
      </DialogPrimitive.Root>
    );
  }

  const rootRoute = createRootRoute({ component: Shell });
  const appRoute = createRoute({ getParentRoute: () => rootRoute, id: "app", component: Outlet });
  const outboxRoute = createRoute({ getParentRoute: () => appRoute, path: "/outbox", component: () => <div>OutboxList</div> });
  const outboxNewRoute = createRoute({
    getParentRoute: () => appRoute,
    path: "/outbox/new",
    validateSearch: (s: Record<string, unknown>) => ({
      channelID: typeof s.channelID === "string" ? s.channelID : undefined,
      sessionID: typeof s.sessionID === "string" ? s.sessionID : undefined,
    }),
    component: OutboxNewPage,
  });
  const outboxDetailRoute = createRoute({
    getParentRoute: () => appRoute,
    path: "/outbox/$outboxID",
    component: () => <div>OutboxDetailView</div>,
  });
  const attentionRoute = createRoute({ getParentRoute: () => appRoute, path: "/attention", component: () => <div>Attention</div> });
  const botsRoute = createRoute({ getParentRoute: () => appRoute, path: "/bots", component: () => <div>Bots</div> });
  const automationsRoute = createRoute({ getParentRoute: () => appRoute, path: "/automations", component: () => <div>Automations</div> });
  const runsRoute = createRoute({ getParentRoute: () => appRoute, path: "/runs", component: () => <div>Runs</div> });

  const router = createRouter({
    routeTree: rootRoute.addChildren([
      appRoute.addChildren([
        outboxRoute,
        outboxNewRoute,
        outboxDetailRoute,
        attentionRoute,
        botsRoute,
        automationsRoute,
        runsRoute,
      ]),
    ]),
    history: createMemoryHistory({ initialEntries: [initialUrl] }),
  });

  const view = render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>,
  );

  return { view, router, queryClient };
}

function mockStandardApis() {
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  return vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } },
  ) => {
    if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "c1", name: "飞书工作号", type: "feishu", online: true },
          { id: "c2", name: "钉钉通知号", type: "dingtalk", online: true },
          { id: "c_ro", name: "只读归档", type: "slack", online: true },
          { id: "c_off", name: "Mattermost", type: "mattermost", online: false },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      const chID = init?.params?.path?.channelID;
      if (chID === "c_ro") return ok({ online: true, items: [{ name: "message.read", readOnly: true }] });
      return ok({ online: chID !== "c_off", items: [{ name: "message.read", readOnly: true }, { name: "message.send", readOnly: false }] });
    }
    if (path === "/api/v1/channels/{channelID}/sessions") {
      const chID = init?.params?.path?.channelID;
      const after = init?.params?.query?.after;
      if (chID === "c1") {
        if (after === "cur_page_2") {
          return ok({
            items: [{ id: "s51", name: "海外支持二线群" }],
            pagination: { has_more_after: false },
          });
        }
        return ok({
          items: [
            { id: "s1", name: "华东重点客户对接群" },
            { id: "s2", name: "研发全员群" },
          ],
          pagination: { has_more_after: true, after_cursor: "cur_page_2" },
        });
      }
      return ok({ items: [], pagination: {} });
    }
    if (path === "/api/v1/files") {
      const before = init?.params?.query?.before;
      const keyword = String(init?.params?.query?.keyword ?? "").trim().toLowerCase();
      if (keyword) {
        const allFiles = [
          {
            id: "file_01",
            name: "Q4-排期表.pdf",
            ext: "pdf",
            size: 2048,
            mimeType: "application/pdf",
            status: "success",
            ref: "media://file_01",
            createdAt: "2026-12-20T00:00:00Z",
          },
          {
            id: "file_101",
            name: "2027-预算草案.pdf",
            ext: "pdf",
            size: 4096,
            mimeType: "application/pdf",
            status: "success",
            ref: "media://file_101",
            createdAt: "2026-12-19T00:00:00Z",
          },
        ];
        return ok({
          items: allFiles.filter((f) => f.name.toLowerCase().includes(keyword)),
          pagination: { has_more_before: false },
        });
      }
      if (before === "cur_files_2") {
        return ok({
          items: [
            {
              id: "file_101",
              name: "2027-预算草案.pdf",
              ext: "pdf",
              size: 4096,
              mimeType: "application/pdf",
              status: "success",
              ref: "media://file_101",
              createdAt: "2026-12-19T00:00:00Z",
            },
          ],
          pagination: { has_more_before: false },
        });
      }
      return ok({
        items: [
          {
            id: "file_01",
            name: "Q4-排期表.pdf",
            ext: "pdf",
            size: 2048,
            mimeType: "application/pdf",
            status: "success",
            ref: "media://file_01",
            createdAt: "2026-12-20T00:00:00Z",
          },
          {
            id: "file_02",
            name: "待上传中.png",
            ext: "png",
            size: 512,
            mimeType: "image/png",
            status: "pending",
            ref: "media://file_02",
            createdAt: "2026-12-20T00:00:00Z",
          },
        ],
        pagination: { has_more_before: true, before_cursor: "cur_files_2" },
      });
    }
    return ok({ items: [], pagination: {} });
  }) as never);
}

describe("W3 OutboxNewPage guided 3-step compose", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("posts exact SPEC §5.6.1 payload with multi-bubbles, reorder, RFC3339 scheduledAt, and shows status-accurate success panel", async () => {
    mockStandardApis();
    const postCalls: Array<{ path: string; body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ path, body: init?.body });
      return ok(makeTask({ id: "ob_w3_1", name: "元旦值班安排", status: "scheduled" }));
    }) as never);

    const { router } = renderOutboxNew("/outbox/new?channelID=c1&sessionID=s1");

    const s2Chip = await screen.findByRole("button", { name: /研发全员群/ });
    fireEvent.click(s2Chip);

    fireEvent.change(screen.getByLabelText(/主题/), { target: { value: "元旦值班安排" } });

    fireEvent.change(screen.getByLabelText("第 1 条消息内容"), { target: { value: "乙" } });
    fireEvent.click(screen.getByRole("button", { name: "添加一条消息" }));
    fireEvent.change(screen.getByLabelText("第 2 条消息内容"), { target: { value: "甲" } });
    fireEvent.click(screen.getByRole("button", { name: "上移第 2 条气泡" }));

    const preview = screen.getByLabelText("消息预览");
    expect(preview.textContent).toContain("华东重点客户对接群");
    expect(preview.textContent).toContain("另 1 个会话内容相同");
    expect(preview.textContent).toContain("甲");
    expect(preview.textContent).toContain("乙");

    fireEvent.click(screen.getByRole("radio", { name: "定时发送" }));
    fireEvent.change(screen.getByLabelText(/定时时间/), { target: { value: "2099-12-21T09:00" } });

    fireEvent.click(screen.getByRole("button", { name: /定时发送/ }));

    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].path).toBe("/api/v1/outbox");
    const body = postCalls[0].body!;
    expect(Object.keys(body).sort()).toEqual(["candidates", "name", "priority", "requested", "scheduledAt", "targets"]);
    expect(body).toEqual({
      name: "元旦值班安排",
      targets: [
        { channelID: "c1", sessionID: "s1" },
        { channelID: "c1", sessionID: "s2" },
      ],
      requested: "send",
      candidates: [{ contents: [{ type: "text", content: "甲" }, { type: "text", content: "乙" }] }],
      scheduledAt: new Date("2099-12-21T09:00").toISOString(),
      priority: 0,
    });

    const done = await screen.findByRole("region", { name: "发信已提交" });
    expect(done.textContent).toContain("已排期");
    fireEvent.click(within(done).getByRole("button", { name: "查看发信" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox/ob_w3_1"));
  });

  it("blocks multi-target mention/quote conflict without silently dropping content, shows @ hint, and supports queued + write-another reset", async () => {
    mockStandardApis();
    const postCalls: Array<{ path: string; body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ path, body: init?.body });
      return ok(makeTask({ id: "ob_w3_q", status: "pending" }));
    }) as never);

    const { router } = renderOutboxNew("/outbox/new?channelID=c1&sessionID=s1");

    const bubble1 = await screen.findByLabelText("第 1 条消息内容");
    fireEvent.change(bubble1, { target: { value: "请值班同学确认 @值班运维" } });
    fireEvent.click(screen.getByRole("button", { name: "@所有人" }));
    fireEvent.click(screen.getByRole("button", { name: "引用" }));
    const quoteInput = screen.getByLabelText("引用消息 ID") as HTMLInputElement;
    fireEvent.change(quoteInput, { target: { value: "msg_100" } });

    fireEvent.click(await screen.findByRole("button", { name: /研发全员群/ }));
    expect(screen.getByRole("alert").textContent).toContain("多目标发送不支持 @提及或引用消息 ID");
    expect(screen.getByText(/多目标发送不支持 @提及，正文中的 @ 将按普通文本发出/)).toBeTruthy();
    expect((screen.getByLabelText("第 1 条消息内容") as HTMLTextAreaElement).value).toBe("请值班同学确认 @值班运维");
    expect((screen.getByRole("button", { name: "@所有人" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "引用" }) as HTMLButtonElement).disabled).toBe(true);
    expect(quoteInput.disabled).toBe(true);
    expect(quoteInput.readOnly).toBe(true);
    expect(quoteInput.value).toBe("msg_100");
    expect((screen.getByRole("button", { name: "取消引用" }) as HTMLButtonElement).disabled).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: /移除 研发全员群/ }));
    expect(quoteInput.disabled).toBe(false);
    fireEvent.click(await screen.findByRole("button", { name: /研发全员群/ }));
    expect(quoteInput.disabled).toBe(true);

    const submitBtn = screen.getByRole("button", { name: /立即发送/ }) as HTMLButtonElement;
    expect(submitBtn.disabled).toBe(true);
    fireEvent.click(submitBtn);
    await act(async () => { await Promise.resolve(); });
    expect(postCalls).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: "移除所有提及与引用" }));
    expect((screen.getByLabelText("第 1 条消息内容") as HTMLTextAreaElement).value).toBe("请值班同学确认 @值班运维");
    fireEvent.click(screen.getByRole("button", { name: /立即发送/ }));

    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].body).not.toHaveProperty("scheduledAt");
    expect(postCalls[0].body).toEqual({
      name: "",
      targets: [
        { channelID: "c1", sessionID: "s1" },
        { channelID: "c1", sessionID: "s2" },
      ],
      requested: "send",
      candidates: [{ contents: [{ type: "text", content: "请值班同学确认 @值班运维" }] }],
      priority: 0,
    });

    const done = await screen.findByRole("region", { name: "发信已提交" });
    expect(done.textContent).toContain("已排队");

    fireEvent.click(within(done).getByRole("button", { name: "再写一封" }));
    const resetBubble = (await screen.findByLabelText("第 1 条消息内容")) as HTMLTextAreaElement;
    expect(resetBubble.value).toBe("");
    expect((screen.getByRole("button", { name: /立即发送/ }) as HTMLButtonElement).disabled).toBe(true);

    void router.navigate({ to: "/outbox" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/outbox"));
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("M9/M10/M11/M12/M16: supports paginated sessions, comma session IDs, channel-switch draft clear, file attachments with reorder, empty-state disable, and server pending receipt on scheduled send", async () => {
    mockStandardApis();
    const postCalls: Array<{ path: string; body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ path, body: init?.body });
      return ok(makeTask({ id: "ob_w3_pending_receipt", status: "pending" }));
    }) as never);

    renderOutboxNew("/outbox/new");

    const initialSubmit = (await screen.findByRole("button", { name: /立即发送/ })) as HTMLButtonElement;
    expect(initialSubmit.disabled).toBe(true);
    expect(screen.getByText("请至少选择一个发送对象。")).toBeTruthy();

    fireEvent.click(await screen.findByRole("button", { name: /华东重点客户对接群/ }));
    fireEvent.change(screen.getByPlaceholderText("按名称或 ID 筛选会话"), { target: { value: "海外支持二线群" } });
    expect(screen.queryByRole("button", { name: "华东重点客户对接群" })).toBeNull();
    expect(screen.getByRole("button", { name: "移除 华东重点客户对接群" })).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: /加载更多（已显示/ }));
    const page2Chip = await screen.findByRole("button", { name: /海外支持二线群/ });
    fireEvent.click(page2Chip);

    fireEvent.click(screen.getByText("高级：手动输入 Session ID"));
    const manualBox = screen.getByLabelText("会话 ID") as HTMLTextAreaElement;
    fireEvent.change(manualBox, { target: { value: "east,west" } });
    fireEvent.click(screen.getByRole("button", { name: "添加" }));
    expect(manualBox.value).toBe("");

    fireEvent.change(manualBox, { target: { value: "unsaved_c1_id" } });
    fireEvent.change(screen.getByLabelText("账号"), { target: { value: "c2" } });
    expect(manualBox.value).toBe("");
    fireEvent.change(manualBox, { target: { value: "ding_room_1" } });
    fireEvent.click(screen.getByRole("button", { name: "添加" }));

    fireEvent.change(screen.getByLabelText("第 1 条消息内容"), { target: { value: "第二段说明" } });
    fireEvent.click(screen.getByRole("button", { name: "添加一条消息" }));
    fireEvent.change(screen.getByLabelText("第 2 条消息内容"), { target: { value: "请查收排期" } });
    const attachBtns = screen.getAllByRole("button", { name: "附件" });
    fireEvent.click(attachBtns[1]);
    fireEvent.click(await screen.findByRole("button", { name: /Q4-排期表\.pdf/ }));
    expect(screen.queryByRole("button", { name: /待上传中\.png/ })).toBeNull();
    fireEvent.click(await screen.findByRole("button", { name: "加载更多" }));
    expect(await screen.findByRole("button", { name: /2027-预算草案\.pdf/ })).toBeTruthy();
    fireEvent.change(screen.getByLabelText("按文件名筛选"), { target: { value: "预算草案" } });
    fireEvent.click(await screen.findByRole("button", { name: /2027-预算草案\.pdf/ }));
    fireEvent.click(screen.getByRole("button", { name: "上移第 2 条气泡" }));

    const preview = screen.getByLabelText("消息预览");
    expect(preview.textContent).toContain("Q4-排期表.pdf");
    expect(preview.textContent).toContain("2027-预算草案.pdf");

    fireEvent.click(screen.getByRole("radio", { name: "定时发送" }));
    fireEvent.change(screen.getByLabelText(/定时时间/), { target: { value: "2099-12-21T09:00" } });
    fireEvent.click(screen.getByRole("button", { name: /定时发送/ }));

    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].body).toEqual({
      name: "",
      targets: [
        { channelID: "c1", sessionID: "s1" },
        { channelID: "c1", sessionID: "s51" },
        { channelID: "c1", sessionID: "east,west" },
        { channelID: "c2", sessionID: "ding_room_1" },
      ],
      requested: "send",
      candidates: [
        {
          contents: [
            {
              type: "mixed",
              content: "请查收排期",
              media: [
                {
                  url: "media://file_01",
                  type: "file",
                  name: "Q4-排期表.pdf",
                  mimeType: "application/pdf",
                  size: 2048,
                },
                {
                  url: "media://file_101",
                  type: "file",
                  name: "2027-预算草案.pdf",
                  mimeType: "application/pdf",
                  size: 4096,
                },
              ],
            },
            { type: "text", content: "第二段说明" },
          ],
        },
      ],
      scheduledAt: new Date("2099-12-21T09:00").toISOString(),
      priority: 0,
    });

    const done = await screen.findByRole("region", { name: "发信已提交" });
    expect(done.textContent).toContain("已排队");
    expect(done.textContent).not.toContain("已排期");
  });

  it("R2 M3: clears uncommitted manual session draft when default effective channel changes after channel refresh", async () => {
    let c1Online = true;
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") {
        return ok({
          items: [
            { id: "c1", name: "渠道 A", type: "feishu", online: c1Online },
            { id: "c2", name: "渠道 B", type: "dingtalk", online: true },
          ],
          pagination: {},
        });
      }
      if (path === "/api/v1/channels/{channelID}/tools") {
        const chID = init?.params?.path?.channelID;
        return ok({ online: chID === "c2" || c1Online, items: [{ name: "message.send", readOnly: false }] });
      }
      if (path === "/api/v1/channels/{channelID}/sessions") {
        const chID = init?.params?.path?.channelID;
        if (chID === "c1") return ok({ items: [{ id: "s1", name: "渠道 A 会话" }], pagination: {} });
        return ok({ items: [], pagination: {} });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const { queryClient } = renderOutboxNew("/outbox/new");
    fireEvent.click(await screen.findByRole("button", { name: /渠道 A 会话/ }));
    fireEvent.click(screen.getByText("高级：手动输入 Session ID"));
    const manualBox = screen.getByLabelText("会话 ID") as HTMLTextAreaElement;
    fireEvent.change(manualBox, { target: { value: "east,west" } });
    expect(manualBox.value).toBe("east,west");

    c1Online = false;
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["channels"] });
    });

    await waitFor(() => expect((screen.getByLabelText("账号") as HTMLSelectElement).value).toBe("c2"));
    expect(manualBox.value).toBe("");
    expect((screen.getByRole("button", { name: "添加" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByRole("button", { name: /移除 渠道 A 会话/ })).toBeTruthy();
  });

  it("blocks read-only channel prefill, warns on offline channel, guards dirty leave, and renders cleanly in English", async () => {
    mockStandardApis();
    const postCalls: unknown[] = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: unknown) => {
      postCalls.push({ path, init });
      return ok(makeTask({ id: "ob_ro", status: "pending" }));
    }) as never);

    const { router } = renderOutboxNew("/outbox/new?channelID=c_ro&sessionID=s1");
    await waitFor(() => expect(screen.getAllByText(/只读通道/).length).toBeGreaterThan(0));
    fireEvent.change(screen.getByLabelText("第 1 条消息内容"), { target: { value: "测试只读拦截" } });
    expect((screen.getByRole("button", { name: /立即发送/ }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: /立即发送/ }));
    await act(async () => { await Promise.resolve(); });
    expect(postCalls).toHaveLength(0);

    fireEvent.change(screen.getByLabelText("账号"), { target: { value: "c_off" } });
    expect(await screen.findByText(/该通道当前离线/)).toBeTruthy();

    void router.navigate({ to: "/outbox" });
    const dialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect((screen.getByLabelText("第 1 条消息内容") as HTMLTextAreaElement).value).toBe("测试只读拦截");

    cleanup();
    chooseLocale("en");
    mockStandardApis();
    const enView = renderOutboxNew("/outbox/new");
    await screen.findByRole("heading", { name: "New send" });
    expect(enView.view.container.textContent).not.toMatch(/[\u4e00-\u9fff]/);
    expect(enView.view.container.textContent).not.toMatch(/\b(left|right|above|below)\b/i);
  });
});
