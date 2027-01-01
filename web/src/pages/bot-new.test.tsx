// @vitest-environment jsdom
import * as DialogPrimitive from "@radix-ui/react-dialog";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HeaderLocation, PageHeaderFrame } from "@/components/layout/page";
import { TooltipProvider } from "@/components/ui/menu";
import { ApiError, client, type Bot } from "@/lib/api";
import { events } from "@/lib/events";
import { chooseLocale } from "@/locales/locale-state";
import BotDetailPage from "@/pages/bot-detail";
import BotNewPage from "@/pages/bot-new";
import { appendPromptEditorText, setPromptEditorText } from "@/test/prompt-editor";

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

function renderBotApp(initialUrl = "/bots/new") {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { id: "u1", username: "admin", admin: true });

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

  const root = createRootRoute({ component: Shell });
  const app = createRoute({ getParentRoute: () => root, id: "app", component: Outlet });
  const botsRoute = createRoute({ getParentRoute: () => app, path: "/bots", component: () => <div>BotsList</div> });
  const botNewRoute = createRoute({ getParentRoute: () => app, path: "/bots/new", component: BotNewPage });
  const botDetailRoute = createRoute({
    getParentRoute: () => app,
    path: "/bots/$botID",
    validateSearch: (s: Record<string, unknown>) => ({
      filter: typeof s.filter === "string" ? s.filter : undefined,
      q: typeof s.q === "string" ? s.q : undefined,
    }),
    component: BotDetailPage,
  });
  const automationNewRoute = createRoute({
    getParentRoute: () => app,
    path: "/automations/new",
    validateSearch: (s: Record<string, unknown>) => ({
      botID: typeof s.botID === "string" ? s.botID : undefined,
    }),
    component: () => <div>AutomationNewView</div>,
  });
  const automationsRoute = createRoute({ getParentRoute: () => app, path: "/automations", component: () => <div>Automations</div> });
  const attentionRoute = createRoute({ getParentRoute: () => app, path: "/attention", component: () => <div>Attention</div> });
  const outboxRoute = createRoute({ getParentRoute: () => app, path: "/outbox", component: () => <div>Outbox</div> });
  const runsRoute = createRoute({ getParentRoute: () => app, path: "/runs", component: () => <div>Runs</div> });
  const libraryRoute = createRoute({ getParentRoute: () => app, path: "/library", component: () => <div>Library</div> });
  const assistantRoute = createRoute({ getParentRoute: () => app, path: "/assistant", component: () => <div>Assistant</div> });

  const router = createRouter({
    routeTree: root.addChildren([
      app.addChildren([
        botsRoute,
        botNewRoute,
        botDetailRoute,
        automationNewRoute,
        automationsRoute,
        attentionRoute,
        outboxRoute,
        runsRoute,
        libraryRoute,
        assistantRoute,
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

describe("W3 BotNewPage minimal 2-step guided flow & D-29 edit compatibility", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("renders strictly 2 steps with cartoon avatar picker and no slug/model/budget fields, submits exact {avatar, name, soul}, shows only Workbench in rail, and shows real soulPath on success panel", async () => {
    const postCalls: Array<{ path: string; body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [] });
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ path, body: init?.body });
      return ok({
        id: "bot_k3f9a2",
        slug: "bot-k3f9a2",
        name: "客户支持",
        description: "负责跟进重点客户的续费、报价与工单进展，起草回复，等我确认后再发出。",
        avatar: "sky",
        enabled: true,
        model: "",
        soulPath: "/custom/vault/support-soul.md",
        automationCount: 0,
        createdAt: "2026-12-20T00:00:00Z",
        updatedAt: "2026-12-20T00:00:00Z",
      } satisfies Bot);
    }) as never);

    const { router } = renderBotApp("/bots/new");

    await screen.findByRole("heading", { name: "新建 Bot" });
    expect(screen.queryByLabelText(/slug/i)).toBeNull();
    expect(screen.queryByLabelText(/模型/)).toBeNull();
    expect(screen.queryByLabelText(/预算/)).toBeNull();
    expect(screen.queryByLabelText(/外发/)).toBeNull();
    expect(screen.queryByRole("radiogroup", { name: /头像配色/ })).toBeNull();
    expect(screen.getByRole("button", { name: "更换头像" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "名称与头像" })).toBeTruthy();
    expect(document.querySelector("[data-automation-filters]")).toBeNull();

    const preview = screen.getByLabelText("SOUL 预览");
    expect(preview.textContent).toContain("（创建时生成）");

    fireEvent.change(screen.getByLabelText(/名称/), { target: { value: "客户支持" } });
    const introInput = await screen.findByLabelText(/介绍/);
    await setPromptEditorText(introInput, "先前手写的自定义介绍内容");
    expect(introInput.textContent).toBe("先前手写的自定义介绍内容");
    const roleBtn = screen.getByRole("button", { name: "客户跟进与回复起草" });
    fireEvent.click(roleBtn);
    await waitFor(() => expect(introInput.textContent).toContain("负责跟进重点客户"));
    expect(introInput.textContent).not.toContain("先前手写的自定义介绍内容");
    expect(roleBtn.getAttribute("aria-pressed")).toBe("true");

    expect(preview.textContent).toContain("# 客户支持");
    expect(preview.textContent).toContain("## 工作方式");

    fireEvent.click(screen.getByRole("button", { name: /创建 Bot/ }));

    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].path).toBe("/api/v1/bots");
    const body = postCalls[0].body!;
    expect(Object.keys(body).sort()).toEqual(["avatar", "name", "soul"]);
    expect(body.name).toBe("客户支持");
    expect(String(body.avatar)).toMatch(/^preset:[a-z]+\/[a-z]+$/);
    expect(String(body.soul)).toContain("# 客户支持");
    expect(String(body.soul)).toContain("## 工作方式");
    expect(String(body.soul)).toContain("负责跟进重点客户");

    const done = await screen.findByRole("region", { name: "Bot 已创建" });
    expect(done.textContent).toContain("custom / vault / support-soul.md");
    expect(done.textContent).not.toContain("bot-k3f9a2");
    expect(within(done).getByRole("button", { name: "稍后再说" })).toBeTruthy();

    fireEvent.click(within(done).getByRole("button", { name: "为它新建规则" }));
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/automations/new");
      expect(router.state.location.search).toMatchObject({ botID: "bot_k3f9a2" });
    });
  });

  it("M15: does not pre-truncate leading spaces or surrogate-pair runes before trim and validates 64-rune ceiling", async () => {
    const postCalls: Array<{ body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ body: init?.body });
      return ok({
        id: "bot_rune",
        slug: "bot-rune",
        name: String(init?.body?.name ?? ""),
        description: "",
        avatar: "sky",
        enabled: true,
        model: "",
        soulPath: "/bots/bot-rune/SOUL",
        automationCount: 0,
        createdAt: "2026-12-20T00:00:00Z",
        updatedAt: "2026-12-20T00:00:00Z",
      } satisfies Bot);
    }) as never);

    renderBotApp("/bots/new");
    const nameInput = (await screen.findByLabelText(/名称/)) as HTMLInputElement;
    expect(nameInput.hasAttribute("maxlength")).toBe(false);

    const sixtyFive = "甲".repeat(65);
    fireEvent.change(nameInput, { target: { value: sixtyFive } });
    await setPromptEditorText(await screen.findByLabelText(/介绍/), "负责巡检");
    fireEvent.click(screen.getByRole("button", { name: /创建 Bot/ }));
    expect((await screen.findByRole("alert")).textContent).toContain("64");
    expect(postCalls).toHaveLength(0);

    const padded64 = ` ${"甲".repeat(64)} `;
    fireEvent.change(nameInput, { target: { value: padded64 } });
    const preview = screen.getByLabelText("SOUL 预览");
    expect(preview.textContent).toContain(`# ${"甲".repeat(64)}`);
    fireEvent.click(screen.getByRole("button", { name: /创建 Bot/ }));
    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].body?.name).toBe("甲".repeat(64));

    cleanup();
    renderBotApp("/bots/new");
    const nameInput2 = (await screen.findByLabelText(/名称/)) as HTMLInputElement;
    const ext33 = "𠀀".repeat(33);
    fireEvent.change(nameInput2, { target: { value: ext33 } });
    await setPromptEditorText(await screen.findByLabelText(/介绍/), "扩展字符巡检");
    fireEvent.click(screen.getByRole("button", { name: /创建 Bot/ }));
    await waitFor(() => expect(postCalls).toHaveLength(2));
    expect(postCalls[1].body?.name).toBe(ext33);
  });

  it("validates required name/intro, guards dirty leave, and renders cleanly in English", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      return ok({ items: [] });
    }) as never);
    const postSpy = vi.spyOn(client, "POST");

    const { router } = renderBotApp("/bots/new");
    await screen.findByRole("heading", { name: "新建 Bot" });

    fireEvent.click(screen.getByRole("button", { name: /创建 Bot/ }));
    const alerts = await screen.findAllByRole("alert");
    expect(alerts.map((el) => el.textContent)).toEqual(["请填写名称", "请写一段介绍"]);
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText(/名称/)));
    expect(postSpy).not.toHaveBeenCalled();

    fireEvent.change(screen.getByLabelText(/名称/), { target: { value: "值班运维" } });
    void router.navigate({ to: "/bots" });
    const dialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect((screen.getByLabelText(/名称/) as HTMLInputElement).value).toBe("值班运维");

    cleanup();
    chooseLocale("en");
    const enView = renderBotApp("/bots/new");
    await screen.findByRole("heading", { name: "New Bot" });
    expect(enView.view.container.textContent).not.toMatch(/[\u4e00-\u9fff]/);
    expect(enView.view.container.textContent).not.toMatch(/\b(left|right|above|below)\b/i);
  });

  it("D-29: preserves legacy URL avatar and custom soulPath when editing only model on BotDetailPage", async () => {
    const legacyBot: Bot = {
      id: "bot_legacy",
      slug: "legacy-ops",
      name: "值班运维",
      description: "历史运维 Bot",
      avatar: "https://example.com/custom-avatar.png",
      enabled: true,
      model: "",
      soulPath: "/custom/team/OPS-SOUL.md",
      automationCount: 0,
      createdAt: "2026-12-01T00:00:00Z",
      updatedAt: "2026-12-01T00:00:00Z",
    };
    const patchCalls: Array<{ body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [legacyBot] });
      if (path === "/api/v1/bots/{botID}") return ok(legacyBot);
      if (path === "/api/v1/models") return ok({ items: [{ info: { id: "fast", name: "Fast" } }] });
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/library/files/read") throw new ApiError(404, "not_found", "not found");
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "PATCH").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      patchCalls.push({ body: init?.body });
      return ok({ ...legacyBot, model: "fast", updatedAt: "2026-12-20T01:00:00Z" });
    }) as never);

    renderBotApp("/bots/bot_legacy");

    await screen.findByRole("heading", { name: "值班运维" });
    fireEvent.pointerDown(screen.getByRole("button", { name: "页面操作" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: "编辑资料" }));
    const dialog = await screen.findByRole("dialog");
    const modelTrigger = within(dialog).getByLabelText("默认模型") as HTMLButtonElement;
    await waitFor(() => expect(modelTrigger.disabled).toBe(false));
    fireEvent.click(modelTrigger);
    fireEvent.click(await screen.findByRole("option", { name: /Fast/ }));

    fireEvent.click(within(dialog).getByRole("button", { name: "保存" }));

    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0].body).toEqual({ model: "fast" });
    expect(patchCalls[0].body).not.toHaveProperty("avatar");
    expect(patchCalls[0].body).not.toHaveProperty("soulPath");
    await act(async () => { await Promise.resolve(); });
  });

  it("W-B: supports / skill and @ library autocomplete inside Bot intro PromptInput and submits them in soul", async () => {
    const postCalls: Array<{ body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/skills") {
        return ok({
          items: [
            { id: "review-skill", name: "回复审查", description: "检查语气", content: "BODY", source: "user", disabled: false, overridden: false, readOnly: false },
          ],
          pagination: {},
        });
      }
      if (path === "/api/v1/directory") return ok({ items: [] });
      if (path === "/api/v1/library/nodes") {
        return ok([{ id: "doc_1", name: "客服手册", path: "/规程/客服手册", kind: "document" }]);
      }
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ body: init?.body });
      return ok({
        id: "bot_with_skills",
        slug: "审查助手",
        name: "审查助手",
        description: "",
        avatar: "",
        enabled: true,
        model: "",
        soulPath: "/bots/审查助手/SOUL",
        automationCount: 0,
        createdAt: "2026-12-21T00:00:00Z",
        updatedAt: "2026-12-21T00:00:00Z",
      } satisfies Bot);
    }) as never);

    renderBotApp("/bots/new");
    await screen.findByRole("heading", { name: "新建 Bot" });
    fireEvent.change(screen.getByLabelText(/名称/), { target: { value: "审查助手" } });

    const introEditor = await screen.findByLabelText(/介绍/);
    await setPromptEditorText(introEditor, "遵循 /rev");
    const slashMenu = await screen.findByRole("listbox", { name: "技能" });
    fireEvent.click(within(slashMenu).getByRole("option", { name: /回复审查/ }));

    await appendPromptEditorText(introEditor, " 并参考 @手册");
    const atMenu = await screen.findByRole("listbox", { name: "引用补全" });
    fireEvent.click(await within(atMenu).findByRole("option", { name: /客服手册/ }));

    fireEvent.click(screen.getByRole("button", { name: /创建 Bot/ }));
    await waitFor(() => expect(postCalls).toHaveLength(1));
    const soul = String(postCalls[0].body?.soul ?? "");
    expect(soul).toContain("/review-skill");
    expect(soul).toContain("@[客服手册](library://");
  });
});
