// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { client, type Webhook } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { webhooksText } from "@/locales/webhooks";
import { WebhookFormDrawer, type WebhookBody } from "./webhook-form";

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

function setupApiMocks() {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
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
    if (path === "/api/v1/channels/{channelID}/sessions") {
      return ok({ items: [{ id: "s1", name: "交付大群" }], pagination: {} });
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

function renderDrawer(props: { webhook?: Webhook; onSubmit: (body: WebhookBody) => Promise<unknown> }) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={query}>
      <WebhookFormDrawer open webhook={props.webhook} onClose={() => {}} onSubmit={props.onSubmit} />
    </QueryClientProvider>,
  );
}

describe("WebhookFormDrawer", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
    setupApiMocks();
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("shows domain scopes conditionally by patternDomains, rejects excluded patterns, and blocks empty specific scope", async () => {
    const submitted: WebhookBody[] = [];
    const { container } = renderDrawer({
      onSubmit: async (body) => {
        submitted.push(body);
      },
    });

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

    fireEvent.change(screen.getByLabelText(webhooksText.targetUrl), {
      target: { value: "https://hooks.example.com/v1" },
    });
    const autoSection = container.querySelector<HTMLElement>('[data-scope-section="automation"]')!;
    fireEvent.click(within(autoSection).getByRole("button", { name: webhooksText.specificBotsOrRules }));
    const createBtn = screen.getByRole("button", { name: webhooksText.createBtn }) as HTMLButtonElement;
    expect(createBtn.disabled).toBe(true);

    const botCheckbox = await within(autoSection).findByRole("checkbox", { name: "客户支持" });
    fireEvent.click(botCheckbox);
    expect(createBtn.disabled).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "移除 *.failed" }));
    expect(container.querySelector('[data-scope-section="automation"]')).toBeNull();

    fireEvent.click(createBtn);
    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0].scope).toEqual({});
  });

  it("Wave 2 M2: editing an existing mixed/automation webhook preserves scope.automations intact", async () => {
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
    const { container } = renderDrawer({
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

  it("Wave 3 F1 (M1): editing only name preserves multiple labeled channel rules on the same channel verbatim", async () => {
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
    renderDrawer({
      webhook: existing,
      onSubmit: async (body) => {
        submitted.push(body);
      },
    });

    expect(screen.getByText("#vip")).toBeTruthy();
    expect(screen.getByText("#staff")).toBeTruthy();

    fireEvent.change(screen.getByLabelText(webhooksText.nameLabel), {
      target: { value: "多标签规则 v2" },
    });
    fireEvent.click(screen.getByRole("button", { name: webhooksText.saveBtn }));

    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0].scope?.channels).toEqual([
      { channelID: "ch_dc", sessionIDs: ["sess_A"], labels: ["vip"] },
      { channelID: "ch_dc", sessionIDs: ["sess_B"], labels: ["staff"] },
    ]);
  });

  it("Wave 3 F2 (M2): paginates 101+ sessions & automations and unchecking overlapping bot+rule removes both cleanly", async () => {
    const all105Sessions = Array.from({ length: 105 }, (_, i) => ({
      id: `sess_${i + 1}`,
      name: `群聊 ${i + 1}`,
    }));
    const all105Autos = Array.from({ length: 105 }, (_, i) => ({
      id: `atm_${i + 1}`,
      name: `规则 ${i + 1}`,
      botID: "bot_1",
      trigger: "message",
      enabled: true,
    }));

    vi.spyOn(client, "GET").mockImplementation((async (
      path: string,
      opts?: { params?: { query?: { after?: string } } },
    ) => {
      if (path === "/api/v1/events/types") return ok({ items: BUILTIN_EVENT_TYPES });
      if (path === "/api/v1/channels") {
        return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord · Alice", online: true }], pagination: {} });
      }
      if (path === "/api/v1/channels/{channelID}/sessions") {
        if (!opts?.params?.query?.after) {
          return ok({
            items: all105Sessions.slice(0, 100),
            pagination: { has_more_after: true, after_cursor: "cur_100" },
          });
        }
        return ok({ items: all105Sessions.slice(100), pagination: { has_more_after: false } });
      }
      if (path === "/api/v1/bots") {
        return ok({ items: [{ id: "bot_1", name: "客户支持", enabled: true }] });
      }
      if (path === "/api/v1/automations") {
        if (!opts?.params?.query?.after) {
          return ok({
            items: all105Autos.slice(0, 100),
            pagination: { has_more_after: true, after_cursor: "auto_100" },
          });
        }
        return ok({ items: all105Autos.slice(100), pagination: { has_more_after: false } });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const existing: Webhook = {
      id: "wh_overlap",
      name: "分页与重叠测试",
      url: "https://paginate.example.com/hook",
      secret: "whsec_abcdef1234567890",
      events: ["message.created", "run.finished"],
      scope: {
        channels: [{ channelID: "ch_dc" }],
        automations: { botIDs: ["bot_1"], automationIDs: ["atm_1"] },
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
    const { container } = renderDrawer({
      webhook: existing,
      onSubmit: async (body) => {
        submitted.push(body);
      },
    });

    const chSection = container.querySelector<HTMLElement>('[data-scope-section="channel"]')!;
    expect(await within(chSection).findByRole("checkbox", { name: "群聊 105" })).toBeTruthy();
    fireEvent.click(within(chSection).getByRole("checkbox", { name: "群聊 1" }));

    const autoSection = container.querySelector<HTMLElement>('[data-scope-section="automation"]')!;
    expect(await within(autoSection).findByRole("checkbox", { name: /规则 105/ })).toBeTruthy();
    fireEvent.click(within(autoSection).getByTitle("规则 1"));

    fireEvent.click(screen.getByRole("button", { name: webhooksText.saveBtn }));
    await waitFor(() => expect(submitted).toHaveLength(1));

    const savedSessions = submitted[0].scope?.channels?.[0]?.sessionIDs ?? [];
    expect(savedSessions).toHaveLength(104);
    expect(savedSessions).not.toContain("sess_1");
    expect(savedSessions).toContain("sess_105");

    expect(submitted[0].scope?.automations?.botIDs).toBeUndefined();
    const savedAutos = submitted[0].scope?.automations?.automationIDs ?? [];
    expect(savedAutos).toHaveLength(104);
    expect(savedAutos).not.toContain("atm_1");
    expect(savedAutos).toContain("atm_105");
  });

  it("Wave 3 F11 (M15): tests unsaved URLs inline via POST /api/v1/webhooks/test and ignores stale results after URL edit", async () => {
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

    renderDrawer({ onSubmit: async () => {} });

    const urlInput = screen.getByLabelText(webhooksText.targetUrl);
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

  it("Wave 3 M1: removing the last #label clears labels while preserving the channel+session rule", async () => {
    const existing: Webhook = {
      id: "wh_rm_label",
      name: "标签清理测试",
      url: "https://labels.example.com/hook",
      secret: "whsec_abcdef1234567890",
      events: ["message.created"],
      scope: {
        channels: [
          { channelID: "ch_dc", sessionIDs: ["sess_A"], labels: ["vip"] },
          { channelID: "ch_dc", sessionIDs: ["sess_B"], labels: ["staff"] },
        ],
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
    renderDrawer({
      webhook: existing,
      onSubmit: async (body) => {
        submitted.push(body);
      },
    });

    fireEvent.click(screen.getByRole("button", { name: "移除 vip" }));
    expect(screen.queryByText("#vip")).toBeNull();
    expect(screen.getByText("#staff")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: webhooksText.saveBtn }));
    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0].scope?.channels).toEqual([
      { channelID: "ch_dc", sessionIDs: ["sess_A"] },
      { channelID: "ch_dc", sessionIDs: ["sess_B"], labels: ["staff"] },
    ]);
  });

  it("Wave 3 M2: blocks whole-channel/bot complement shrink when >20 pages truncate or X-Morning-Source is backup", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (
      path: string,
      opts?: { params?: { path?: { channelID?: string }; query?: { after?: string } } },
    ) => {
      if (path === "/api/v1/events/types") return ok({ items: BUILTIN_EVENT_TYPES });
      if (path === "/api/v1/channels") {
        return ok({
          items: [
            { id: "ch_trunc", type: "discord", name: "超大通道", online: true },
            { id: "ch_backup", type: "slack", name: "离线备份通道", online: false },
          ],
          pagination: {},
        });
      }
      if (path === "/api/v1/channels/{channelID}/sessions") {
        const chID = opts?.params?.path?.channelID;
        if (chID === "ch_backup") {
          return {
            data: {
              code: "ok",
              data: {
                items: [
                  { id: "sess_A", name: "备份群 A" },
                  { id: "sess_B", name: "备份群 B" },
                ],
                pagination: { has_more_after: false },
              },
            },
            response: new Response(null, { headers: { "X-Morning-Source": "backup" } }),
          };
        }
        const pageNum = opts?.params?.query?.after ? Number(opts.params.query.after) : 0;
        const start = pageNum * 100;
        const items = Array.from({ length: 100 }, (_, i) => ({
          id: `sess_${start + i + 1}`,
          name: `超大群 ${start + i + 1}`,
        }));
        return ok({
          items,
          pagination: { has_more_after: pageNum < 20, after_cursor: pageNum < 20 ? String(pageNum + 1) : undefined },
        });
      }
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
      events: ["message.created", "run.finished"],
      scope: {
        channels: [{ channelID: "ch_trunc" }, { channelID: "ch_backup" }],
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
    const { container } = renderDrawer({
      webhook: existing,
      onSubmit: async (body) => {
        submitted.push(body);
      },
    });

    await waitFor(() => {
      expect(container.querySelector('[data-scope-incomplete="ch_trunc"]')).not.toBeNull();
      expect(container.querySelector('[data-scope-incomplete="ch_backup"]')).not.toBeNull();
      expect(container.querySelector('[data-scope-incomplete="automations"]')).not.toBeNull();
    });

    const truncChild = screen.getByTitle("超大群 1") as HTMLButtonElement;
    const backupChild = screen.getByTitle("备份群 A") as HTMLButtonElement;
    const autoChild = screen.getByTitle("大规则 1") as HTMLButtonElement;
    expect(truncChild.disabled).toBe(true);
    expect(backupChild.disabled).toBe(true);
    expect(autoChild.disabled).toBe(true);

    fireEvent.click(truncChild);
    fireEvent.click(backupChild);
    fireEvent.click(autoChild);

    fireEvent.click(screen.getByRole("button", { name: webhooksText.saveBtn }));
    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0].scope).toEqual({
      channels: [{ channelID: "ch_trunc" }, { channelID: "ch_backup" }],
      automations: { botIDs: ["bot_big"] },
    });
  });
});
