import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { assistantChinese as assistantLabels, assistantEnglish } from "../src/locales/assistant";
import { workspaceChinese as workspaceLabels } from "../src/locales/workspace";
import { requestID } from "./request-id";

const key = process.env.E2E_ADMIN_KEY!;

async function api(request: APIRequestContext, route: string, data?: unknown, method = data === undefined ? "GET" : "POST") {
  const response = await request.fetch(route, {
    method,
    headers: { Authorization: `Bearer ${key}` },
    data,
  });
  const body = await response.json();
  expect(response.ok(), `${route}: ${response.status()} ${JSON.stringify(body)}`).toBeTruthy();
  expect(body.code).toBe("ok");
  return body.data;
}

async function login(page: Page) {
  const response = await page.request.post("/api/v1/login", { data: { key } });
  expect(response.ok()).toBe(true);
}

test.use({ timezoneId: "Asia/Shanghai" });

test("Orca-aligned 4-control Composer switches permissions, keeps combined Model+Reasoning popover open, and completes @ and / mentions without stealing focus", async ({ page }) => {
  await login(page);
  const providerID = "composer-check-provider";
  const skillID = "composer-weekly-summary";
  const docFolder = "/ComposerCheck";
  const docPath = `${docFolder}/Q4 Plan (v2).md`;
  const longModelID = "anthropic/claude-opus-4.5-enterprise-long-edition";
  const longModelName = "Claude Opus 4.5 Enterprise Long Custom Edition";
  const origSettings = await api(page.request, "/api/v1/settings");
  const origChatConfig = await api(page.request, "/api/v1/chat/config");

  try {
    await api(page.request, "/api/v1/modelproviders", {
      id: providerID,
      name: "Composer Check Provider",
      preset: "custom-responses",
      baseURL: "http://127.0.0.1:1/v1",
      apiKey: "sk-composer-synthetic",
      weight: 1,
      models: [
        {
          modelID: "anthropic/claude-opus-4.5",
          name: "Claude Opus 4.5",
          contextWindow: 200000,
          thinking: true,
          reasoningLevels: ["low", "medium", "high"],
          fast: false,
          inputModalities: ["text", "image", "file"],
          toolCalling: true,
        },
        {
          modelID: "openai/gpt-6-sol",
          name: "GPT-6 Sol",
          contextWindow: 200000,
          thinking: true,
          reasoningLevels: ["off", "minimal", "low", "medium", "high", "xhigh", "max"],
          fast: true,
          inputModalities: ["text", "image", "file"],
          toolCalling: true,
        },
        {
          modelID: "openai/gpt-5.4",
          name: "GPT-5.4",
          contextWindow: 200000,
          thinking: true,
          reasoningLevels: ["off", "low", "medium", "high", "xhigh", "max"],
          fast: false,
          inputModalities: ["text", "image"],
          toolCalling: true,
        },
        {
          modelID: longModelID,
          name: longModelName,
          contextWindow: 200000,
          thinking: true,
          reasoningLevels: ["low", "medium", "high"],
          fast: true,
          inputModalities: ["text", "image"],
          toolCalling: true,
        },
        {
          modelID: "openai/o3",
          name: "o3",
          contextWindow: 200000,
          thinking: true,
          reasoningLevels: ["low", "medium", "high"],
          fast: false,
          inputModalities: ["text", "image"],
          toolCalling: true,
        },
        {
          modelID: "openai/gpt-4.1",
          name: "GPT-4.1",
          contextWindow: 1000000,
          thinking: false,
          fast: true,
          inputModalities: ["text", "image"],
          toolCalling: true,
        },
        {
          modelID: "openai/gpt-4o",
          name: "GPT-4o",
          contextWindow: 128000,
          thinking: false,
          fast: false,
          inputModalities: ["text"],
          toolCalling: true,
        },
      ],
    }, "POST");
    await api(page.request, "/api/v1/settings", { defaultModelID: "anthropic/claude-opus-4.5" }, "PUT");
    await api(page.request, "/api/v1/chat/config", { modelID: "", reasoning: "", fastMode: false, permissionMode: "standard" }, "PUT");
    await api(page.request, "/api/v1/skills", {
      id: skillID,
      name: "周报汇总",
      description: "自动生成团队周报",
      content: "按项目汇总进展。",
    }, "POST");
    await api(page.request, "/api/v1/workspace/files", {
      requestID: requestID(),
      path: docPath,
      content: "# Q4 Plan\n",
      ifNoneMatch: "*",
    }, "PUT");

    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto("/assistant");

    const header = page.getByRole("region", { name: workspaceLabels.ShellPageHeader, exact: true });
    await expect(header.getByRole("button", { name: workspaceLabels.ShellPageActions, exact: true })).toHaveCount(0);

    const composer = page.locator("[data-assistant-composer]");
    const footer = composer.locator("[data-composer-footer]");
    const attachBtn = footer.getByRole("button", { name: workspaceLabels.AssistantAttach, exact: true });
    const permBtn = footer.locator("[data-composer-permission]");
    const modelBtn = footer.locator("[data-composer-model]");
    const sendBtn = footer.getByRole("button", { name: assistantLabels.send, exact: true });

    await expect(attachBtn).toBeVisible();
    await expect(permBtn).toBeVisible();
    await expect(modelBtn).toBeVisible();
    await expect(sendBtn).toBeVisible();

    await expect(footer.locator("button")).toHaveCount(4);
    await expect(composer.locator("[data-composer-reasoning]")).toHaveCount(0);
    await expect(composer.locator("[data-composer-skills]")).toHaveCount(0);
    await expect(composer.getByRole("button", { name: /引用|设置/ })).toHaveCount(0);

    await expect(modelBtn).toContainText("Claude Opus 4.5");
    await expect(modelBtn.locator('[data-vendor-icon="anthropic"]')).toHaveCount(1);
    await expect(modelBtn).not.toContainText("默认");

    await expect(permBtn).toHaveAttribute("data-value", "standard");
    await expect(permBtn.locator("svg.lucide-shield")).toHaveCount(1);
    await permBtn.hover();
    await expect(page.getByRole("tooltip")).toContainText(`${assistantLabels.permissionMode}: ${assistantLabels.permissionStandard}`);

    await permBtn.click();
    await expect(page.getByRole("menuitemradio", { name: new RegExp(assistantLabels.permissionReadOnly) })).toBeVisible();
    await expect(page.getByRole("menuitemradio", { name: new RegExp(assistantLabels.permissionStandard) })).toHaveAttribute("aria-checked", "true");
    await page.getByRole("menuitemradio", { name: new RegExp(assistantLabels.permissionFullAccess) }).click();
    await expect(permBtn).toHaveAttribute("data-value", "full_access");
    await expect(permBtn.locator("svg.lucide-shield-alert")).toHaveCount(1);
    await permBtn.hover();
    await expect(page.getByRole("tooltip")).toContainText(`${assistantLabels.permissionMode}: ${assistantLabels.permissionFullAccess}`);
    expect((await api(page.request, "/api/v1/chat/config")).permissionMode).toBe("full_access");

    await permBtn.click();
    await page.getByRole("menuitemradio", { name: new RegExp(assistantLabels.permissionReadOnly) }).click();
    await expect(permBtn).toHaveAttribute("data-value", "read_only");
    await expect(permBtn.locator("svg.lucide-eye")).toHaveCount(1);
    await permBtn.hover();
    await expect(page.getByRole("tooltip")).toContainText(`${assistantLabels.permissionMode}: ${assistantLabels.permissionReadOnly}`);

    await permBtn.click();
    await page.getByRole("menuitemradio", { name: new RegExp(assistantLabels.permissionStandard) }).click();
    await expect(permBtn).toHaveAttribute("data-value", "standard");
    await expect(permBtn.locator("svg.lucide-shield")).toHaveCount(1);
    await expect(page.locator("[data-sonner-toast]")).toHaveCount(0);

    await modelBtn.click();
    const modelSearch = page.getByPlaceholder("搜索 ID 或名称");
    await expect(modelSearch).toBeFocused();
    await expect(modelSearch.locator("xpath=ancestor::*[@data-align][1]")).toHaveAttribute("data-align", "end");
    const effortSlider = page.locator("[data-reasoning-slider]");
    await expect(effortSlider).toBeVisible();
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningAuto);
    await expect(page.getByRole("radiogroup", { name: assistantLabels.reasoningEffort })).toHaveCount(0);
    await expect(page.locator("[data-composer-fast-slot]")).toHaveCount(1);
    await expect(page.locator("[data-composer-fast-toggle]")).toHaveCount(0);

    await modelSearch.fill("gpt-4.1");
    const listbox = page.getByRole("listbox", { name: assistantLabels.model });
    await expect(listbox.getByRole("option")).toHaveCount(1);
    await modelSearch.press("Enter");

    await expect(listbox).toBeVisible();
    await expect(modelBtn).toContainText("GPT-4.1");
    await expect(page.getByRole("radiogroup", { name: assistantLabels.reasoningEffort })).toHaveCount(0);
    await expect(page.locator("[data-reasoning-heading]")).toHaveCount(0);
    await expect(effortSlider).toHaveAttribute("aria-disabled", "true");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningUnsupported);
    await expect(effortSlider).toHaveAttribute("title", assistantLabels.reasoningUnsupported);
    await expect(page.locator("[data-effort-label]")).toHaveText("—");
    await expect(page.locator("[data-effort-thumb]")).toHaveCount(0);
    await effortSlider.hover();
    await expect(page.getByRole("tooltip")).toContainText(assistantLabels.reasoningUnsupported);

    const fastChip = page.locator("[data-composer-fast-toggle]");
    await expect(fastChip).toBeVisible();
    await expect(fastChip).toBeEnabled();
    await expect(fastChip).toHaveAttribute("aria-pressed", "false");
    const gpt41SliderBox = await effortSlider.boundingBox();
    const gpt41FastBox = await fastChip.boundingBox();
    expect(gpt41SliderBox && gpt41FastBox).toBeTruthy();
    expect(Math.abs(gpt41SliderBox!.y + gpt41SliderBox!.height / 2 - (gpt41FastBox!.y + gpt41FastBox!.height / 2))).toBeLessThanOrEqual(4);

    await fastChip.click();
    await expect(fastChip).toHaveAttribute("aria-pressed", "true");
    await expect(modelBtn.locator("[data-composer-fast-indicator]")).toHaveCount(1);
    await fastChip.click();
    await expect(fastChip).toHaveAttribute("aria-pressed", "false");
    await expect(modelBtn.locator("[data-composer-fast-indicator]")).toHaveCount(0);

    await modelSearch.press("Escape");
    await expect(modelSearch).toHaveValue("");
    await expect(listbox).toBeVisible();

    await listbox.getByRole("option", { name: /GPT-6 Sol/ }).click();
    await expect(listbox).toBeVisible();
    await expect(modelBtn).toContainText("GPT-6 Sol");
    await expect(page.locator("[data-active-model-capabilities] [data-active-fast-capability]")).toHaveCount(1);
    await expect(effortSlider).toBeVisible();
    await expect(effortSlider).not.toHaveAttribute("aria-disabled", "true");
    await expect(page.locator("[data-effort-stop]")).toHaveCount(8);
    await expect(fastChip).toBeVisible();
    await expect(fastChip).toHaveAttribute("aria-pressed", "false");
    const gpt6SliderBox = await effortSlider.boundingBox();
    expect(gpt6SliderBox).toBeTruthy();

    await fastChip.click();
    await expect(fastChip).toHaveAttribute("aria-pressed", "true");
    await expect(modelBtn.locator("[data-composer-fast-indicator]")).toHaveCount(1);

    await effortSlider.click({ position: { x: Math.max(12, gpt6SliderBox!.width - 11), y: gpt6SliderBox!.height / 2 } });
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningMax);
    await expect(modelBtn).toContainText(`· ${assistantLabels.reasoningMax}`);
    await expect(page.locator("[data-sonner-toast]")).toHaveCount(0);

    await effortSlider.focus();
    await page.keyboard.press("Home");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningAuto);
    await page.keyboard.press("ArrowLeft");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningAuto);
    await page.keyboard.press("End");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningMax);
    await page.keyboard.press("ArrowLeft");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningXHigh);
    await page.keyboard.press("ArrowRight");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningMax);

    const sliderOverflow = await effortSlider.evaluate((el) => {
      const container = el.closest<HTMLElement>("[data-align]");
      return container ? container.scrollWidth - container.clientWidth : 0;
    });
    expect(sliderOverflow).toBeLessThanOrEqual(1);

    await listbox.getByRole("option", { name: /^o3/ }).click();
    await expect(modelBtn).toContainText("o3");
    await expect(page.locator("[data-effort-stop]")).toHaveCount(4);
    await expect(page.locator("[data-composer-fast-slot]")).toHaveCount(1);
    await expect(page.locator("[data-composer-fast-toggle]")).toHaveCount(0);
    await expect(modelBtn.locator("[data-composer-fast-indicator]")).toHaveCount(0);
    await expect(page.locator("[data-reasoning-fitted-hint]")).toHaveCount(0);
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningHigh);
    const o3SliderBox = await effortSlider.boundingBox();
    expect(o3SliderBox).toBeTruthy();
    expect(Math.abs(gpt6SliderBox!.width - o3SliderBox!.width)).toBeLessThan(2);
    expect(Math.abs(gpt6SliderBox!.width - gpt41SliderBox!.width)).toBeLessThan(2);
    expect(Math.abs(o3SliderBox!.width - gpt41SliderBox!.width)).toBeLessThan(2);
    expect(Math.abs(gpt6SliderBox!.x - o3SliderBox!.x)).toBeLessThan(2);
    expect(Math.abs(gpt6SliderBox!.x - gpt41SliderBox!.x)).toBeLessThan(2);

    await effortSlider.click({ position: { x: 11 + (o3SliderBox!.width - 22) / 3, y: o3SliderBox!.height / 2 } });
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningLow);
    await expect(modelBtn).toContainText(`· ${assistantLabels.reasoningLow}`);
    await expect(page.locator("[data-reasoning-fitted-hint]")).toHaveCount(0);
    await effortSlider.focus();
    await page.keyboard.press("ArrowRight");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningMedium);
    await page.keyboard.press("End");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningHigh);
    await page.keyboard.press("Home");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningAuto);
    await page.keyboard.press("ArrowLeft");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningAuto);

    await listbox.getByRole("option", { name: /^GPT-5\.4/ }).click();
    await expect(modelBtn).toContainText("GPT-5.4");
    await expect(page.locator("[data-effort-stop]")).toHaveCount(7);
    await expect(page.locator("[data-composer-fast-slot]")).toHaveCount(1);
    await expect(page.locator("[data-composer-fast-toggle]")).toHaveCount(0);
    const gpt54SliderBox = await effortSlider.boundingBox();
    expect(gpt54SliderBox).toBeTruthy();
    expect(Math.abs(gpt6SliderBox!.width - gpt54SliderBox!.width)).toBeLessThan(2);
    expect(Math.abs(gpt6SliderBox!.x - gpt54SliderBox!.x)).toBeLessThan(2);
    await effortSlider.focus();
    await page.keyboard.press("End");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningMax);
    await expect(modelBtn).toContainText(`· ${assistantLabels.reasoningMax}`);
    await page.keyboard.press("Home");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningAuto);
    await page.keyboard.press("ArrowLeft");
    await expect(effortSlider).toHaveAttribute("aria-valuetext", assistantLabels.reasoningAuto);

    await listbox.getByRole("option", { name: /GPT-6 Sol/ }).click();
    await expect(modelBtn).toContainText("GPT-6 Sol");
    await effortSlider.focus();
    await page.keyboard.press("End");
    await expect(modelBtn).toContainText(`· ${assistantLabels.reasoningMax}`);

    await page.evaluate(() => localStorage.setItem("morning-locale", "en"));
    try {
      await page.reload();
      const enModelBtn = page.locator("[data-assistant-composer] [data-composer-model]");
      await expect(enModelBtn).toContainText("GPT-6 Sol");
      await expect(enModelBtn).toContainText(`· ${assistantEnglish.reasoningMax}`);
      await enModelBtn.click();
      const enSlider = page.locator("[data-reasoning-slider]");
      await expect(enSlider).toBeVisible();
      await expect(page.getByRole("radiogroup", { name: assistantEnglish.reasoningEffort })).toHaveCount(0);
      await expect(page.locator("[data-effort-stop]")).toHaveCount(8);
      await expect(page.locator("[data-effort-label]")).toHaveText(assistantEnglish.reasoningMax);
      await expect(page.locator("[data-composer-fast-toggle]")).toHaveText(assistantEnglish.fastChip);
      await expect(page.locator("[data-composer-fast-toggle]")).toHaveAttribute("aria-pressed", "true");
      const enContainerOverflow = await enSlider.evaluate((el) => {
        const container = el.closest<HTMLElement>("[data-align]");
        return container ? container.scrollWidth - container.clientWidth : 0;
      });
      expect(enContainerOverflow).toBeLessThanOrEqual(1);

      await enSlider.focus();
      await page.keyboard.press("ArrowLeft");
      await expect(enSlider).toHaveAttribute("aria-valuetext", assistantEnglish.reasoningXHigh);
      await expect(enModelBtn).toContainText(`· ${assistantEnglish.reasoningXHigh}`);
      await page.keyboard.press("ArrowRight");
      await expect(enSlider).toHaveAttribute("aria-valuetext", assistantEnglish.reasoningMax);
      await expect(enModelBtn).toContainText(`· ${assistantEnglish.reasoningMax}`);
    } finally {
      await page.evaluate(() => localStorage.removeItem("morning-locale"));
      await page.reload();
    }
    await expect(modelBtn).toContainText("GPT-6 Sol");
    await expect(modelBtn).toContainText(`· ${assistantLabels.reasoningMax}`);
    await modelBtn.click();
    await expect(listbox).toBeVisible();

    await listbox.getByRole("option", { name: /跟随默认模型（Claude Opus 4\.5）/ }).click();
    await expect(listbox).toBeVisible();
    await expect(modelBtn).toContainText("Claude Opus 4.5");
    await expect(modelBtn).toContainText(`· ${assistantLabels.reasoningHigh}`);
    await expect(modelBtn.locator("[data-composer-fast-indicator]")).toHaveCount(0);
    await expect(page.locator("[data-composer-fast-toggle]")).toHaveCount(0);
    await expect(page.locator("[data-reasoning-fitted-hint]")).toHaveCount(0);

    const opusBox = (await effortSlider.boundingBox())!;
    await effortSlider.click({ position: { x: Math.max(12, opusBox.width - 11), y: opusBox.height / 2 } });
    await expect(modelBtn).toContainText(`· ${assistantLabels.reasoningHigh}`);
    await expect(page.locator("[data-reasoning-fitted-hint]")).toHaveCount(0);
    await expect(page.locator("[data-sonner-toast]")).toHaveCount(0);
    await modelSearch.fill("claude");
    await modelSearch.press("Escape");
    await expect(modelSearch).toHaveValue("");
    await expect(listbox).toBeVisible();
    await modelSearch.press("Escape");
    await expect(listbox).toBeHidden();

    const saved = await api(page.request, "/api/v1/chat/config");
    expect(saved.modelID).toBe("");
    expect(saved.reasoning).toBe("high");
    expect(saved.fastMode).toBe(true);
    expect(saved.permissionMode).toBe("standard");

    await api(page.request, "/api/v1/chat/config", { modelID: "openai/gpt-4o", reasoning: "", fastMode: false, permissionMode: "standard" }, "PUT");
    await page.goto("/assistant");
    await expect(modelBtn).toContainText("GPT-4o");
    const fileInput = composer.locator('input[type="file"]');
    await fileInput.setInputFiles({
      name: "clip.mp3",
      mimeType: "audio/mpeg",
      buffer: Buffer.from("ID3synthetic-audio"),
    });
    await expect(composer.locator("[data-attachment-warning]")).toHaveCount(1);
    await expect(composer.locator("[data-attachment-unread-banner]")).toContainText(assistantLabels.attachmentUnreadSummaryOne);
    await expect(sendBtn).toBeEnabled();
    await composer.getByRole("button", { name: assistantLabels.changeModel, exact: true }).click();
    await expect(page.getByRole("listbox", { name: assistantLabels.model })).toBeVisible();
    await page.keyboard.press("Escape");
    await api(page.request, "/api/v1/chat/config", { modelID: "", reasoning: "high", fastMode: true, permissionMode: "standard" }, "PUT");
    await page.goto("/assistant");

    const sessionA = (await api(page.request, "/api/v1/chat/sessions", {
      name: "Session A",
      modelID: "anthropic/claude-opus-4.5",
      reasoning: "high",
      fastMode: false,
    }, "POST")) as { id: string };
    const sessionB = (await api(page.request, "/api/v1/chat/sessions", {
      name: "Session B",
      modelID: "openai/gpt-6-sol",
      reasoning: "xhigh",
      fastMode: true,
    }, "POST")) as { id: string };
    try {
      await page.goto(`/assistant/${encodeURIComponent(sessionA.id)}`);
      await expect(modelBtn).toContainText("Claude Opus 4.5");
      await expect(modelBtn).toContainText(`· ${assistantLabels.reasoningHigh}`);
      await modelBtn.click();
      const sessionASlider = page.locator("[data-reasoning-slider]");
      await sessionASlider.focus();
      await page.keyboard.press("ArrowLeft");
      await expect(modelBtn).toContainText(`· ${assistantLabels.reasoningMedium}`);
      await expect(page.locator("[data-sonner-toast]")).toHaveCount(0);
      await expect.poll(async () => (await api(page.request, `/api/v1/chat/sessions/${encodeURIComponent(sessionA.id)}`)).reasoning).toBe("medium");
      expect((await api(page.request, `/api/v1/chat/sessions/${encodeURIComponent(sessionB.id)}`)).reasoning).toBe("xhigh");
      expect((await api(page.request, "/api/v1/chat/config")).reasoning).toBe("high");

      await page.goto(`/assistant/${encodeURIComponent(sessionB.id)}`);
      await expect(modelBtn).toContainText("GPT-6 Sol");
      await expect(modelBtn).toContainText(`· ${assistantLabels.reasoningXHigh}`);
      await expect(modelBtn.locator("[data-composer-fast-indicator]")).toHaveCount(1);
      await page.goto("/assistant");
    } finally {
      await api(page.request, `/api/v1/chat/sessions/${encodeURIComponent(sessionA.id)}`, undefined, "DELETE").catch(() => {});
      await api(page.request, `/api/v1/chat/sessions/${encodeURIComponent(sessionB.id)}`, undefined, "DELETE").catch(() => {});
    }

    const assertFourControlsContained = async (stateLabel: string) => {
      const f = page.locator("[data-assistant-composer] [data-composer-footer]");
      const controls = f.locator("button");
      await expect(controls, stateLabel).toHaveCount(4);
      const footerBox = await f.boundingBox();
      expect(footerBox, `${stateLabel}: footerBox`).toBeTruthy();
      const boxes = await Promise.all([0, 1, 2, 3].map((idx) => controls.nth(idx).boundingBox()));
      for (const [idx, box] of boxes.entries()) {
        expect(box, `${stateLabel}: control ${idx}`).toBeTruthy();
        expect(Math.abs(box!.y - boxes[0]!.y), `${stateLabel}: control ${idx} single-row`).toBeLessThanOrEqual(4);
        expect(box!.x, `${stateLabel}: control ${idx} left bound`).toBeGreaterThanOrEqual(footerBox!.x - 1);
        expect(box!.x + box!.width, `${stateLabel}: control ${idx} right bound`).toBeLessThanOrEqual(footerBox!.x + footerBox!.width + 1);
      }
    };

    await assertFourControlsContained("desktop-1280-idle");

    const aliceURI = "morning://channels/work/contacts/alice";
    const groupURI = "morning://channels/work/groups/design";
    let sentBodies: Array<{ contents?: Array<{ content?: string }> }> = [];
    await page.route("**/api/v1/directory**", async (route) => {
      const url = new URL(route.request().url());
      const kw = (url.searchParams.get("keyword") ?? "").toLowerCase();
      const all = [
        {
          identityURI: aliceURI,
          channelID: "work",
          channelType: "lark",
          kind: "contact",
          sourceID: "alice",
          name: "Alice Chen",
          remark: "产品设计",
          refCount: 3,
          orphaned: false,
        },
        {
          identityURI: groupURI,
          channelID: "work",
          channelType: "lark",
          kind: "group",
          sourceID: "design",
          name: "晨光设计组",
          summary: "设计评审",
          refCount: 5,
          orphaned: false,
        },
      ];
      const items = kw ? all.filter((item) => item.name.toLowerCase().includes(kw) || item.sourceID.includes(kw)) : all;
      return route.fulfill({ json: { code: "ok", data: { items, pagination: {}, coverage: { excludedChannels: [] } } } });
    });

    const editor = composer.locator("[data-composer-input]");
    await editor.click();
    await editor.pressSequentially("请 @");
    const mentionList = composer.locator('[data-composer-autocomplete="@"]');
    await expect(mentionList).toBeVisible();
    await expect(editor).toBeFocused();

    const aliceOption = mentionList.getByRole("option", { name: /Alice Chen/ });
    const groupOption = mentionList.getByRole("option", { name: /晨光设计组/ });
    await expect(aliceOption).toBeVisible();
    await expect(groupOption).toBeVisible();
    await expect(groupOption.locator("[data-group-badge]")).toHaveCount(1);

    await aliceOption.click();
    await expect(editor).toBeFocused();
    const contactPill = editor.locator('[data-mention-pill][data-mention-kind="contact"]');
    await expect(contactPill).toHaveCount(1);
    await expect(contactPill.locator("[data-mention-label]")).toHaveText("Alice Chen");
    await expect(contactPill.locator("[data-mention-avatar]")).toBeVisible();
    const contactAvatarBox = await contactPill.locator("[data-mention-avatar]").boundingBox();
    expect(contactAvatarBox && Math.abs(contactAvatarBox.width - 16) <= 1 && Math.abs(contactAvatarBox.height - 16) <= 1).toBe(true);
    expect(await editor.textContent()).not.toContain("morning://");

    await editor.pressSequentially("查看 @Q4");
    await expect(mentionList).toBeVisible();
    await mentionList.getByRole("option", { name: /Q4 Plan \(v2\)/ }).click();
    await expect(editor).toBeFocused();
    const docPill = editor.locator('[data-mention-pill][data-mention-kind="document"]');
    await expect(docPill).toHaveCount(1);
    await expect(docPill.locator("[data-mention-label]")).toHaveText("Q4 Plan v2");
    const docIconBox = await docPill.locator("svg").boundingBox();
    expect(docIconBox && Math.abs(docIconBox.width - 13) <= 0.5 && Math.abs(docIconBox.height - 13) <= 0.5).toBe(true);
    expect(await editor.textContent()).not.toContain("workspace://");

    await page.keyboard.press("Backspace");
    await page.keyboard.press("Backspace");
    await expect(docPill).toHaveCount(0);
    await page.keyboard.press(process.platform === "darwin" ? "Meta+z" : "Control+z");
    await expect(docPill).toHaveCount(1);

    await page.keyboard.press("End");
    await editor.pressSequentially(" /周报");
    const skillList = composer.locator('[data-composer-autocomplete="/"]');
    await expect(skillList).toBeVisible();
    await expect(editor).toBeFocused();
    await skillList.getByRole("option", { name: new RegExp(`周报汇总.*/${skillID}`) }).click();
    await expect(editor).toBeFocused();
    await expect(editor).toContainText(`/${skillID}`);

    await page.route("**/api/v1/chat/messages", async (route) => {
      if (route.request().method() === "POST") {
        sentBodies.push(route.request().postDataJSON() as { contents?: Array<{ content?: string }> });
        return route.fulfill({
          status: 200,
          headers: { "Content-Type": "text/event-stream" },
          body: `data: ${JSON.stringify({ type: "done" })}\n\n`,
        });
      }
      return route.fallback();
    });
    await page.keyboard.press("Enter");
    await expect.poll(() => sentBodies.length).toBe(1);
    const submittedText = sentBodies[0]?.contents?.[0]?.content ?? "";
    expect(submittedText).toContain(`@[Alice Chen](${aliceURI})`);
    expect(submittedText).toContain("@[Q4 Plan v2](workspace://ComposerCheck/Q4%20Plan%20%28v2%29.md)");
    expect(submittedText).toContain(`/${skillID}`);
    await page.unroute("**/api/v1/chat/messages");
    await page.unroute("**/api/v1/directory**");

    await api(page.request, "/api/v1/chat/config", { modelID: longModelID, reasoning: "high", fastMode: true, permissionMode: "standard" }, "PUT");
    await page.setViewportSize({ width: 420, height: 800 });
    await page.goto("/assistant");
    await expect(page.locator("[data-composer-model]")).toContainText(longModelName);
    await expect(page.locator("[data-composer-model]")).toContainText(`· ${assistantLabels.reasoningHigh}`);
    await expect(page.locator("[data-composer-model] [data-composer-fast-indicator]")).toHaveCount(1);
    await assertFourControlsContained("narrow-420-idle");

    await page.setViewportSize({ width: 360, height: 800 });
    await assertFourControlsContained("narrow-360-idle");

    await page.setViewportSize({ width: 320, height: 800 });
    await assertFourControlsContained("narrow-320-idle");

    await page.setViewportSize({ width: 420, height: 800 });
    const steerBodies: Array<{ contents?: Array<{ content?: string }> }> = [];
    let cancelPosts = 0;
    await page.route("**/api/v1/directory**", async (route) => {
      const url = new URL(route.request().url());
      const kw = (url.searchParams.get("keyword") ?? "").toLowerCase();
      const all = [
        {
          identityURI: groupURI,
          channelID: "work",
          channelType: "lark",
          kind: "group",
          sourceID: "design",
          name: "晨光设计组",
          summary: "设计评审",
          refCount: 5,
          orphaned: false,
        },
      ];
      const items = kw ? all.filter((item) => item.name.toLowerCase().includes(kw) || item.sourceID.includes(kw)) : all;
      return route.fulfill({ json: { code: "ok", data: { items, pagination: {}, coverage: { excludedChannels: [] } } } });
    });
    await page.route("**/api/v1/chat/sessions/composer-narrow-run**", async (route) => {
      const url = new URL(route.request().url());
      if (url.pathname === "/api/v1/chat/sessions/composer-narrow-run/cancel" && route.request().method() === "POST") {
        cancelPosts += 1;
        return route.fulfill({ json: { code: "ok", data: null } });
      }
      if (url.pathname === "/api/v1/chat/sessions/composer-narrow-run/messages") {
        return route.fulfill({ json: { code: "ok", data: { items: [], pagination: {} } } });
      }
      if (url.pathname === "/api/v1/chat/sessions/composer-narrow-run/questions") {
        return route.fulfill({ json: { code: "ok", data: { items: [] } } });
      }
      if (url.pathname === "/api/v1/chat/sessions/composer-narrow-run") {
        return route.fulfill({ json: { code: "ok", data: { id: "composer-narrow-run", name: "Narrow Run", running: true } } });
      }
      return route.fallback();
    });
    await page.route("**/api/v1/chat/messages", async (route) => {
      if (route.request().method() === "POST") {
        steerBodies.push(route.request().postDataJSON() as { contents?: Array<{ content?: string }> });
        return route.fulfill({ json: { code: "ok", data: { messages: [] } } });
      }
      return route.fallback();
    });
    try {
      await page.goto("/assistant/composer-narrow-run");
      const stopBtn = page.locator("[data-composer-footer]").getByRole("button", { name: assistantLabels.stopReply, exact: true });
      await expect(stopBtn).toBeVisible();
      await assertFourControlsContained("narrow-420-running");

      await page.setViewportSize({ width: 360, height: 800 });
      await assertFourControlsContained("narrow-360-running");
      await page.setViewportSize({ width: 420, height: 800 });

      const runningInput = page.locator("[data-assistant-composer] [data-composer-input]");
      await runningInput.click();
      await runningInput.pressSequentially("窄屏补充 @");
      const runMentionList = page.locator('[data-assistant-composer] [data-composer-autocomplete="@"]');
      await expect(runMentionList).toBeVisible();
      await runMentionList.getByRole("option", { name: /晨光设计组/ }).click();
      await runningInput.pressSequentially("和 @Q4");
      await expect(runMentionList).toBeVisible();
      await runMentionList.getByRole("option", { name: /Q4 Plan \(v2\)/ }).click();

      const steerBar = page.locator("[data-composer-steer-bar]");
      const shell = page.locator("[data-assistant-composer] [data-composer-shell]");
      await expect(steerBar).toBeVisible();
      const steerBox = await steerBar.boundingBox();
      const shellBox = await shell.boundingBox();
      expect(steerBox && shellBox && steerBox.y + steerBox.height <= shellBox.y + 1).toBe(true);
      await assertFourControlsContained("narrow-420-running-with-draft");

      await stopBtn.click();
      await expect.poll(() => cancelPosts).toBe(1);

      await runningInput.click();
      await page.keyboard.press("Enter");
      await expect.poll(() => steerBodies.length).toBe(1);
      expect(steerBodies[0]?.contents?.[0]?.content).toBe(
        `窄屏补充 @[晨光设计组](${groupURI}) 和 @[Q4 Plan v2](workspace://ComposerCheck/Q4%20Plan%20%28v2%29.md)`,
      );
    } finally {
      await page.unroute("**/api/v1/directory**");
      await page.unroute("**/api/v1/chat/sessions/composer-narrow-run**");
      await page.unroute("**/api/v1/chat/messages");
    }
  } finally {
    await api(page.request, "/api/v1/chat/config", {
      modelID: origChatConfig.modelID ?? "",
      reasoning: origChatConfig.reasoning ?? "",
      fastMode: origChatConfig.fastMode ?? false,
      permissionMode: origChatConfig.permissionMode ?? "standard",
    }, "PUT").catch(() => {});
    await api(page.request, "/api/v1/settings", { defaultModelID: origSettings.defaultModelID ?? "" }, "PUT").catch(() => {});
    await api(page.request, `/api/v1/modelproviders/${encodeURIComponent(providerID)}`, undefined, "DELETE").catch(() => {});
    await api(page.request, `/api/v1/skills/${encodeURIComponent(skillID)}`, undefined, "DELETE").catch(() => {});
    try {
      const folderRes = await page.request.get("/api/v1/workspace/files", {
        headers: { Authorization: `Bearer ${key}` },
        params: { path: docFolder },
      });
      if (folderRes.ok()) {
        const folderBody = (await folderRes.json()) as { data?: { node?: { id?: string } } };
        const folderID = folderBody.data?.node?.id;
        if (folderID) {
          const previewRes = await page.request.delete("/api/v1/workspace/files/subtree", {
            headers: { Authorization: `Bearer ${key}` },
            params: { nodeID: folderID, expectedPath: docFolder, preview: "true" },
          });
          if (previewRes.ok()) {
            const previewBody = (await previewRes.json()) as { data?: { etag?: string } };
            if (previewBody.data?.etag) {
              await page.request.delete("/api/v1/workspace/files/subtree", {
                headers: { Authorization: `Bearer ${key}`, "Idempotency-Key": requestID() },
                params: { nodeID: folderID, expectedPath: docFolder, ifMatch: previewBody.data.etag },
              });
            }
          }
        }
      }
    } catch {
      await Promise.resolve();
    }
  }
});
