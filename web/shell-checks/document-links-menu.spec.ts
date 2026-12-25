import { expect, test, type Page } from "@playwright/test";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { workspaceEnglish } from "../src/locales/workspace";
import { requestID } from "./request-id";

const key = process.env.E2E_ADMIN_KEY!;

async function createDocument(page: Page, path: string, content: string) {
  const response = await page.request.put("/api/v1/workspace/files", {
    data: { requestID: requestID(), path, content, ifNoneMatch: "*" },
  });
  const body = await response.json();
  expect(response.ok(), JSON.stringify(body)).toBe(true);
  expect(body.data.status).toBe("committed");
  return { id: body.data.items[0].nodeID as string, content };
}

test.beforeEach(async ({ page, baseURL }) => {
  await page.route("**/*", route => {
    const url = new URL(route.request().url());
    return url.origin === baseURL || url.hostname === "127.0.0.1" ? route.fallback() : route.abort();
  });
  expect((await page.request.post("/api/v1/login", { data: { key } })).ok()).toBe(true);
});

test("Cmd/Ctrl-click opens external links in a new page and keeps app links in-app", async ({ page, context, baseURL }) => {
  const externalServer = createServer((_req, res) => {
    res.writeHead(200, { "Content-Type": "text/plain" });
    res.end("loopback external target");
  });
  await new Promise<void>(resolve => externalServer.listen(0, "127.0.0.1", resolve));
  const { port } = externalServer.address() as AddressInfo;
  const externalURL = `http://127.0.0.1:${port}/health?check=1046`;
  try {
    const targetDoc = await createDocument(page, "/Link target.md", "Target body\n");
    const appURL = `${baseURL}/workspace?nodeID=${targetDoc.id}`;
    const doc = await createDocument(page, "/Link host.md", `[External loopback](${externalURL}) and [App route](${appURL})\n`);
    await page.goto(`/workspace?nodeID=${doc.id}`);
    const editor = page.locator(".ProseMirror");
    await expect(editor).toBeVisible();

    const extLink = editor.getByRole("link", { name: "External loopback" });
    const appLink = editor.getByRole("link", { name: "App route" });
    let unexpectedPopup = false;
    const onUnexpected = () => { unexpectedPopup = true; };
    context.on("page", onUnexpected);
    await extLink.click();
    await page.waitForTimeout(150);
    context.off("page", onUnexpected);
    expect(unexpectedPopup).toBe(false);
    expect(page.url()).toContain(`nodeID=${doc.id}`);

    const modifier = process.platform === "darwin" ? "Meta" : "Control";
    const [popup] = await Promise.all([
      context.waitForEvent("page"),
      extLink.click({ modifiers: [modifier] }),
    ]);
    await popup.waitForLoadState("domcontentloaded");
    expect(popup.url()).toBe(externalURL);
    await popup.close();
    expect(page.url()).toContain(`nodeID=${doc.id}`);

    await appLink.click({ modifiers: [modifier] });
    await expect(page).toHaveURL(new RegExp(`nodeID=${targetDoc.id}`));
    await expect(editor).toContainText("Target body");
  } finally {
    await new Promise<void>(resolve => externalServer.close(() => resolve()));
  }
});

test("document header actions menu stays bounded and anchored under its trigger", async ({ page }) => {
  const doc = await createDocument(page, "/Menu bounds.md", "# Section\n\nBody copy for bounds testing.\n");
  await page.goto("/workspace");
  await page.evaluate(() => localStorage.setItem("morning-locale", "en"));
  await page.goto(`/workspace?nodeID=${doc.id}`);
  await expect(page.locator(".ProseMirror")).toBeVisible();

  for (const [width, height] of [[1440, 900], [1024, 768]] as const) {
    await page.setViewportSize({ width, height });
    const trigger = page.getByRole("button", { name: workspaceEnglish.ShellPageActions, exact: true });
    const triggerBox = await trigger.boundingBox();
    expect(triggerBox).not.toBeNull();
    await trigger.click();

    const menu = page.getByRole("menu");
    await expect(menu).toBeVisible();
    const metrics = await page.evaluate(async () => {
      const m = document.querySelector<HTMLElement>('[role="menu"]')!;
      await Promise.all(m.getAnimations().map(animation => animation.finished.catch(() => {})));
      const cs = getComputedStyle(m);
      return {
        rect: m.getBoundingClientRect().toJSON(),
        opacity: cs.opacity,
        overflow: cs.overflow,
      };
    });
    expect(metrics.opacity).toBe("1");
    expect(metrics.overflow).toBe("hidden");
    expect(metrics.rect.width).toBeGreaterThanOrEqual(200);
    expect(metrics.rect.width).toBeLessThanOrEqual(240);
    expect(metrics.rect.left).toBeGreaterThanOrEqual(0);
    expect(metrics.rect.right).toBeLessThanOrEqual(width);
    expect(metrics.rect.top).toBeGreaterThanOrEqual(triggerBox!.y + triggerBox!.height - 1);
    expect(metrics.rect.bottom).toBeLessThanOrEqual(height);
    expect(Math.abs(metrics.rect.right - (triggerBox!.x + triggerBox!.width))).toBeLessThanOrEqual(2);

    await page.keyboard.press("Escape");
    await expect(menu).toBeHidden();
  }
});

test("dropdown menus play enter and exit motion under normal motion and none under prefers-reduced-motion", async ({ page }) => {
  const doc = await createDocument(page, "/Menu motion.md", "# Motion check\n\nBody copy.\n");
  await page.goto("/workspace");
  await page.evaluate(() => localStorage.setItem("morning-locale", "en"));
  await page.goto(`/workspace?nodeID=${doc.id}`);
  await expect(page.locator(".ProseMirror")).toBeVisible();

  const triggers = [
    page.getByRole("button", { name: workspaceEnglish.ShellPageActions, exact: true }),
    page.getByRole("button", { name: workspaceEnglish.ShellMore, exact: true }).first(),
  ];

  await page.emulateMedia({ reducedMotion: "no-preference" });
  for (const trigger of triggers) {
    await trigger.click();
    const menu = page.getByRole("menu");
    await expect(menu).toBeVisible();
    const openMotion = await page.evaluate(() => {
      const m = document.querySelector<HTMLElement>('[role="menu"]')!;
      const cs = getComputedStyle(m);
      const probe = document.createElement("div");
      probe.style.position = "absolute";
      probe.style.top = cs.getPropertyValue("--tw-enter-translate-y");
      m.appendChild(probe);
      const enterTranslateY = getComputedStyle(probe).top;
      probe.remove();
      (window as Window & { __menuExit?: { name: string; duration: string } }).__menuExit = undefined;
      const observer = new MutationObserver(() => {
        if (m.dataset.state === "closed") {
          const closed = getComputedStyle(m);
          (window as Window & { __menuExit?: { name: string; duration: string } }).__menuExit = {
            name: closed.animationName,
            duration: closed.animationDuration,
          };
          observer.disconnect();
        }
      });
      observer.observe(m, { attributes: true, attributeFilter: ["data-state"] });
      return {
        side: m.dataset.side,
        overflow: cs.overflow,
        animationName: cs.animationName,
        animationDuration: cs.animationDuration,
        enterOpacity: cs.getPropertyValue("--tw-enter-opacity").trim(),
        enterTranslateY,
      };
    });
    expect(openMotion.overflow).toBe("hidden");
    expect(openMotion.animationName).toBe("enter");
    expect(openMotion.animationDuration).toBe("0.16s");
    expect(openMotion.enterOpacity).toBe("0");
    expect(openMotion.enterTranslateY).toBe(openMotion.side === "top" ? "4px" : "-4px");

    await page.keyboard.press("Escape");
    await expect(menu).toBeHidden();
    const exitMotion = await page.evaluate(() => (window as Window & { __menuExit?: { name: string; duration: string } }).__menuExit);
    expect(exitMotion).toEqual({ name: "exit", duration: "0.16s" });
  }

  await page.emulateMedia({ reducedMotion: "reduce" });
  for (const trigger of triggers) {
    await trigger.click();
    const menu = page.getByRole("menu");
    await expect(menu).toBeVisible();
    const reduced = await page.evaluate(() => {
      const m = document.querySelector<HTMLElement>('[role="menu"]')!;
      const cs = getComputedStyle(m);
      return {
        overflow: cs.overflow,
        animationName: cs.animationName,
        cssAnimations: m.getAnimations().filter(animation => animation instanceof CSSAnimation).length,
        opacity: cs.opacity,
      };
    });
    expect(reduced.overflow).toBe("hidden");
    expect(reduced.animationName).toBe("none");
    expect(reduced.cssAnimations).toBe(0);
    expect(reduced.opacity).toBe("1");

    await page.keyboard.press("Escape");
    await expect(menu).toBeHidden();
  }
});
