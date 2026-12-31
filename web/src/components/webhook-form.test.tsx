// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { client, type Webhook } from "@/lib/api";
import { automationsText } from "@/locales/automations";
import { chooseLocale } from "@/locales/locale-state";
import { webhooksText } from "@/locales/webhooks";
import { WebhookForm, type WebhookBody } from "./webhook-form";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = (() => ({
    matches: true,
    addEventListener() {},
    removeEventListener() {},
  })) as never;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

const BUILTIN_EVENT_TYPES = [
  { type: "message.created", builtin: true, domain: "channel", durable: true, webhookEligible: true, automationEligible: false },
  { type: "message.updated", builtin: true, domain: "channel", durable: false, webhookEligible: true, automationEligible: false },
  { type: "message.removed", builtin: true, domain: "channel", durable: false, webhookEligible: true, automationEligible: false },
  { type: "subsession.updated", builtin: true, domain: "channel", durable: true, webhookEligible: true, automationEligible: true },
  { type: "channel.updated", builtin: true, domain: "channel", durable: true, webhookEligible: true, automationEligible: true },
  { type: "channel.status", builtin: true, domain: "channel", durable: false, webhookEligible: true, automationEligible: false },
  { type: "run.finished", builtin: true, domain: "automation", durable: false, webhookEligible: true, automationEligible: false },
  { type: "pending_action.updated", builtin: true, domain: "automation", durable: false, webhookEligible: true, automationEligible: false },
  { type: "outbox.drafted", builtin: true, domain: "automation", durable: false, webhookEligible: true, automationEligible: false },
  { type: "outbox.finished", builtin: true, domain: "automation", durable: false, webhookEligible: true, automationEligible: false },
  { type: "bot.updated", builtin: true, domain: "system", durable: false, webhookEligible: true, automationEligible: false },
  { type: "plugin.changed", builtin: true, domain: "system", durable: false, webhookEligible: true, automationEligible: false },
  { type: "plugin.config_changed", builtin: true, domain: "system", durable: false, webhookEligible: true, automationEligible: false },
  { type: "plugin.view_event", builtin: true, domain: "system", durable: false, webhookEligible: false, automationEligible: false },
];

function setupApiMocks(options?: { onSessionListCall?: (channelID?: string) => void }) {
  vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    opts?: { params?: { path?: { channelID?: string } } },
  ) => {
    if (path === "/api/v1/events/types") {
      return ok({
        items: [
          ...BUILTIN_EVENT_TYPES,
          { type: "slack.database.changed", builtin: false, domain: "channel", durable: true, webhookEligible: true, automationEligible: true },
          { type: "rpa.invoice.failed", builtin: false, domain: "channel", durable: true, webhookEligible: true, automationEligible: true },
        ],
      });
    }
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_dc", type: "discord", name: "Discord · Alice", online: true },
          { id: "ch_sl", type: "slack", name: "Slack 工作区", online: true },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      return ok({ online: true, items: [{ name: "session.list" }] });
    }
    if (path === "/api/v1/channels/{channelID}/sessions") {
      options?.onSessionListCall?.(opts?.params?.path?.channelID);
      return ok({ items: [{ id: "s1", name: "交付大群" }], pagination: {} });
    }
    if (path === "/api/v1/identities/labels") {
      return ok({ items: [{ label: "vip", count: 2 }] });
    }
    if (path === "/api/v1/bots") {
      return ok({ items: [{ id: "bot_1", name: "客户支持", enabled: true }] });
    }
    if (path === "/api/v1/automations") {
      return ok({
        items: [
          { id: "atm_1", name: "客户问题分诊", botID: "bot_1", trigger: "message", enabled: true },
          { id: "atm_2", name: "每日研发群简报", trigger: "cron", enabled: true },
        ],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  }) as never);
}

function renderForm(props: {
  webhook?: Webhook;
  onSubmit: (body: WebhookBody) => Promise<unknown>;
  onCancel?: () => void;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={query}>
      <WebhookForm
        webhook={props.webhook}
        onCancel={props.onCancel ?? (() => {})}
        onSubmit={props.onSubmit}
        onDirtyChange={props.onDirtyChange}
      />
    </QueryClientProvider>,
  );
}

describe("WebhookForm (full-page)", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
    setupApiMocks();
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("renders borderless full-page form (no drawer), shows domain scopes conditionally, rejects excluded patterns, and blocks empty specific channel or automation scope", async () => {
    const sessionCalls: Array<string | undefined> = [];
    vi.restoreAllMocks();
    setupApiMocks({ onSessionListCall: (chID) => sessionCalls.push(chID) });

    const submitted: WebhookBody[] = [];
    const { container } = renderForm({
      onSubmit: async (body) => {
        submitted.push(body);
      },
    });

    expect(container.querySelector("[data-webhook-form-drawer]")).toBeNull();
    expect(container.querySelector("[data-webhook-form]")).not.toBeNull();
    expect(container.querySelector('[data-scope-section="channel"]')).not.toBeNull();
    expect(container.querySelector('[data-scope-section="automation"]')).toBeNull();

    const patternInput = screen.getByRole("textbox", { name: webhooksText.eventInputAria });
    fireEvent.change(patternInput, { target: { value: "chat.*" } });
    fireEvent.click(screen.getByRole("button", { name: webhooksText.addEventBtn }));
    expect(screen.getByRole("alert").textContent).toBe(webhooksText.notSubscribable);

    fireEvent.change(patternInput, { target: { value: "*.failed" } });
    fireEvent.click(screen.getByRole("button", { name: webhooksText.addEventBtn }));
    expect(container.querySelector('[data-scope-section="channel"]')).not.toBeNull();
    expect(container.querySelector('[data-scope-section="automation"]')).not.toBeNull();

    fireEvent.change(screen.getByLabelText(new RegExp(webhooksText.targetUrl)), {
      target: { value: "https://hooks.example.com/v1" },
    });

    const chSection = container.querySelector<HTMLElement>('[data-scope-section="channel"]')!;
    fireEvent.click(within(chSection).getByRole("button", { name: webhooksText.specificChannelsAndSessions }));
    const createBtn = screen.getByRole("button", { name: webhooksText.createBtn }) as HTMLButtonElement;
    expect(createBtn.disabled).toBe(true);
    expect(sessionCalls).toEqual([]);

    fireEvent.click(within(chSection).getByRole("button", { name: webhooksText.addChannelRule }));
    const channelMenu = await screen.findByRole("menu", { name: webhooksText.chooseChannelAria });
    const discordItem = await within(channelMenu).findByRole("menuitem", { name: /Discord · Alice/ });
    fireEvent.click(discordItem);
    expect(within(chSection).getByText("Discord · Alice")).toBeTruthy();
    expect(createBtn.disabled).toBe(false);
    expect(sessionCalls).toEqual([]);

    const autoSection = container.querySelector<HTMLElement>('[data-scope-section="automation"]')!;
    fireEvent.click(within(autoSection).getByRole("button", { name: webhooksText.specificBotsOrRules }));
    expect(createBtn.disabled).toBe(true);

    const botCheckbox = await within(autoSection).findByRole("checkbox", { name: "客户支持" });
    fireEvent.click(botCheckbox);
    expect(createBtn.disabled).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "移除 *.failed" }));
    expect(container.querySelector('[data-scope-section="automation"]')).toBeNull();

    fireEvent.click(createBtn);
    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0].scope).toEqual({
      channels: [{ channelID: "ch_dc" }],
    });
  });

  it("editing an existing mixed/automation webhook preserves scope.automations intact", async () => {
    const existing: Webhook = {
      id: "wh_mixed",
      name: "值班告警",
      url: "https://alerts.example.com/hook",
      secret: "whsec_abcdef1234567890",
      events: ["run.finished", "pending_action.updated"],
      scope: {
        automations: {
          botIDs: ["bot_1"],
          automationIDs: ["atm_2"],
        },
      },
      status: "enabled",
      metadata: {},
      delivered24h: 12,
      delivered24hCapped: false,
      failed24h: 0,
      failed24hCapped: false,
      unackedDrops: 0,
      drops: [],
      createdAt: "2026-12-20T00:00:00Z",
      updatedAt: "2026-12-25T00:00:00Z",
    };

    const submitted: WebhookBody[] = [];
    const { container } = renderForm({
      webhook: existing,
      onSubmit: async (body) => {
        submitted.push(body);
      },
    });

    expect(container.querySelector('[data-scope-section="channel"]')).toBeNull();
    expect(container.querySelector('[data-scope-section="automation"]')).not.toBeNull();

    fireEvent.change(screen.getByLabelText(webhooksText.nameLabel), {
      target: { value: "值班告警 v2" },
    });
    fireEvent.click(screen.getByRole("button", { name: webhooksText.saveBtn }));

    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0]).toMatchObject({
      name: "值班告警 v2",
      url: "https://alerts.example.com/hook",
      events: ["run.finished", "pending_action.updated"],
      scope: {
        automations: {
          botIDs: ["bot_1"],
          automationIDs: ["atm_2"],
        },
      },
    });
  });

  it("preserves multiple labeled channel rules on the same channel verbatim and removes a single label cleanly", async () => {
    const existing: Webhook = {
      id: "wh_labels",
      name: "多标签规则",
      url: "https://labels.example.com/hook",
      secret: "whsec_abcdef1234567890",
      events: ["message.created"],
      scope: {
        channels: [
          { channelID: "ch_dc", sessionIDs: ["sess_A"], labels: ["vip"] },
          { channelID: "ch_dc", sessionIDs: ["sess_B"], labels: ["staff"] },
        ],
      },
      sessionNames: {
        "ch_dc:sess_A": "VIP 交付群",
        "ch_dc:sess_B": "内部协调群",
      },
      status: "enabled",
      metadata: {},
      delivered24h: 0,
      delivered24hCapped: false,
      failed24h: 0,
      failed24hCapped: false,
      unackedDrops: 0,
      drops: [],
      createdAt: "2026-12-20T00:00:00Z",
      updatedAt: "2026-12-25T00:00:00Z",
    };

    const submitted: WebhookBody[] = [];
    renderForm({
      webhook: existing,
      onSubmit: async (body) => {
        submitted.push(body);
      },
    });

    expect(await screen.findByText("VIP 交付群")).toBeTruthy();
    expect(screen.getByText("内部协调群")).toBeTruthy();
    expect(screen.getByText("vip")).toBeTruthy();
    expect(screen.getByText("staff")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "移除 vip" }));
    expect(screen.queryByRole("button", { name: "移除 vip" })).toBeNull();
    expect(screen.getByRole("button", { name: "移除 staff" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: webhooksText.saveBtn }));
    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0].scope?.channels).toEqual([
      { channelID: "ch_dc", sessionIDs: ["sess_A"] },
      { channelID: "ch_dc", sessionIDs: ["sess_B"], labels: ["staff"] },
    ]);
  });

  it("tests unsaved URLs inline via POST /api/v1/webhooks/test and ignores stale results after URL edit", async () => {
    let resolveProbe: ((v: unknown) => void) | undefined;
    const probeBodies: unknown[] = [];
    vi.spyOn(client, "POST").mockImplementation(((path: string, opts?: { body?: unknown }) => {
      if (path === "/api/v1/webhooks/test") {
        probeBodies.push(opts?.body);
        return new Promise((resolve) => {
          resolveProbe = resolve;
        });
      }
      return Promise.resolve(ok({}));
    }) as never);

    renderForm({ onSubmit: async () => {} });

    const urlInput = screen.getByLabelText(new RegExp(webhooksText.targetUrl));
    const testBtn = screen.getByRole("button", { name: webhooksText.testBtn }) as HTMLButtonElement;
    expect(testBtn.disabled).toBe(true);

    fireEvent.change(urlInput, { target: { value: "https://first.example.com/hook" } });
    expect(testBtn.disabled).toBe(false);

    fireEvent.click(testBtn);
    await waitFor(() => expect(probeBodies).toHaveLength(1));
    expect(probeBodies[0]).toEqual({ url: "https://first.example.com/hook" });

    fireEvent.change(urlInput, { target: { value: "https://second.example.com/hook" } });

    resolveProbe?.(ok({ ok: true, statusCode: 200, latencyMs: 42 }));
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.queryByText(/200/)).toBeNull();
  });

  it("protects whole-bot automation scope when >20 pages truncate", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (
      path: string,
      opts?: { params?: { query?: { after?: string } } },
    ) => {
      if (path === "/api/v1/events/types") return ok({ items: BUILTIN_EVENT_TYPES });
      if (path === "/api/v1/bots") {
        return ok({ items: [{ id: "bot_big", name: "大 Bot", enabled: true }] });
      }
      if (path === "/api/v1/automations") {
        const pageNum = opts?.params?.query?.after ? Number(opts.params.query.after) : 0;
        const start = pageNum * 100;
        const items = Array.from({ length: 100 }, (_, i) => ({
          id: `atm_${start + i + 1}`,
          name: `大规则 ${start + i + 1}`,
          botID: "bot_big",
          trigger: "message",
          enabled: true,
        }));
        return ok({
          items,
          pagination: { has_more_after: pageNum < 20, after_cursor: pageNum < 20 ? String(pageNum + 1) : undefined },
        });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const existing: Webhook = {
      id: "wh_incomplete",
      name: "完整保护测试",
      url: "https://incomplete.example.com/hook",
      secret: "whsec_abcdef1234567890",
      events: ["run.finished"],
      scope: {
        automations: { botIDs: ["bot_big"] },
      },
      status: "enabled",
      metadata: {},
      delivered24h: 0,
      delivered24hCapped: false,
      failed24h: 0,
      failed24hCapped: false,
      unackedDrops: 0,
      drops: [],
      createdAt: "2026-12-20T00:00:00Z",
      updatedAt: "2026-12-25T00:00:00Z",
    };

    const submitted: WebhookBody[] = [];
    const { container } = renderForm({
      webhook: existing,
      onSubmit: async (body) => {
        submitted.push(body);
      },
    });

    await waitFor(() => {
      expect(container.querySelector('[data-scope-incomplete="automations"]')).not.toBeNull();
    });

    const autoChild = screen.getByTitle("大规则 1") as HTMLButtonElement;
    expect(autoChild.disabled).toBe(true);
    fireEvent.click(autoChild);

    fireEvent.click(screen.getByRole("button", { name: webhooksText.saveBtn }));
    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0].scope).toEqual({
      automations: { botIDs: ["bot_big"] },
    });
  });

  it("M3: pressing Enter inside the Bot/rule filter input does not submit the webhook form", async () => {
    const existing: Webhook = {
      id: "wh_auto_filter",
      name: "自动化过滤测试",
      url: "https://filter.example.com/hook",
      secret: "whsec_abcdef1234567890",
      events: ["run.finished"],
      scope: {
        automations: { botIDs: ["bot_1"] },
      },
      status: "enabled",
      metadata: {},
      delivered24h: 0,
      delivered24hCapped: false,
      failed24h: 0,
      failed24hCapped: false,
      unackedDrops: 0,
      drops: [],
      createdAt: "2026-12-20T00:00:00Z",
      updatedAt: "2026-12-25T00:00:00Z",
    };

    const submitted: WebhookBody[] = [];
    renderForm({
      webhook: existing,
      onSubmit: async (body) => {
        submitted.push(body);
      },
    });

    const filterInput = await screen.findByPlaceholderText(webhooksText.automationSearchPlaceholder);
    expect(filterInput.getAttribute("autocapitalize")).toBe("none");
    expect(filterInput.getAttribute("autocorrect")).toBe("off");
    expect(filterInput.getAttribute("spellcheck")).toBe("false");
    fireEvent.change(filterInput, { target: { value: "客户" } });
    const enterEvent = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    filterInput.dispatchEvent(enterEvent);
    expect(enterEvent.defaultPrevented).toBe(true);
    expect(submitted).toHaveLength(0);
  });

  it("Pack C: renders prototype webhook channel scope card with add-rule popover, inline label toggle, and >6 session chip collapse", async () => {
    const eightSessions = ["s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8"];
    const sessionNames = Object.fromEntries(eightSessions.map((id, i) => [`ch_dc:${id}`, `交付群 ${i + 1}`]));
    const existing: Webhook = {
      id: "wh_cards",
      name: "卡片测试",
      url: "https://cards.example.com/hook",
      secret: "whsec_abcdef1234567890",
      events: ["message.created"],
      scope: {
        channels: [{ channelID: "ch_dc", sessionIDs: eightSessions }],
      },
      sessionNames,
      status: "enabled",
      metadata: {},
      delivered24h: 0,
      delivered24hCapped: false,
      failed24h: 0,
      failed24hCapped: false,
      unackedDrops: 0,
      drops: [],
      createdAt: "2026-12-20T00:00:00Z",
      updatedAt: "2026-12-25T00:00:00Z",
    };

    const { container } = renderForm({ webhook: existing, onSubmit: async () => {} });
    const chSection = container.querySelector<HTMLElement>('[data-scope-section="channel"]')!;

    expect(await within(chSection).findByText("Discord · Alice")).toBeTruthy();
    expect(within(chSection).getByRole("button", { name: automationsText.selectSessions })).toBeTruthy();
    expect(within(chSection).getByText("交付群 1")).toBeTruthy();
    expect(within(chSection).getByText("交付群 6")).toBeTruthy();
    expect(within(chSection).queryByText("交付群 7")).toBeNull();
    fireEvent.click(within(chSection).getByRole("button", { name: "还有 2 个" }));
    expect(within(chSection).getByText("交付群 7")).toBeTruthy();

    fireEvent.click(within(chSection).getByRole("button", { name: webhooksText.labelsBtn }));
    const labelInput = await within(chSection).findByRole("textbox", { name: webhooksText.addLabelAria });
    expect(labelInput.getAttribute("autocapitalize")).toBe("none");
    expect(labelInput.getAttribute("autocorrect")).toBe("off");
    expect(labelInput.getAttribute("spellcheck")).toBe("false");
    expect(labelInput.getAttribute("autocomplete")).toBe("off");
    fireEvent.change(labelInput, { target: { value: "VIP" } });
    fireEvent.keyDown(labelInput, { key: "Enter" });
    expect(within(chSection).getByText(/VIP/)).toBeTruthy();

    fireEvent.click(within(chSection).getByRole("button", { name: webhooksText.addChannelRule }));
    const menu = await screen.findByRole("menu", { name: webhooksText.chooseChannelAria });
    const existingItem = within(menu).getByRole("menuitem", { name: /Discord · Alice/ }) as HTMLButtonElement;
    expect(existingItem.disabled).toBe(true);
    const slackItem = within(menu).getByRole("menuitem", { name: /Slack 工作区/ }) as HTMLButtonElement;
    expect(slackItem.disabled).toBe(false);
    fireEvent.click(slackItem);
    expect(await within(chSection).findByText("Slack 工作区")).toBeTruthy();
  });
});
