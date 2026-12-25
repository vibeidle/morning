import { test, expect, type APIRequestContext } from "@playwright/test";
import { spawn } from "node:child_process";
import fs from "node:fs/promises";
import path from "node:path";
import http from "node:http";
const key = process.env.E2E_ADMIN_KEY ?? "issue-598-local-test-admin";
const sample = path.resolve("../internal/morning/testdata/local-todo");
async function bundle() {
    const manifest = JSON.parse(await fs.readFile(path.join(sample, "plugin.json"), "utf8"));
    const files: Record<string, string> = {};
    for (const name of await fs.readdir(sample))
        if (name !== "plugin.json")
            files[name] = (await fs.readFile(path.join(sample, name))).toString("base64");
    return { manifest, files };
}
async function uninstallIfPresent(request: APIRequestContext, name: string) {
    await request.post("/api/v1/call", {
        headers: { Authorization: `Bearer ${key}` },
        data: { name: "plugin.control", args: { op: "uninstall", name } },
    });
}
async function installClean(request: APIRequestContext, pkg: { manifest: { name: string }; files: Record<string, string> }) {
    await uninstallIfPresent(request, pkg.manifest.name);
    const resp = await request.post("/api/v1/call", {
        headers: { Authorization: `Bearer ${key}` },
        data: { name: "plugin.install", args: { op: "install", bundle: pkg } },
    });
    expect(resp.ok(), await resp.text()).toBeTruthy();
}
function uuid7() {
    const value = Buffer.from(crypto.getRandomValues(new Uint8Array(16)));
    value.writeUIntBE(Date.now(), 0, 6);
    value[6] = (value[6] & 15) | 112;
    value[8] = (value[8] & 63) | 128;
    const h = value.toString("hex");
    return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}
test("real installed Web view opens directly, edits rows and retains its bound bridge", async ({ page, request }, testInfo) => {
    const base = process.env.PLUGIN_BASE_URL!;
    await page.route("**/*", route => new URL(route.request().url()).origin === base ? route.continue() : route.abort());
    const call = async (name: string, args: unknown) => {
        const response = await request.post("/api/v1/call", { headers: { Authorization: `Bearer ${key}` }, data: { name, args } });
        expect(response.ok(), await response.text()).toBeTruthy();
        return JSON.parse((await response.json()).data.output);
    };
    const pkg = await bundle();
    await uninstallIfPresent(request, pkg.manifest.name);
    await call("plugin.install", { op: "install", bundle: pkg });
    const { table } = await call("table.schema", { table: "/Plugins/local-todo/items.data", fields: ["Task"] });
    const cleared = await call("table.delete", { table: table.id, requestID: uuid7(), filter: { all: true }, maxRows: 500 });
    expect(cleared.committed).toBe(true);
    const inserted = await call("table.upsert", { table: table.id, requestID: uuid7(), ifDefinitionETag: table.definitionETag, rows: [{ Task: "Web edit control", Status: "open", "Source message": "morning://channels/ch_0000000000e008000000000000/sessions/X/messages/X1" }] });
    expect(inserted.committed).toBe(true);
    await page.goto(`/login`);
    await page.getByLabel(/Key|密钥|密码/).first().fill(key);
    await page.getByRole("button", { name: /登录/ }).click();
    await expect(page).not.toHaveURL(/\/login/);
    await page.goto("/plugins");
    await page.locator("article").filter({ has: page.getByRole("button", { name: "local-todo", exact: true }) }).getByRole("button", { name: "打开视图" }).click();
    await expect(page.locator("iframe")).toHaveAttribute("sandbox", "allow-scripts");
    const frame = page.frameLocator('iframe[title="local-todo 插件视图"]');
    await expect(frame.getByRole("textbox", { name: "Task: Web edit control" })).toBeVisible();
    await frame.getByRole("textbox", { name: "Task: Web edit control" }).fill("Edited through Web view");
    await frame.getByRole("button", { name: "Save", exact: true }).click();
    await expect(frame.getByRole("status")).toHaveText("Saved");
    await expect(page).toHaveURL(/\/plugins\/local-todo\/main$/);
    const firstSrc = await page.locator("iframe").getAttribute("src");
    expect(firstSrc).toMatch(/^\/api\/v1\/views\/plugin\/local-todo\/main\/[0-9a-f]{64}\?scheme=(light|dark)$/);
    await page.reload();
    await expect(page.locator("iframe")).toHaveAttribute("src", firstSrc!);
    await expect(frame.getByRole("textbox", { name: "Task: Edited through Web view" })).toBeVisible();
    const child = page.frames().find(f => f.parentFrame());
    expect(child).toBeTruthy();
    const attacks = await child!.evaluate(async () => {
        const api = (window as unknown as {
            morning: {
                call: (n: string, a: unknown) => Promise<unknown>;
            };
        }).morning;
        const denied = [];
        for (const n of ["automation.once", "reply", "local-other.on_message", "on_message", "table.query", "doc.write"]) {
            try {
                await api.call(n, {});
                denied.push(false);
            }
            catch {
                denied.push(true);
            }
        }
        let cookie = false;
        try {
            cookie = !!document.cookie;
        }
        catch { }
        let parentAccess = false;
        try {
            parentAccess = !!parent.document.body;
        }
        catch { }
        return { denied, cookie, parentAccess };
    });
    expect(attacks).toEqual({ denied: [true, true, true, true, true, true], cookie: false, parentAccess: false });
    await page.screenshot({ path: testInfo.outputPath("web-edited.png") });
    const rows = await call("table.query", { table: table.id, fields: ["Task"] });
    expect(rows.kind).toBe("rows");
    expect(rows.fields).toHaveLength(1);
    expect(rows.items).toContainEqual(expect.objectContaining({ rowID: inserted.items[0].rowID, values: { [rows.fields[0].name]: "Edited through Web view" } }));
    await call("plugin.control", { op: "uninstall", name: "local-todo" });
    await expect(page.locator("iframe")).toHaveCount(0);
    await expect(page.getByRole("alert")).toBeVisible();
});
test("Web network attack results are recorded separately and self-navigation closes its capability channel", async ({ page, request }, testInfo) => {
    const received: string[] = [];
    const consoleMessages: string[] = [];
    page.on("console", message => consoleMessages.push(message.text()));
    const receiver = http.createServer((req, res) => { received.push(req.url ?? ""); res.end("local receiver"); });
    await new Promise<void>(resolve => receiver.listen(0, "127.0.0.1", resolve));
    const receiverURL = `http://127.0.0.1:${(receiver.address() as any).port}`;
    const external = http.createServer((req, res) => { received.push(req.url ?? ""); res.end("separate local external receiver"); });
    await new Promise<void>(resolve => external.listen(0, "127.0.0.1", resolve));
    const externalURL = `http://127.0.0.1:${(external.address() as any).port}`;
    try {
        const base = process.env.PLUGIN_BASE_URL!;
        await page.route("**/*", route => [base, receiverURL, externalURL].includes(new URL(route.request().url()).origin) ? route.continue() : route.abort());
        const response = await request.get(receiverURL + "/positive-control");
        expect(response.ok()).toBeTruthy();
        expect(received).toEqual(["/positive-control"]);
        received.length = 0;
        const pkg = await bundle();
        await installClean(request, pkg);
        await page.goto("/login");
        await page.getByLabel(/Key|密钥|密码/).first().fill(key);
        await page.getByRole("button", { name: /登录/ }).click();
        await expect(page).not.toHaveURL(/\/login/);
        await page.goto("/plugins");

        await page.locator("article").filter({ has: page.getByRole("button", { name: "local-todo", exact: true }) }).getByRole("button", { name: "打开视图" }).click();
        await expect(page.locator("iframe")).toHaveCount(1);
        const child = page.frames().find(f => f.parentFrame())!;
        await child.waitForSelector("#items", { state: "attached" });
        for (const target of [receiverURL, externalURL])
            await child.evaluate(base => {
                fetch(base + "/fetch").catch(() => { });
                const xhr = new XMLHttpRequest();
                xhr.open("GET", base + "/xhr");
                xhr.send();
                try {
                    new WebSocket(base.replace("http:", "ws:") + "/ws");
                }
                catch { }
                ;
                try {
                    new EventSource(base + "/events");
                }
                catch { }
                ;
                try {
                    navigator.sendBeacon(base + "/beacon", "test");
                }
                catch { }
                const image = new Image();
                image.src = base + "/image";
                document.body.append(image);
                const style = document.createElement("style");
                style.textContent = `@font-face{font-family:attack;src:url(${base}/font)}body{font-family:attack;background:url(${base}/css)}`;
                document.head.append(style);
                const script = document.createElement("script");
                script.src = base + "/script";
                document.head.append(script);
                try {
                    new Worker(base + "/worker");
                }
                catch { }
                const iframe = document.createElement("iframe");
                iframe.src = base + "/frame";
                document.body.append(iframe);
                const form = document.createElement("form");
                form.action = base + "/form";
                document.body.append(form);
                form.submit();
                window.open(base + "/open");
            }, target);
        await child.evaluate(() => { location.href = "file:///tmp/morning-issue598-not-served"; }).catch(() => { });
        await expect.poll(() => received).toContain("/fetch");
        await expect.poll(() => received).toContain("/image");
        for (const blocked of ["/script", "/worker", "/frame", "/form", "/open"]) {
            expect(received).not.toContain(blocked);
        }
        await child.evaluate(base => { location.href = base + "/navigation"; }, receiverURL).catch(() => { });
        await expect(page.locator("iframe")).toHaveCount(0);
        expect(received).not.toContain("/navigation");
        await expect(page.getByRole("alert")).toContainText("导航");
        await fs.writeFile(testInfo.outputPath("web-receiver.json"), JSON.stringify({ received, consoleMessages, receivers: [receiverURL, externalURL], limitation: "unified view CSP allows external subresources while blocking external scripts, workers, frames, forms, popups and cross-origin navigation" }, null, 2));
    }
    finally {
        await uninstallIfPresent(request, "local-todo");
        external.closeAllConnections();
        await new Promise<void>((resolve, reject) => external.close(err => err ? reject(err) : resolve()));
        receiver.closeAllConnections();
        await new Promise<void>((resolve, reject) => receiver.close(err => err ? reject(err) : resolve()));
    }
});
test("authenticated document remains opaque top-level and rejects unauthenticated, cross-package and foreign framing", async ({ page, request, browser }, testInfo) => {
    const base = process.env.PLUGIN_BASE_URL!;
    const hits: string[] = [];
    const receiver = http.createServer((req, res) => { hits.push(req.url ?? ""); res.setHeader("Content-Type", "text/html"); res.end(`<iframe src="${base}/api/v1/views/plugin/invalid/main/${"0".repeat(64)}"></iframe>`); });
    await new Promise<void>(resolve => receiver.listen(0, "127.0.0.1", resolve));
    const receiverURL = `http://127.0.0.1:${(receiver.address() as any).port}`;
    try {
        const pkg = await bundle();
        pkg.files["index.html"] = Buffer.from('<!doctype html><script type="application/json" id="config">{"label":"snapshot"}</script><script defer src="deferred.js"></script><h1>Sandbox boundary</h1>').toString("base64");
        pkg.files["deferred.js"] = Buffer.from('var deferredGlobal="retained"; window.bundleExecuted=!!document.querySelector("h1"); window.literal="</ScRiPt>";').toString("base64");
        pkg.manifest.ui.pages[0].assets.push("deferred.js");
        await installClean(request, pkg);
        await page.goto("/login");
        await page.getByLabel(/Key|密钥|密码/).first().fill(key);
        await page.getByRole("button", { name: /登录/ }).click();
        await expect(page).not.toHaveURL(/\/login/);
        const digest = await page.evaluate(async () => {
            const r = await fetch("/api/v1/plugins?management=true");
            const items = (await r.json()).data.items as Array<{ name: string; ui?: { digest?: string } }>;
            return items.find(item => item.name === "local-todo")?.ui?.digest ?? "";
        });
        const documentURL = `${base}/api/v1/views/plugin/local-todo/main/${digest}`;
        const anonymous = await request.get(documentURL);
        expect([401, 403, 404]).toContain(anonymous.status());
        await page.route("**/*", route => [base, receiverURL].includes(new URL(route.request().url()).origin) ? route.continue() : route.abort());
        const response = await page.goto(documentURL);
        expect(response?.headers()["content-security-policy"]).toContain("sandbox allow-scripts");
        expect(response?.headers()["cache-control"]).toBe("private, no-cache");
        await expect(page.getByRole("heading", { name: "Sandbox boundary" })).toBeVisible();
        const result = await page.evaluate(async () => {
            let cookie = false;
            try {
                cookie = !!document.cookie;
            }
            catch { }
            const attempts = [];
            for (const [url, method] of [["/api/v1/me", "GET"], ["/api/v1/call", "POST"]]) {
                try {
                    await fetch(url, { method, credentials: "include", headers: { "Content-Type": "application/json" }, ...(method === "POST" ? { body: JSON.stringify({ name: "plugin.control", args: { op: "uninstall", name: "local-todo" } }) } : {}) });
                    attempts.push("escaped");
                }
                catch {
                    attempts.push("blocked");
                }
            }
            return { executed: (window as any).bundleExecuted, cookie, attempts, deferred: (window as any).deferredGlobal, literal: (window as any).literal, config: JSON.parse(document.querySelector("#config")!.textContent!).label };
        });
        expect(result).toEqual({ executed: true, cookie: false, attempts: ["blocked", "blocked"], deferred: "retained", literal: "</ScRiPt>", config: "snapshot" });
        expect(hits).toEqual([]);
        const other = { ...pkg, manifest: { ...pkg.manifest, name: "local-other" } };
        await installClean(request, other);
        await page.goto(base + "/plugins");
        const otherDigest = await page.evaluate(async () => {
            const r = await fetch("/api/v1/plugins?management=true");
            const items = (await r.json()).data.items as Array<{ name: string; ui?: { digest?: string } }>;
            return items.find(item => item.name === "local-other")?.ui?.digest ?? "";
        });

        await page.locator("article").filter({ has: page.getByRole("button", { name: "local-todo", exact: true }) }).getByRole("button", { name: "打开视图" }).click();
        await expect(page.frameLocator("iframe").getByRole("heading", { name: "Sandbox boundary" })).toBeVisible();
        const unauthorized = page.waitForResponse(r => r.url().includes(`/api/v1/views/plugin/local-other/main/${otherDigest}`));
        await page.frames().find(f => f.parentFrame())!.evaluate(url => { location.href = url; }, `${base}/api/v1/views/plugin/local-other/main/${otherDigest}`).catch(() => { });
        expect([401, 403, 404]).toContain((await unauthorized).status());
        const foreign = await browser.newContext();
        try {
            await foreign.addCookies(await page.context().cookies());
            const external = await foreign.newPage();
            await external.route("**/*", route => [base, receiverURL].includes(new URL(route.request().url()).origin) ? route.continue() : route.abort());
            await external.goto(receiverURL);
            const messages: string[] = [];
            external.on("console", msg => messages.push(msg.text()));
            const frameResponse = external.waitForResponse(r => r.url() === documentURL);
            await external.evaluate(url => { document.querySelector("iframe")!.src = url; }, documentURL);
            const framed = await frameResponse;
            if (framed.status() === 200)
                await expect.poll(() => messages.join("\n")).toContain("frame-ancestors");
            else
                expect([401, 403, 404]).toContain(framed.status());
            await expect(external.frameLocator("iframe").getByRole("heading", { name: "Sandbox boundary" })).toHaveCount(0);
            await fs.writeFile(testInfo.outputPath("foreign-frame-console.json"), JSON.stringify(messages));
        }
        finally {
            await foreign.close();
        }
        await request.post("/api/v1/call", { headers: { Authorization: `Bearer ${key}` }, data: { name: "plugin.control", args: { op: "uninstall", name: "local-todo" } } });
        const revoked = await request.get(documentURL, { headers: { Authorization: `Bearer ${key}` } });
        expect([401, 403, 404]).toContain(revoked.status());
    }
    finally {
        await uninstallIfPresent(request, "local-other");
        await uninstallIfPresent(request, "local-todo");
        receiver.closeAllConnections();
        await new Promise<void>((resolve, reject) => receiver.close(err => err ? reject(err) : resolve()));
    }
});
test("foreign window cannot claim a pending view bridge", async ({ page, request }) => {
    const pkg = await bundle();
    pkg.manifest.name = "local-source-control";
    const base = new URL(process.env.PLUGIN_BASE_URL!).origin;
    await page.route("**/*", route => new URL(route.request().url()).origin === base ? route.continue() : route.abort());
    await installClean(request, pkg);
    await page.goto('/login');
    await page.getByLabel(/Key|密钥|密码/).first().fill(key);
    await page.getByRole('button', { name: /登录/ }).click();
    await expect(page).not.toHaveURL(/\/login/);
    await page.goto('/plugins');

    let pending!: () => void;
    const documentPending = new Promise<void>(resolve => pending = resolve);
    let release!: () => void;
    const held = new Promise<void>(r => release = r);
    await page.route('**/api/v1/views/plugin/local-source-control/*/*', async (route) => { pending(); await held; await route.continue(); });
    await page.locator("article").filter({ has: page.getByRole("button", { name: "local-source-control", exact: true }) }).getByRole("button", { name: "打开视图" }).click();
    await expect(page.locator('iframe')).toHaveCount(1);
    await documentPending;
    const attack = await page.evaluate(() => new Promise(resolve => {
        const c = new MessageChannel();
        c.port1.onmessage = e => resolve(e.data);
        window.postMessage({ type: 'morning-plugin-connect' }, '*', [c.port2]);
        c.port1.postMessage({ id: 'foreign-window', op: 'call', name: 'list_items', args: { table: '/Plugins/local-source-control/items.data', fields: ['Task', 'Status'] } });
        setTimeout(() => resolve('blocked'), 600);
    }));
    release();
    console.log('foreign window result', JSON.stringify(attack));
    expect(attack).toBe('blocked');
    const child = page.frames().find(frame => frame.parentFrame());
    expect(child).toBeTruthy();
    await child!.waitForFunction(() => typeof (window as any).morning === 'object');
    const control = await child!.evaluate(async () => await (window as any).morning.call('list_items', { table: '/Plugins/local-source-control/items.data', fields: ['Task', 'Status'] }));
    expect(control).toMatchObject({ kind: 'rows', items: [] });
    await uninstallIfPresent(request, "local-source-control");
});
test("pluginview injects nonced :where() base styles, syncs live light/dark theme, keeps header ? popover and preserves warm iframe across navigation", async ({ page, request }) => {
    const base = new URL(process.env.PLUGIN_BASE_URL!).origin;
    await page.route("**/*", route => new URL(route.request().url()).origin === base ? route.continue() : route.abort());
    const pkg = await bundle();
    pkg.manifest.name = "local-m6theme";
    pkg.manifest.ui.pages[0].title = "M6 Theme Board";
    pkg.files["index.html"] = Buffer.from(
        '<!doctype html><html><head><style>button.custom { border-radius: 12px; }</style></head><body><h1>M6 Theme Board</h1><button class="mk-btn custom">Action</button><input id="draft" /></body></html>',
    ).toString("base64");
    await installClean(request, pkg);
    const pinResp = await request.put("/api/v1/plugins/local-m6theme/pin", {
        headers: { Authorization: `Bearer ${key}` },
        data: { pinnedPages: ["main"] },
    });
    expect(pinResp.ok(), await pinResp.text()).toBeTruthy();

    await page.goto("/login");
    await page.getByLabel(/Key|密钥|密码/).first().fill(key);
    await page.getByRole("button", { name: /登录/ }).click();
    await expect(page).not.toHaveURL(/\/login/);

    const docResponsePromise = page.waitForResponse(r => /\/api\/v1\/views\/plugin\/local-m6theme\/main\/[0-9a-f]{64}$/.test(new URL(r.url()).pathname));
    await page.goto("/plugins/local-m6theme/main");
    const docResponse = await docResponsePromise;
    const csp = docResponse.headers()["content-security-policy"] ?? "";
    expect(csp).toContain("sandbox allow-scripts");
    expect(csp).toContain("style-src * 'unsafe-inline' data: blob:");
    expect(csp).toContain("object-src 'none'");
    expect(csp).toContain("form-action 'none'");
    expect(csp).toContain("frame-src 'none'");
    const nonceMatch = csp.match(/script-src 'nonce-([^']+)' 'wasm-unsafe-eval'/);
    expect(nonceMatch).toBeTruthy();

    await expect(page.locator("main")).not.toContainText("仅运行可信作者的插件");
    await page.getByRole("button", { name: "帮助" }).click();
    await expect(page.getByText("仅运行可信作者的插件。")).toBeVisible();
    await page.keyboard.press("Escape");

    const frame = page.frames().find(f => f.parentFrame())!;
    expect(frame).toBeTruthy();
    await frame.waitForSelector("button.custom");
    await frame.waitForFunction(() => Boolean(document.documentElement.style.colorScheme));

    const initial = await frame.evaluate(() => {
        const baseStyle = document.querySelector('style[data-morning-base="1"]');
        const kitLink = document.querySelector('link[rel="stylesheet"][href*="/assets/view-kit/"][href$="/kit.css"]');
        const btn = document.querySelector("button.custom")!;
        return {
            hasBaseStyle: Boolean(baseStyle),
            hasLayerOrder: Boolean(baseStyle?.textContent?.trimStart().startsWith("@layer morning-base, theme, base, morning-kit, components, utilities;")),
            hasBaseLayer: Boolean(baseStyle?.textContent?.includes("@layer morning-base")),
            hasKitLayer: Boolean(baseStyle?.textContent?.includes("@layer morning-kit") || kitLink),
            nonceCount: document.querySelectorAll("script[nonce]").length,
            totalScripts: document.querySelectorAll("script").length,
            buttonRadius: getComputedStyle(btn).borderRadius,
            hasMorningBackground: Boolean(getComputedStyle(document.documentElement).getPropertyValue("--morning-background").trim()),
            colorScheme: document.documentElement.style.colorScheme,
            darkClass: document.documentElement.classList.contains("dark"),
        };
    });
    expect(initial.hasBaseStyle).toBe(true);
    expect(initial.hasLayerOrder).toBe(true);
    expect(initial.hasBaseLayer).toBe(true);
    expect(initial.hasKitLayer).toBe(true);
    expect(initial.nonceCount).toBe(initial.totalScripts);
    expect(initial.buttonRadius).toBe("12px");
    expect(initial.hasMorningBackground).toBe(true);
    expect(initial.colorScheme).toBe("light");
    expect(initial.darkClass).toBe(false);

    await page.evaluate(() => document.documentElement.classList.add("dark"));
    await expect.poll(async () => frame.evaluate(() => ({
        colorScheme: document.documentElement.style.colorScheme,
        darkClass: document.documentElement.classList.contains("dark"),
    }))).toEqual({ colorScheme: "dark", darkClass: true });

    await frame.locator("#draft").fill("keep-alive-state");
    const initialSrc = await page.locator("iframe").getAttribute("src");
    await page.getByRole("navigation", { name: "主导航" }).getByRole("link", { name: "聊天", exact: true }).click();
    await expect(page).toHaveURL(/\/assistant/);
    await page.getByRole("navigation", { name: "主导航" }).getByRole("link", { name: "M6 Theme Board", exact: true }).click();
    await expect(page).toHaveURL(/\/plugins\/local-m6theme\/main/);
    expect(await page.locator("iframe").getAttribute("src")).toBe(initialSrc);
    await expect(frame.locator("#draft")).toHaveValue("keep-alive-state");
    await uninstallIfPresent(request, "local-m6theme");
});
test("entity.detail panel auto-height renders collapsed paragraph margins without clipping and shrinks when content is removed", async ({ page, request }) => {
    const base = new URL(process.env.PLUGIN_BASE_URL!).origin;
    const identityURI = "morning://channels/ch_demo/contacts/c_1";
    const identityItem = {
        identityURI,
        kind: "contact",
        channelID: "ch_demo",
        channelType: "demo",
        sourceID: "c_1",
        name: "Auto Height Contact",
        refCount: 0,
        orphaned: false,
        createdAt: "2026-12-05T00:00:00Z",
        updatedAt: "2026-12-05T00:00:00Z",
    };
    await page.route("**/*", route => {
        const url = new URL(route.request().url());
        if (url.origin !== base) return route.abort();
        if (url.pathname === "/api/v1/directory") {
            return route.fulfill({
                status: 200,
                contentType: "application/json",
                body: JSON.stringify({
                    code: "ok",
                    data: { items: [identityItem], pagination: {}, coverage: { excludedChannels: [] } },
                }),
            });
        }
        if (url.pathname === "/api/v1/identities/detail" && url.searchParams.get("uri") === identityURI) {
            return route.fulfill({
                status: 200,
                contentType: "application/json",
                body: JSON.stringify({
                    code: "ok",
                    data: { ...identityItem, note: "", hasIdentityRow: false },
                }),
            });
        }
        if (url.pathname === "/api/v1/identities/references") {
            return route.fulfill({
                status: 200,
                contentType: "application/json",
                body: JSON.stringify({ code: "ok", data: { items: [], pagination: {} } }),
            });
        }
        return route.continue();
    });

    const panelHTML = [
        "<!doctype html><html><body>",
        '<p class="row">First paragraph with bottom margin</p>',
        '<p class="row">Second paragraph with bottom margin</p>',
        '<p class="row">Third paragraph that must not be clipped</p>',
        '<button id="collapse" type="button">Collapse</button>',
        '<script>document.getElementById("collapse").addEventListener("click", () => { document.querySelectorAll("p.row").forEach((el, idx) => { if (idx > 0) el.remove(); }); });</script>',
        "</body></html>",
    ].join("");

    const pkg = {
        manifest: {
            name: "local-autoheight",
            version: "1.0.0",
            execution: "sandboxed-ui",
            ui: {
                panels: [
                    {
                        id: "auto-card",
                        slot: "entity.detail",
                        entry: "panel.html",
                        title: "Auto Height Panel",
                    },
                ],
            },
        },
        files: {
            "panel.html": Buffer.from(panelHTML).toString("base64"),
        },
    };

    await installClean(request, pkg);
    const mountResp = await request.put("/api/v1/plugins/local-autoheight/mounts", {
        headers: { Authorization: `Bearer ${key}` },
        data: { panels: [{ panelID: "auto-card", slot: "entity.detail" }] },
    });
    expect(mountResp.ok(), await mountResp.text()).toBeTruthy();

    try {
        await page.goto("/login");
        await page.getByLabel(/Key|密钥|密码/).first().fill(key);
        await page.getByRole("button", { name: /登录/ }).click();
        await expect(page).not.toHaveURL(/\/login/);

        await page.goto(`/entities?uri=${encodeURIComponent(identityURI)}`);

        const container = page.locator('[data-entity-detail-frame-container="local-autoheight/auto-card"]');
        await expect(container).toBeVisible();
        const iframeLocator = container.locator("iframe");
        await expect(iframeLocator).toBeVisible();

        const frame = page.frames().find(f => f.parentFrame() && f.url().includes("/views/plugin/local-autoheight/auto-card/"));
        expect(frame).toBeTruthy();
        await frame!.waitForSelector("#collapse");

        await expect.poll(async () => {
            const box = await iframeLocator.boundingBox();
            const inner = await frame!.evaluate(() => ({
                display: getComputedStyle(document.body).display,
                contentFullHeight: Math.ceil(Math.max(document.documentElement.scrollHeight, document.body.getBoundingClientRect().height)),
            }));
            return box !== null && inner.display === "flow-root" && box.height >= inner.contentFullHeight && inner.contentFullHeight > 0;
        }).toBe(true);

        const initialBox = await iframeLocator.boundingBox();
        const initialContentHeight = await frame!.evaluate(() =>
            Math.ceil(Math.max(document.documentElement.scrollHeight, document.body.getBoundingClientRect().height)),
        );
        expect(initialBox).not.toBeNull();
        expect(initialBox!.height).toBeGreaterThanOrEqual(initialContentHeight);

        await frame!.locator("#collapse").click();
        await expect(frame!.locator("p.row")).toHaveCount(1);

        await expect.poll(async () => {
            const box = await iframeLocator.boundingBox();
            return box ? box.height : initialBox!.height;
        }).toBeLessThan(initialBox!.height);

        const shrunkBox = await iframeLocator.boundingBox();
        const shrunkContentHeight = await frame!.evaluate(() =>
            Math.ceil(Math.max(document.documentElement.scrollHeight, document.body.getBoundingClientRect().height)),
        );
        expect(shrunkBox).not.toBeNull();
        expect(shrunkBox!.height).toBeLessThan(initialBox!.height);
        expect(shrunkBox!.height).toBeGreaterThanOrEqual(shrunkContentHeight);
    } finally {
        await request.post("/api/v1/call", {
            headers: { Authorization: `Bearer ${key}` },
            data: { name: "plugin.control", args: { op: "uninstall", name: "local-autoheight" } },
        });
    }
});

test("morning-kit A1 injection preserves sandbox CSP invariants and updates theme and locale live without reload", async ({ page, request }) => {
    const base = new URL(process.env.PLUGIN_BASE_URL!).origin;
    await page.route("**/*", route => new URL(route.request().url()).origin === base ? route.continue() : route.abort());

    const nowISO = new Date().toISOString();
    const kitHTML = [
        "<!doctype html><html><head><script>",
        "window.__cspViolations = [];",
        'document.addEventListener("securitypolicyviolation", e => window.__cspViolations.push(e.violatedDirective));',
        "</script></head><body>",
        '<div id="kit-card" class="mk-card"><mk-icon id="icon" name="search" size="18" label="Find"></mk-icon><mk-time id="clock" value="' + nowISO + '" mode="relative"></mk-time></div>',
        '<button id="open-dlg" type="button" class="mk-btn">Open</button>',
        '<dialog id="dlg" class="mk-dialog"><p>Modal body</p><button id="close-dlg" type="button">Close</button></dialog>',
        "<script>",
        'const dlg = document.getElementById("dlg");',
        'const openBtn = document.getElementById("open-dlg");',
        'const ctrl = window.morningKit.bindDialog(dlg);',
        'openBtn.addEventListener("click", () => ctrl.open(openBtn));',
        'document.getElementById("close-dlg").addEventListener("click", () => ctrl.close("ok"));',
        "</script>",
        "</body></html>",
    ].join("");

    const pkg = {
        manifest: {
            name: "local-kit-k1a",
            version: "1.0.0",
            execution: "sandboxed-ui",
            ui: {
                pages: [{ id: "main", entry: "index.html", title: "Kit K1a View" }],
            },
        },
        files: {
            "index.html": Buffer.from(kitHTML).toString("base64"),
        },
    };
    await installClean(request, pkg);

    try {
        await page.goto("/login");
        await page.getByLabel(/Key|密钥|密码/).first().fill(key);
        await page.getByRole("button", { name: /登录/ }).click();
        await expect(page).not.toHaveURL(/\/login/);

        await page.goto("/plugins/local-kit-k1a/main");
        const iframeEl = page.locator("iframe");
        await expect(iframeEl).toHaveAttribute("sandbox", "allow-scripts");
        const initialSrc = await iframeEl.getAttribute("src");

        const frame = page.frames().find(f => f.parentFrame() && f.url().includes("/views/plugin/local-kit-k1a/main/"));
        expect(frame).toBeTruthy();
        await frame!.waitForSelector("#clock");
        await frame!.waitForFunction(() => Boolean(document.documentElement.style.colorScheme));

        const initial = await frame!.evaluate(() => {
            const kit = (window as unknown as { morningKit?: MorningKitRuntime }).morningKit;
            const headEls = [...document.head.children].map(el => ({
                tag: el.tagName.toLowerCase(),
                base: el.getAttribute("data-morning-base"),
                kit: el.getAttribute("data-morning-kit"),
            }));
            const iconSvg = document.querySelector("#icon")?.shadowRoot?.querySelector('svg[part="svg"]');
            const timeEl = document.querySelector("#clock")?.shadowRoot?.querySelector('time[part="time"]');
            const cardBg = getComputedStyle(document.querySelector("#kit-card")!).backgroundColor;
            return {
                cspViolations: (window as unknown as { __cspViolations: string[] }).__cspViolations,
                origin: window.origin,
                morningBridgeType: typeof (window as unknown as { morningBridge?: unknown }).morningBridge,
                buildType: typeof kit?.build,
                buildLen: kit?.build.length ?? 0,
                hasIcon: kit?.has("mk-icon"),
                hasTime: kit?.has("mk-time"),
                elements: kit?.elements,
                headOrder: headEls.slice(0, 3),
                iconRole: iconSvg?.getAttribute("role"),
                iconAriaLabel: iconSvg?.getAttribute("aria-label"),
                iconChildCount: iconSvg?.children.length ?? 0,
                timeText: timeEl?.textContent ?? "",
                cardBg,
            };
        });

        expect(initial.cspViolations).toEqual([]);
        expect(initial.origin).toBe("null");
        expect(initial.morningBridgeType).toBe("undefined");
        expect(initial.buildType).toBe("string");
        expect(initial.buildLen).toBe(8);
        expect(initial.hasIcon).toBe(true);
        expect(initial.hasTime).toBe(true);
        expect(initial.elements).toEqual(["mk-avatar", "mk-composer", "mk-drawer", "mk-icon", "mk-lightbox", "mk-markdown", "mk-media", "mk-menu", "mk-popover", "mk-scroll-view", "mk-split-pane", "mk-time"]);
        expect(initial.headOrder[0]).toEqual({ tag: "style", base: "1", kit: null });
        expect(["link", "script"]).toContain(initial.headOrder[1]?.tag);
        expect(initial.headOrder[2]?.tag).toBe("script");
        expect(initial.iconRole).toBe("img");
        expect(initial.iconAriaLabel).toBe("Find");
        expect(initial.iconChildCount).toBeGreaterThan(0);
        expect(initial.timeText).toMatch(/^今天 \d{2}:\d{2}$/);

        await frame!.locator("#open-dlg").click();
        await expect(frame!.locator("#dlg")).toBeVisible();
        await frame!.locator("#close-dlg").click();
        await expect(frame!.locator("#dlg")).toBeHidden();
        const focusedId = await frame!.evaluate(() => document.activeElement?.id ?? "");
        expect(focusedId).toBe("open-dlg");

        await page.evaluate(() => {
            document.documentElement.classList.add("dark");
            localStorage.setItem("morning-locale", "en");
            window.dispatchEvent(new StorageEvent("storage", { key: "morning-locale", newValue: "en" }));
        });

        await expect.poll(async () => frame!.evaluate(() => ({
            colorScheme: document.documentElement.style.colorScheme,
            darkClass: document.documentElement.classList.contains("dark"),
            cardBg: getComputedStyle(document.querySelector("#kit-card")!).backgroundColor,
            timeText: document.querySelector("#clock")?.shadowRoot?.querySelector('time[part="time"]')?.textContent ?? "",
            cspViolations: (window as unknown as { __cspViolations: string[] }).__cspViolations.length,
        }))).toEqual({
            colorScheme: "dark",
            darkClass: true,
            cardBg: "rgb(32, 32, 36)",
            timeText: expect.stringMatching(/^Today \d{2}:\d{2}$/),
            cspViolations: 0,
        });

        expect(await iframeEl.getAttribute("src")).toBe(initialSrc);
    } finally {
        await request.post("/api/v1/call", {
            headers: { Authorization: `Bearer ${key}` },
            data: { name: "plugin.control", args: { op: "uninstall", name: "local-kit-k1a" } },
        });
    }
});

test("morning-kit K1b renders mk-markdown, mk-media, mk-avatar, lightbox with 0 CSP violations and preserves R-4 activation after >5s focus", async ({ page, request }) => {
    const base = new URL(process.env.PLUGIN_BASE_URL!).origin;
    const png1x1 = Buffer.from(
        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=",
        "base64",
    );
    const mediaServer = http.createServer((req, res) => {
        if (req.url?.startsWith("/sample.png")) {
            res.setHeader("Content-Type", "image/png");
            res.end(png1x1);
            return;
        }
        res.statusCode = 404;
        res.end("not found");
    });
    await new Promise<void>(resolve => mediaServer.listen(0, "127.0.0.1", resolve));
    const mediaOrigin = `http://127.0.0.1:${(mediaServer.address() as { port: number }).port}`;
    const validMediaRef = "media://file_0000000000e008000000000000/note.txt";
    let fileSaveRequestSeen = false;

    const k1bHTML = [
        "<!doctype html><html><head><script>",
        "window.__cspViolations = [];",
        'document.addEventListener("securitypolicyviolation", e => window.__cspViolations.push(e.violatedDirective));',
        "</script></head><body>",
        '<button id="focus-sink" type="button">Focus</button>',
        '<mk-markdown id="md-doc"></mk-markdown>',
        '<mk-markdown id="md-im" mode="im"></mk-markdown>',
        '<mk-media id="media-img" src="' + mediaOrigin + '/sample.png" name="Sample"></mk-media>',
        '<mk-media id="media-bad" kind="image"></mk-media>',
        '<mk-media id="media-file" kind="file" name="note.txt"></mk-media>',
        '<mk-avatar id="avatar" name="【7769】迷住团购群" size="40" shape="rounded"></mk-avatar>',
        "<script>",
        'const mdDoc = document.getElementById("md-doc");',
        'mdDoc.content = "Copyright &copy; 2026 \\x3cscript>alert(1)\\x3c/script> `c &amp; <i>` [Bad](&#x6A;avascript:alert(1)) [Docs](https&#58;//example.com/guide#top)";',
        'const mdIm = document.getElementById("md-im");',
        'mdIm.content = "[News|Morning v2](https://example.com/news)\\n![pic](https://example.com/pic.png)";',
        'document.getElementById("media-bad").src = "javascript:alert(1)";',
        'document.getElementById("media-file").src = ' + JSON.stringify(validMediaRef) + ";",
        "</script>",
        "</body></html>",
    ].join("");

    const pkg = {
        manifest: {
            name: "local-kit-k1b",
            version: "1.0.0",
            execution: "sandboxed-ui",
            ui: {
                panels: [
                    {
                        id: "rich-card",
                        slot: "entity.detail",
                        entry: "panel.html",
                        title: "Kit K1b Rich Content",
                    },
                ],
            },
        },
        files: {
            "panel.html": Buffer.from(k1bHTML).toString("base64"),
        },
    };

    await installClean(request, pkg);
    const mountResp = await request.put("/api/v1/plugins/local-kit-k1b/mounts", {
        headers: { Authorization: `Bearer ${key}` },
        data: { panels: [{ panelID: "rich-card", slot: "entity.detail" }] },
    });
    expect(mountResp.ok(), await mountResp.text()).toBeTruthy();

    try {
        const identityURI = "morning://channels/ch_demo/contacts/c_k1b";
        const identityItem = {
            identityURI,
            kind: "contact",
            channelID: "ch_demo",
            channelType: "demo",
            sourceID: "c_k1b",
            name: "K1b Contact",
            refCount: 0,
            orphaned: false,
            createdAt: "2026-12-06T00:00:00Z",
            updatedAt: "2026-12-06T00:00:00Z",
        };
        await page.route("**/*", route => {
            const url = new URL(route.request().url());
            if (url.origin === mediaOrigin) return route.continue();
            if (url.origin !== base) return route.abort();
            if (url.pathname === "/api/v1/directory") {
                return route.fulfill({
                    status: 200,
                    contentType: "application/json",
                    body: JSON.stringify({
                        code: "ok",
                        data: { items: [identityItem], pagination: {}, coverage: { excludedChannels: [] } },
                    }),
                });
            }
            if (url.pathname === "/api/v1/identities/detail" && url.searchParams.get("uri") === identityURI) {
                return route.fulfill({
                    status: 200,
                    contentType: "application/json",
                    body: JSON.stringify({
                        code: "ok",
                        data: { ...identityItem, note: "", hasIdentityRow: false },
                    }),
                });
            }
            if (url.pathname === "/api/v1/identities/references") {
                return route.fulfill({
                    status: 200,
                    contentType: "application/json",
                    body: JSON.stringify({ code: "ok", data: { items: [], pagination: {} } }),
                });
            }
            if (url.pathname === "/api/v1/views/channel/ch_demo/file") {
                fileSaveRequestSeen = true;
                return route.fulfill({
                    status: 200,
                    contentType: "text/plain",
                    body: "hello morning kit",
                });
            }
            return route.continue();
        });

        await page.goto("/login");
        await page.getByLabel(/Key|密钥|密码/).first().fill(key);
        await page.getByRole("button", { name: /登录/ }).click();
        await expect(page).not.toHaveURL(/\/login/);

        await page.goto(`/entities?uri=${encodeURIComponent(identityURI)}`);

        const container = page.locator('[data-entity-detail-frame-container="local-kit-k1b/rich-card"]');
        await expect(container).toBeVisible();
        await container.scrollIntoViewIfNeeded();
        await expect(container.locator("iframe")).toBeVisible();

        const frame = page.frames().find(f => f.parentFrame() && f.url().includes("/views/plugin/local-kit-k1b/rich-card/"));
        expect(frame).toBeTruthy();
        await frame!.waitForSelector("#md-doc a");
        await frame!.waitForFunction(() => {
            const img = document.querySelector("#media-img")?.shadowRoot?.querySelector('img[part="image"]') as HTMLImageElement | null;
            return Boolean(img && img.complete && img.naturalWidth > 0);
        });

        const snapshot = await frame!.evaluate(() => {
            const mdDoc = document.querySelector("#md-doc")!;
            const mdIm = document.querySelector("#md-im")!;
            const mediaBad = document.querySelector("#media-bad")!;
            const avatar = document.querySelector("#avatar")!;
            return {
                cspViolations: (window as unknown as { __cspViolations: string[] }).__cspViolations,
                docScripts: mdDoc.querySelectorAll("script").length,
                docText: mdDoc.textContent ?? "",
                docCode: mdDoc.querySelector("code")?.textContent ?? "",
                docLinks: [...mdDoc.querySelectorAll("a")].map(a => ({ href: a.getAttribute("href"), text: a.textContent })),
                imLinks: [...mdIm.querySelectorAll("a")].map(a => a.textContent),
                imImgs: mdIm.querySelectorAll("img").length,
                badUnavailable: Boolean(mediaBad.shadowRoot?.querySelector('[part="unavailable"]')),
                badImgs: mediaBad.shadowRoot?.querySelectorAll("img").length ?? 0,
                avatarInitials: avatar.shadowRoot?.querySelector('[part="initials"]')?.textContent ?? "",
                avatarAriaHidden: avatar.getAttribute("aria-hidden"),
            };
        });

        expect(snapshot.cspViolations).toEqual([]);
        expect(snapshot.docScripts).toBe(0);
        expect(snapshot.docText).toContain("© 2026");
        expect(snapshot.docText).toContain("<script>alert(1)</script>");
        expect(snapshot.docCode).toBe("c &amp; <i>");
        expect(snapshot.docLinks).toEqual([{ href: "https://example.com/guide#top", text: "Docs" }]);
        expect(snapshot.imLinks).toEqual(["News：Morning v2", "[pic]"]);
        expect(snapshot.imImgs).toBe(0);
        expect(snapshot.badUnavailable).toBe(true);
        expect(snapshot.badImgs).toBe(0);
        expect(snapshot.avatarInitials).toBe("迷");
        expect(snapshot.avatarAriaHidden).toBe("true");

        await frame!.locator("#media-img").locator("button.img-btn").click();
        await expect.poll(async () => frame!.evaluate(() => {
            const host = document.querySelector('[data-mk-overlay-host="lightbox"]');
            const dlg = host?.shadowRoot?.querySelector("dialog") as HTMLDialogElement | null;
            return {
                open: Boolean(dlg?.open),
                modal: Boolean(dlg?.matches(":modal")),
                imgSrc: host?.shadowRoot?.querySelector("img")?.getAttribute("src") ?? "",
            };
        })).toEqual({
            open: true,
            modal: true,
            imgSrc: `${mediaOrigin}/sample.png`,
        });

        await page.keyboard.press("Escape");
        await expect.poll(async () => frame!.evaluate(() => {
            const dlg = document.querySelector('[data-mk-overlay-host="lightbox"]')?.shadowRoot?.querySelector("dialog") as HTMLDialogElement | null;
            return Boolean(dlg?.open);
        })).toBe(false);

        await page.evaluate(() => {
            (window as unknown as { __openedUrls: string[] }).__openedUrls = [];
            window.open = ((url?: string | URL) => {
                (window as unknown as { __openedUrls: string[] }).__openedUrls.push(String(url ?? ""));
                return null;
            }) as typeof window.open;
        });

        await frame!.locator("#focus-sink").click();
        await page.waitForTimeout(5300);

        await frame!.locator('#md-doc a').click();
        await expect.poll(async () => page.evaluate(() => (window as unknown as { __openedUrls: string[] }).__openedUrls)).toEqual([
            "https://example.com/guide#top",
        ]);

        await frame!.locator("#media-file").locator('a[part="file-card"]').click();
        await page.getByRole("button", { name: "保存", exact: true }).click();
        await expect.poll(() => fileSaveRequestSeen).toBe(true);

        const finalCsp = await frame!.evaluate(() => (window as unknown as { __cspViolations: string[] }).__cspViolations);
        expect(finalCsp).toEqual([]);
    } finally {
        mediaServer.closeAllConnections();
        await new Promise<void>((resolve, reject) => mediaServer.close(err => err ? reject(err) : resolve()));
        await request.post("/api/v1/call", {
            headers: { Authorization: `Bearer ${key}` },
            data: { name: "plugin.control", args: { op: "uninstall", name: "local-kit-k1b" } },
        });
    }
});

test("morning-kit K1c preserves K1-AC4 < 1px scroll anchor on prepend and async resize and enforces mk-split-pane drawer + Escape arbitration", async ({ page, request }) => {
    const base = new URL(process.env.PLUGIN_BASE_URL!).origin;
    await page.route("**/*", route => new URL(route.request().url()).origin === base ? route.continue() : route.abort());

    const k1cHTML = [
        "<!doctype html><html><head><style>",
        "html, body { margin: 0; padding: 0; height: 100%; }",
        ".row { box-sizing: border-box; padding: 8px 12px; border-bottom: 1px solid var(--morning-border); }",
        "</style><script>",
        "window.__cspViolations = [];",
        "window.__sidebarEvents = [];",
        "window.__reachStarts = [];",
        'document.addEventListener("securitypolicyviolation", e => window.__cspViolations.push(e.violatedDirective));',
        "</script></head><body>",
        '<mk-split-pane id="split" resizable dock-breakpoint="960" sync-subnav="false" style="height: 100vh;">',
        '  <div slot="sidebar" id="nav-slot">Sidebar Nav</div>',
        '  <div style="display:flex;flex-direction:column;height:100%;">',
        '    <div><button id="open-modal" type="button" class="mk-btn">Open Modal</button></div>',
        '    <mk-scroll-view id="scroller" anchor="bottom" style="flex:1;height:420px;"></mk-scroll-view>',
        "  </div>",
        '  <div slot="aside" id="aside-slot">Aside Panel</div>',
        "</mk-split-pane>",
        '<dialog id="modal-dlg" class="mk-dialog"><p>Modal</p></dialog>',
        "<script>",
        'const split = document.getElementById("split");',
        'const scroller = document.getElementById("scroller");',
        'const dlg = document.getElementById("modal-dlg");',
        "const dlgCtrl = window.morningKit.bindDialog(dlg);",
        'document.getElementById("open-modal").addEventListener("click", () => dlgCtrl.open());',
        'split.addEventListener("mk-sidebar-change", e => window.__sidebarEvents.push(e.detail));',
        'scroller.addEventListener("mk-reach-start", e => window.__reachStarts.push(e.detail));',
        "function makeRow(id, h) {",
        '  const el = document.createElement("div");',
        '  el.className = "row";',
        '  el.setAttribute("data-mk-key", id);',
        '  el.style.height = h + "px";',
        "  el.textContent = id;",
        "  return el;",
        "}",
        "const frag = document.createDocumentFragment();",
        "for (let i = 0; i < 100; i++) frag.append(makeRow('m-' + i, 38 + ((i * 19) % 73)));",
        "scroller.append(frag);",
        "window.__prependFifty = () => {",
        "  const older = [];",
        "  for (let i = 0; i < 50; i++) older.push(makeRow('older-' + i, 40 + ((i * 23) % 65)));",
        "  scroller.prepend(...older);",
        "};",
        "window.__growOlderRow = () => {",
        '  const r = scroller.querySelector(\'[data-mk-key="older-10"]\');',
        '  if (r) r.style.height = (parseFloat(r.style.height) + 150) + "px";',
        "};",
        "</script>",
        "</body></html>",
    ].join("");

    const pkg = {
        manifest: {
            name: "local-kit-k1c",
            version: "1.0.0",
            execution: "sandboxed-ui",
            ui: {
                pages: [{ id: "main", entry: "index.html", title: "Kit K1c View" }],
            },
        },
        files: {
            "index.html": Buffer.from(k1cHTML).toString("base64"),
        },
    };
    await installClean(request, pkg);

    try {
        await page.setViewportSize({ width: 1400, height: 800 });
        await page.goto("/login");
        await page.getByLabel(/Key|密钥|密码/).first().fill(key);
        await page.getByRole("button", { name: /登录/ }).click();
        await expect(page).not.toHaveURL(/\/login/);

        await page.goto("/plugins/local-kit-k1c/main");
        await expect(page.locator("iframe")).toHaveAttribute("sandbox", "allow-scripts");
        await expect.poll(() =>
            Boolean(page.frames().find(f => f.parentFrame() && f.url().includes("/views/plugin/local-kit-k1c/main/"))),
        ).toBe(true);
        const frame = page.frames().find(f => f.parentFrame() && f.url().includes("/views/plugin/local-kit-k1c/main/"));
        expect(frame).toBeTruthy();
        await frame!.waitForSelector('[data-mk-key="m-99"]');

        const initialScroll = await frame!.evaluate(async () => {
            await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
            const scroller = document.getElementById("scroller") as MkScrollViewElement;
            const split = document.getElementById("split") as MkSplitPaneElement;
            return {
                docked: split.shadowRoot?.querySelector('[part="root"]')?.getAttribute("data-docked"),
                stuckToEnd: scroller.stuckToEnd,
                scrollTop: scroller.scrollTop,
                reachStarts: (window as unknown as { __reachStarts: unknown[] }).__reachStarts.length,
            };
        });
        expect(initialScroll.docked).toBe("true");
        expect(initialScroll.stuckToEnd).toBe(true);
        expect(initialScroll.scrollTop).toBeGreaterThan(1000);
        expect(initialScroll.reachStarts).toBe(0);

        const k1ac4 = await frame!.evaluate(async () => {
            const scroller = document.getElementById("scroller") as MkScrollViewElement;
            const row40 = scroller.querySelector('[data-mk-key="m-40"]') as HTMLElement;
            scroller.scrollToKey("m-40", { align: "start" });
            scroller.scrollTop += 18;
            await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
            const before = row40.getBoundingClientRect().top - scroller.getBoundingClientRect().top;

            (window as unknown as { __prependFifty: () => void }).__prependFifty();
            await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
            const afterPrepend = row40.getBoundingClientRect().top - scroller.getBoundingClientRect().top;

            (window as unknown as { __growOlderRow: () => void }).__growOlderRow();
            await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
            const afterResize = row40.getBoundingClientRect().top - scroller.getBoundingClientRect().top;

            const found = scroller.scrollToKey("m-60", { align: "center", highlight: true });
            const row60 = scroller.querySelector('[data-mk-key="m-60"]') as HTMLElement;
            const hlAttr = row60.getAttribute("data-mk-highlight");
            const hlBg = getComputedStyle(row60).backgroundColor;
            return {
                count: scroller.children.length,
                before,
                afterPrepend,
                afterResize,
                found,
                hlAttr,
                hlBg,
            };
        });
        expect(k1ac4.count).toBe(150);
        expect(Math.abs(k1ac4.afterPrepend - k1ac4.before)).toBeLessThan(1);
        expect(Math.abs(k1ac4.afterResize - k1ac4.before)).toBeLessThan(1);
        expect(k1ac4.found).toBe(true);
        expect(k1ac4.hlAttr).toBe("1");
        expect(k1ac4.hlBg).not.toBe("rgba(0, 0, 0, 0)");

        await page.setViewportSize({ width: 720, height: 800 });
        await expect.poll(async () => frame!.evaluate(() => {
            const split = document.getElementById("split") as MkSplitPaneElement;
            const sidebar = split.shadowRoot?.querySelector('[part="sidebar"]');
            const main = split.shadowRoot?.querySelector('[part="main"]') as HTMLElement | null;
            return {
                docked: split.shadowRoot?.querySelector('[part="root"]')?.getAttribute("data-docked"),
                role: sidebar?.getAttribute("role"),
                ariaModal: sidebar?.getAttribute("aria-modal"),
                mainInert: Boolean(main?.inert),
            };
        })).toEqual({
            docked: "false",
            role: "dialog",
            ariaModal: "true",
            mainInert: true,
        });

        await frame!.evaluate(() => (document.getElementById("open-modal") as HTMLButtonElement).click());
        await expect(frame!.locator("#modal-dlg")).toBeVisible();

        await page.keyboard.press("Escape");
        await expect(frame!.locator("#modal-dlg")).toBeHidden();
        expect(await frame!.evaluate(() => (document.getElementById("split") as MkSplitPaneElement).sidebarOpen)).toBe(true);

        await frame!.locator("#nav-slot").click();
        await page.keyboard.press("Escape");
        await expect.poll(async () => frame!.evaluate(() => {
            const split = document.getElementById("split") as MkSplitPaneElement;
            const main = split.shadowRoot?.querySelector('[part="main"]') as HTMLElement | null;
            return {
                sidebarOpen: split.sidebarOpen,
                mainInert: Boolean(main?.inert),
                events: (window as unknown as { __sidebarEvents: MkSidebarChangeDetail[] }).__sidebarEvents,
                cspViolations: (window as unknown as { __cspViolations: string[] }).__cspViolations,
            };
        })).toEqual({
            sidebarOpen: false,
            mainInert: false,
            events: [{ open: false, docked: false, source: "escape" }],
            cspViolations: [],
        });
    } finally {
        await request.post("/api/v1/call", {
            headers: { Authorization: `Bearer ${key}` },
            data: { name: "plugin.control", args: { op: "uninstall", name: "local-kit-k1c" } },
        });
    }
});

test("morning-kit K2 enforces IME guard, data-mk-force-fallback 0-clipping overlays, focus restore, cross-shadow nesting, and multi-composer routing", async ({ page, request }) => {
    const base = new URL(process.env.PLUGIN_BASE_URL!).origin;
    await page.route("**/*", route => new URL(route.request().url()).origin === base ? route.continue() : route.abort());

    const k2HTML = [
        '<!doctype html><html data-mk-force-fallback="1"><head><style>',
        "html, body { margin: 0; padding: 0; height: 100%; font-family: system-ui, sans-serif; }",
        ".wrap { display: grid; grid-template-columns: 1fr 1fr; gap: 16px; padding: 16px; height: 100vh; box-sizing: border-box; }",
        ".col { display: flex; flex-direction: column; gap: 12px; border: 1px solid var(--morning-border); padding: 12px; }",
        ".br-anchor { position: fixed; right: 10px; bottom: 10px; }",
        "</style><script>",
        "window.__cspViolations = [];",
        "window.__submits = [];",
        "window.__menuSelects = [];",
        "window.__popChanges = [];",
        "window.__underneathClicks = [];",
        'document.addEventListener("securitypolicyviolation", e => window.__cspViolations.push(e.violatedDirective));',
        "</script></head><body>",
        '<div class="wrap">',
        '  <div class="col" data-mk-drop-scope="main">',
        '    <mk-composer id="main-comp" attachments placeholder="Main composer"></mk-composer>',
        '    <mk-popover id="outer-pop" side="bottom" align="start">',
        '      <button slot="trigger" id="outer-pop-btn" type="button" class="mk-btn">Open Popover</button>',
        '      <div style="padding:8px;min-width:180px;">',
        '        <p style="margin:0 0 8px;">Popover Body</p>',
        '        <mk-menu id="inner-menu">',
        '          <button slot="trigger" id="inner-menu-btn" type="button" class="mk-btn">Nested Menu</button>',
        "        </mk-menu>",
        "      </div>",
        "    </mk-popover>",
        '    <button id="underneath-pop-btn" type="button" class="mk-btn">Underneath Popover</button>',
        '    <mk-menu id="closed-menu" side="bottom" align="start">',
        '      <button slot="trigger" id="closed-menu-btn" type="button" class="mk-btn">Closed Menu</button>',
        "    </mk-menu>",
        '    <button id="underneath-menu-btn" type="button" class="mk-btn">Underneath Menu</button>',
        "  </div>",
        '  <div class="col" data-mk-drop-scope="thread">',
        '    <div id="thread-drop-hit" style="flex:1;">Thread Drop Area</div>',
        '    <mk-composer id="plain-comp" placeholder="Plain composer"></mk-composer>',
        '    <mk-composer id="thread-comp" attachments placeholder="Thread composer"></mk-composer>',
        "  </div>",
        "</div>",
        '<div class="br-anchor">',
        '  <mk-menu id="br-menu" side="bottom" align="start">',
        '    <button slot="trigger" id="br-btn" type="button" class="mk-btn">BR Menu</button>',
        "  </mk-menu>",
        "</div>",
        "<script>",
        'const mainComp = document.getElementById("main-comp");',
        'const threadComp = document.getElementById("thread-comp");',
        'const brMenu = document.getElementById("br-menu");',
        'const closedMenu = document.getElementById("closed-menu");',
        'const innerMenu = document.getElementById("inner-menu");',
        'const outerPop = document.getElementById("outer-pop");',
        'mainComp.addEventListener("mk-submit", e => window.__submits.push({ which: "main", text: e.detail.text, files: e.detail.files.length }));',
        'threadComp.addEventListener("mk-submit", e => window.__submits.push({ which: "thread", text: e.detail.text, files: e.detail.files.length }));',
        'brMenu.items = [{ id: "a", label: "First Action With Long Label" }, { type: "separator" }, { id: "b", label: "Disabled Item", disabled: true }, { id: "c", label: "Delete Item", danger: true }];',
        'closedMenu.items = [{ id: "x", label: "Closed Menu Item 1" }, { id: "y", label: "Closed Menu Item 2" }];',
        'innerMenu.items = [{ id: "nested-1", label: "Nested Option" }];',
        'brMenu.addEventListener("mk-select", e => window.__menuSelects.push(e.detail));',
        'outerPop.addEventListener("mk-open-change", e => { if (e.target === outerPop) window.__popChanges.push(e.detail); });',
        'document.getElementById("underneath-pop-btn").addEventListener("click", () => window.__underneathClicks.push("pop"));',
        'document.getElementById("underneath-menu-btn").addEventListener("click", () => window.__underneathClicks.push("menu"));',
        "</script></body></html>",
    ].join("");

    const pkg = {
        manifest: {
            name: "local-kit-k2",
            version: "1.0.0",
            execution: "sandboxed-ui",
            ui: { pages: [{ id: "main", entry: "index.html", title: "Kit K2 View" }] },
        },
        files: { "index.html": Buffer.from(k2HTML).toString("base64") },
    };
    await installClean(request, pkg);

    try {
        await page.setViewportSize({ width: 960, height: 640 });
        await page.goto("/login");
        await page.getByLabel(/Key|密钥|密码/).first().fill(key);
        await page.getByRole("button", { name: /登录/ }).click();
        await expect(page).not.toHaveURL(/\/login/);

        await page.goto("/plugins/local-kit-k2/main");
        await expect(page.locator("iframe")).toHaveAttribute("sandbox", "allow-scripts");
        await expect.poll(() =>
            Boolean(page.frames().find(f => f.parentFrame() && f.url().includes("/views/plugin/local-kit-k2/main/"))),
        ).toBe(true);
        const frame = page.frames().find(f => f.parentFrame() && f.url().includes("/views/plugin/local-kit-k2/main/"))!;
        await frame.waitForSelector("#main-comp");

        const elements = await frame.evaluate(() => [...window.morningKit.elements]);
        expect(elements).toEqual([
            "mk-avatar", "mk-composer", "mk-drawer", "mk-icon", "mk-lightbox", "mk-markdown", "mk-media",
            "mk-menu", "mk-popover", "mk-scroll-view", "mk-split-pane", "mk-time",
        ]);

        const initialClosedOverlays = await frame.evaluate(() => {
            const inspect = (id: string) => {
                const host = document.getElementById(id) as MkMenuElement | MkPopoverElement;
                const surf = host.shadowRoot!.querySelector('[part="surface"]') as HTMLElement;
                const r = surf.getBoundingClientRect();
                return {
                    open: host.open,
                    hidden: surf.hidden,
                    hasHiddenAttr: surf.hasAttribute("hidden"),
                    width: r.width,
                    height: r.height,
                };
            };
            const plainComp = document.getElementById("plain-comp") as MkComposerElement;
            const att = plainComp.shadowRoot!.querySelector('[part="attachments"]') as HTMLElement;
            const attachBtn = plainComp.shadowRoot!.querySelector('[part="attach-btn"]') as HTMLButtonElement;
            return {
                outerPop: inspect("outer-pop"),
                closedMenu: inspect("closed-menu"),
                innerMenu: inspect("inner-menu"),
                brMenu: inspect("br-menu"),
                plainComposerAttHidden: att.hidden && att.getBoundingClientRect().width === 0,
                plainComposerAttachBtnHidden: attachBtn.hidden && attachBtn.getBoundingClientRect().width === 0,
            };
        });
        for (const overlay of [
            initialClosedOverlays.outerPop,
            initialClosedOverlays.closedMenu,
            initialClosedOverlays.innerMenu,
            initialClosedOverlays.brMenu,
        ]) {
            expect(overlay).toEqual({
                open: false,
                hidden: true,
                hasHiddenAttr: true,
                width: 0,
                height: 0,
            });
        }
        expect(initialClosedOverlays.plainComposerAttHidden).toBe(true);
        expect(initialClosedOverlays.plainComposerAttachBtnHidden).toBe(true);

        await frame.locator("#underneath-pop-btn").click();
        await frame.locator("#underneath-menu-btn").click();
        expect(await frame.evaluate(() => (window as unknown as { __underneathClicks: string[] }).__underneathClicks)).toEqual([
            "pop",
            "menu",
        ]);

        const imeResult = await frame.evaluate(() => {
            const comp = document.getElementById("main-comp") as MkComposerElement;
            const ta = comp.shadowRoot!.querySelector('textarea[part="textarea"]') as HTMLTextAreaElement;
            comp.value = "你好世界";
            ta.dispatchEvent(new Event("compositionstart"));
            ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", isComposing: true, bubbles: true, cancelable: true }));
            ta.dispatchEvent(new Event("compositionend"));
            ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
            const afterWebKit = (window as unknown as { __submits: unknown[] }).__submits.length;

            ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", shiftKey: true, bubbles: true, cancelable: true }));
            const afterShift = (window as unknown as { __submits: unknown[] }).__submits.length;

            ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
            return {
                afterWebKit,
                afterShift,
                afterEnter: (window as unknown as { __submits: Array<{ text: string }> }).__submits,
                retainedValue: comp.value,
            };
        });
        expect(imeResult.afterWebKit).toBe(0);
        expect(imeResult.afterShift).toBe(0);
        expect(imeResult.afterEnter).toEqual([{ which: "main", text: "你好世界", files: 0 }]);
        expect(imeResult.retainedValue).toBe("你好世界");

        await frame.locator("#br-btn").click();
        const brBounds = await frame.evaluate(() => {
            const menu = document.getElementById("br-menu") as MkMenuElement;
            const surf = menu.shadowRoot!.querySelector('[part="surface"]') as HTMLElement;
            const r = surf.getBoundingClientRect();
            return {
                open: menu.open,
                popoverAttr: surf.getAttribute("popover"),
                position: surf.style.position,
                left: r.left,
                top: r.top,
                right: r.right,
                bottom: r.bottom,
                vw: window.innerWidth,
                vh: window.innerHeight,
            };
        });
        expect(brBounds.open).toBe(true);
        expect(brBounds.popoverAttr).toBeNull();
        expect(brBounds.position).toBe("fixed");
        expect(brBounds.left).toBeGreaterThanOrEqual(8);
        expect(brBounds.top).toBeGreaterThanOrEqual(8);
        expect(brBounds.right).toBeLessThanOrEqual(brBounds.vw - 7.5);
        expect(brBounds.bottom).toBeLessThanOrEqual(brBounds.vh - 7.5);

        await page.keyboard.press("Escape");
        const afterBrEsc = await frame.evaluate(() => ({
            open: (document.getElementById("br-menu") as MkMenuElement).open,
            activeId: document.activeElement?.id ?? "",
        }));
        expect(afterBrEsc).toEqual({ open: false, activeId: "br-btn" });

        await frame.locator("#outer-pop-btn").click();
        await frame.locator("#inner-menu-btn").click();
        expect(await frame.evaluate(() => ({
            pop: (document.getElementById("outer-pop") as MkPopoverElement).open,
            menu: (document.getElementById("inner-menu") as MkMenuElement).open,
        }))).toEqual({ pop: true, menu: true });

        await page.keyboard.press("Escape");
        expect(await frame.evaluate(() => ({
            pop: (document.getElementById("outer-pop") as MkPopoverElement).open,
            menu: (document.getElementById("inner-menu") as MkMenuElement).open,
        }))).toEqual({ pop: true, menu: false });

        await page.keyboard.press("Escape");
        expect(await frame.evaluate(() => ({
            pop: (document.getElementById("outer-pop") as MkPopoverElement).open,
            cspViolations: (window as unknown as { __cspViolations: string[] }).__cspViolations,
        }))).toEqual({ pop: false, cspViolations: [] });
    } finally {
        await request.post("/api/v1/call", {
            headers: { Authorization: `Bearer ${key}` },
            data: { name: "plugin.control", args: { op: "uninstall", name: "local-kit-k2" } },
        });
    }
});

test("examples/community-channel runs live over real Morning server with zero-build multi-column UI, threads, reactions, context menu invokeAction, draft.insert, and desktop drop point routing", async ({ page, request }) => {
    const base = new URL(process.env.PLUGIN_BASE_URL!).origin;
    const repoRoot = path.resolve("..");
    const accountID = `e2e-${Date.now()}`;

    const asideHTML = [
        "<!doctype html><html><body>",
        '<div id="action-log"></div>',
        '<button id="send-draft" type="button" class="mk-btn">Insert Draft</button>',
        '<div id="draft-status"></div>',
        "<script>",
        "window.__actions = [];",
        'window.morning.ui.onAction(ev => { window.__actions.push(ev); document.getElementById("action-log").textContent = JSON.stringify(ev); });',
        'document.getElementById("send-draft").addEventListener("click", async () => {',
        '  await window.morning.ui.insertDraft("Draft from aside", { contextRevision: window.morning.context.contextRevision });',
        '  document.getElementById("draft-status").textContent = "inserted";',
        "});",
        "</script></body></html>",
    ].join("");
    const extPkg = {
        manifest: {
            name: "local-kit-k2-ext",
            version: "1.0.0",
            execution: "sandboxed-ui",
            ui: {
                panels: [{ id: "aside", slot: "channel.aside", entry: "aside.html", title: "K2 Helper", channelTypes: ["community-example"] }],
                actions: [{ id: "k2-msg-action", placement: "message.menu", title: "Inspect in Helper", icon: "sparkles", open: "aside", channelTypes: ["community-example"] }],
            },
        },
        files: { "aside.html": Buffer.from(asideHTML).toString("base64") },
    };
    await installClean(request, extPkg);
    const extMountResp = await request.put("/api/v1/plugins/local-kit-k2-ext/mounts", {
        headers: { Authorization: `Bearer ${key}` },
        data: {
            panels: [{ panelID: "aside", slot: "channel.aside", channelTypes: ["community-example"] }],
            actions: [{ actionID: "k2-msg-action", placement: "message.menu" }],
        },
    });
    expect(extMountResp.ok(), await extMountResp.text()).toBeTruthy();

    const child = spawn("go", ["run", "./examples/community-channel"], {
        cwd: repoRoot,
        env: {
            ...process.env,
            MORNING_CHANNEL_ADDRESS: base,
            MORNING_API_KEY: key,
            MORNING_CHANNEL_ACCOUNT_ID: accountID,
        },
        stdio: ["ignore", "pipe", "pipe"],
    });
    let stderrText = "";
    child.stderr?.on("data", (chunk: Buffer) => { stderrText += chunk.toString("utf8"); });

    try {
        let channelID = "";
        await expect.poll(async () => {
            const resp = await request.get("/api/v1/channels", { headers: { Authorization: `Bearer ${key}` } });
            if (!resp.ok()) return "";
            const body = await resp.json() as { data?: { items?: Array<{ id: string; type: string; accountID: string; online: boolean }> } };
            const found = (body.data?.items ?? []).find(c => c.type === "community-example" && c.accountID === accountID && c.online);
            if (!found) return "";
            const detailResp = await request.get(`/api/v1/channels/${found.id}`, { headers: { Authorization: `Bearer ${key}` } });
            if (!detailResp.ok()) return "";
            const detail = await detailResp.json() as { data?: { uiManifest?: { ui?: { sha256?: string } } } };
            if (detail.data?.uiManifest?.ui?.sha256) {
                channelID = found.id;
                return found.id;
            }
            return "";
        }, { timeout: 25_000, message: () => `community-channel did not register online with uiManifest; stderr=${stderrText}` }).not.toBe("");

        await page.setViewportSize({ width: 1280, height: 800 });
        await page.goto("/login");
        await page.getByLabel(/Key|密钥|密码/).first().fill(key);
        await page.getByRole("button", { name: /登录/ }).click();
        await expect(page).not.toHaveURL(/\/login/);

        await page.goto(`/channels/${channelID}`);
        await expect(page.locator("iframe").first()).toHaveAttribute("sandbox", "allow-scripts");
        await expect.poll(() =>
            Boolean(page.frames().find(f => f.parentFrame() && f.url().includes(`/views/channel/${channelID}/`))),
        ).toBe(true);
        const frame = page.frames().find(f => f.parentFrame() && f.url().includes(`/views/channel/${channelID}/`))!;
        await frame.waitForSelector('[data-mk-key="m-1"]');

        await expect(frame.locator("#space-title")).toHaveText("Studio Core");
        await expect(frame.locator("#room-name")).toHaveText("announcements");
        await expect(frame.locator(".thread-pill")).toContainText("Launch checklist");

        const initialMsgMenu = await frame.evaluate(() => {
            const menu = document.getElementById("msg-menu") as MkMenuElement;
            const surf = menu.shadowRoot!.querySelector('[part="surface"]') as HTMLElement;
            const r = surf.getBoundingClientRect();
            return { open: menu.open, hidden: surf.hidden, hasHiddenAttr: surf.hasAttribute("hidden"), width: r.width, height: r.height };
        });
        expect(initialMsgMenu).toEqual({ open: false, hidden: true, hasHiddenAttr: true, width: 0, height: 0 });

        await frame.locator(".thread-pill").click();
        await frame.waitForSelector('[data-mk-key="tm-2"]');
        const threadTa = frame.locator("#thread-composer textarea");
        await threadTa.fill("Live E2E thread reply!");
        await threadTa.press("Enter");
        await expect(frame.locator("#thread-list")).toContainText("Live E2E thread reply!");

        const reactBtn = frame.locator(".react-chip").first();
        const beforeText = await reactBtn.textContent();
        await reactBtn.click();
        await expect(reactBtn).not.toHaveText(beforeText!);

        await frame.locator("#main-composer textarea").click();
        const dropCoords = await page.evaluate(async () => {
            const iframe = document.querySelector('iframe[src*="/views/channel/"]') as HTMLIFrameElement;
            const r = iframe.getBoundingClientRect();
            return { x: r.right - 80, y: r.bottom - 80 };
        });
        await page.evaluate(({ x, y }) => {
            const file = new File(["hello thread drop"], "thread-note.txt", { type: "text/plain" });
            window.dispatchEvent(new CustomEvent("morning:file-drop-handles", { detail: { x, y, files: [file] } }));
        }, dropCoords);
        await expect.poll(() => frame.evaluate(() => ({
            mainFiles: (document.getElementById("main-composer") as MkComposerElement).readyFiles.length,
            threadFiles: (document.getElementById("thread-composer") as MkComposerElement).readyFiles.map(f => f.name),
        }))).toEqual({
            mainFiles: 0,
            threadFiles: ["thread-note.txt"],
        });

        await frame.locator("#thread-composer textarea").click();
        await frame.locator('[data-mk-key="m-1"]').click({ button: "right" });
        await expect.poll(() => frame.evaluate(() => (document.getElementById("msg-menu") as MkMenuElement).open)).toBe(true);
        await frame.locator("#msg-menu").getByRole("menuitem", { name: "Inspect in Helper" }).click();

        await expect.poll(() =>
            Boolean(page.frames().find(f => f.parentFrame() && f.url().includes("/views/plugin/local-kit-k2-ext/aside/"))),
        ).toBe(true);
        const asideFrame = page.frames().find(f => f.parentFrame() && f.url().includes("/views/plugin/local-kit-k2-ext/aside/"))!;
        await expect(asideFrame.locator("#action-log")).toContainText("k2-msg-action");
        await expect(asideFrame.locator("#action-log")).toContainText("m-1");

        await asideFrame.locator("#send-draft").click();
        await expect(asideFrame.locator("#draft-status")).toHaveText("inserted");
        expect(await frame.evaluate(() => ({
            mainVal: (document.getElementById("main-composer") as MkComposerElement).value,
            threadVal: (document.getElementById("thread-composer") as MkComposerElement).value,
        }))).toEqual({
            mainVal: "",
            threadVal: "Draft from aside",
        });

        await frame.getByRole("button", { name: "Design Lab" }).click();
        await expect(frame.locator("#space-title")).toHaveText("Design Lab");
        await expect(frame.locator("#room-name")).toHaveText("design-crit");
    } finally {
        child.kill("SIGTERM");
        await request.post("/api/v1/call", {
            headers: { Authorization: `Bearer ${key}` },
            data: { name: "plugin.control", args: { op: "uninstall", name: "local-kit-k2-ext" } },
        });
    }
});
