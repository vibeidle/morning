import { expect, request, type APIRequestContext } from "@playwright/test";
import { join } from "node:path";
import type { components } from "../src/lib/schema";

type Schemas = components["schemas"];

export const adminLanguageRows = {
  key: "测试凭据",
  storage: { id: "locale-storage", name: "Locale storage" },
  remote: "A $& B $' C $$ D",
  alias: "Locale link",
  provider: { id: "locale-provider", name: "Locale provider" },
  skill: { id: "locale-skill", name: "周报整理", description: "按项目汇总", content: "按项目分组。" },
  tool: { id: "locale_tool", name: "Locale tool" },
};

async function write(api: APIRequestContext, method: "POST" | "PUT", path: string, data: object) {
  const response = await api.fetch(path, { method, data, maxRedirects: 0 });
  expect(response.ok(), `${method} ${path}: HTTP ${response.status()}`).toBe(true);
  const result = await response.json();
  expect(result.code, `${method} ${path}`).toBe("ok");
  return result.data;
}

// The shell Playwright config validates the primary disposable home and origin.
export async function seedAdminLanguageRows() {
  const { SHELL_BASE_URL: baseURL, SHELL_PEER_URL: peerURL, E2E_ADMIN_KEY: key, E2E_PEER_ADMIN_KEY: peerKey, MORNING_HOME: home } = process.env;
  if (!peerURL || !/^http:\/\/127\.0\.0\.1:\d+$/.test(peerURL) || ["5031", "8080"].includes(new URL(peerURL).port) || peerURL === baseURL || !peerKey) {
    throw new Error("The populated admin language sweep requires a second disposable instance (SHELL_PEER_URL and E2E_PEER_ADMIN_KEY)");
  }
  const primary = await request.newContext({ baseURL, extraHTTPHeaders: { Authorization: `Bearer ${key}` } });
  const peer = await request.newContext({ baseURL: peerURL, extraHTTPHeaders: { Authorization: `Bearer ${peerKey}` } });
  try {
    const rows = adminLanguageRows;
    await write(peer, "PUT", "/api/v1/morning", { name: rows.remote });
    const linkKey: Schemas["http.APIKeyResp"] = await write(peer, "POST", "/api/v1/apikeys", { name: "Locale link", morningAccess: true } satisfies Schemas["http.CreateAPIKeyReq"]);
    expect(Boolean(linkKey.key), "peer issued a link key").toBe(true);
    await write(primary, "POST", "/api/v1/remotes", { url: peerURL, key: linkKey.key!, alias: rows.alias } satisfies Schemas["http.AddRemoteReq"]);
    await write(primary, "POST", "/api/v1/apikeys", { name: rows.key, morningAccess: true } satisfies Schemas["http.CreateAPIKeyReq"]);
    await write(primary, "POST", "/api/v1/storages", { ...rows.storage, type: "local", config: { base_path: join(home!, "locale-storage") } as unknown as Record<string, never> } satisfies Schemas["http.CreateStorageReq"]);
    await write(primary, "POST", "/api/v1/modelproviders", { ...rows.provider, preset: "custom-completions", baseURL: "http://127.0.0.1:1/v1", disabled: true } satisfies Schemas["http.CreateModelProviderReq"]);
    await write(primary, "POST", "/api/v1/skills", rows.skill satisfies Schemas["http.CreateSkillReq"]);
    await write(primary, "POST", "/api/v1/tools", {
      ...rows.tool, template: "httptool", config: { method: "GET", url: "http://127.0.0.1:1/", inputSchema: { type: "object", properties: {} }, readOnly: true } as unknown as Record<string, never>,
    } satisfies Schemas["http.CreateToolReq"]);
  } finally {
    await Promise.all([primary.dispose(), peer.dispose()]);
  }
}
