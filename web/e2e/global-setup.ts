import { expect } from "@playwright/test";
import { ADMIN_KEY, BASE_URL, MODEL_URL, TEST_SOURCE_URL } from "./env";

/** waitFor polls a readiness probe with a deadline instead of sleeping for a fixed time. */
async function waitFor(check: () => Promise<boolean>, label: string, timeout = 30_000) {
  await expect.poll(async () => {
    try { return await check(); } catch { return false; }
  }, { message: label, timeout }).toBe(true);
}

/** adminCookie logs in the throwaway admin over the same cookie flow the specs use. */
async function adminCookie(): Promise<string> {
  const response = await fetch(`${BASE_URL}/api/v1/login`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Origin: BASE_URL },
    body: JSON.stringify({ key: ADMIN_KEY }),
  });
  if (!response.ok) throw new Error(`E2E login failed: ${response.status} ${await response.text()}`);
  const headers = response.headers as unknown as { getSetCookie?: () => string[]; get: (name: string) => string | null };
  const values = headers.getSetCookie?.() ?? [headers.get("set-cookie") ?? ""];
  const cookie = values.map((value) => value.split(";")[0]).filter(Boolean).join("; ");
  if (!cookie) throw new Error("E2E login returned no session cookie");
  return cookie;
}

/**
 * globalSetup prepares the stack scripts/web-e2e.sh already started: the real morning image runs
 * as one Compose project, the fake model, the test-only Channel source and this runner as another.
 * Nothing is spawned or torn down here; the script owns both projects' lifecycle. The first full
 * sync creates the conversation used by the message path.
 */
export default async function globalSetup() {
  await waitFor(async () => (await fetch(`${BASE_URL}/health`)).ok, "morning /health");
  const cookie = await adminCookie();
  await waitFor(async () => (await fetch(`${TEST_SOURCE_URL}/health`)).ok, "testsource /health");

  const read = async (pathname: string) => {
    const response = await fetch(`${BASE_URL}${pathname}`, { headers: { Cookie: cookie } });
    if (!response.ok) return undefined;
    return response.json();
  };
  let channelID = "";
  await waitFor(async () => {
    const body = await read("/api/v1/channels");
    const item = body?.data?.items?.find((c: { type: string; displayName: string; online: boolean }) => c.type === "mock" && c.displayName === "Example Channel" && c.online);
    channelID = item?.id ?? "";
    return !!channelID;
  }, "testsource channel online");
  await waitFor(async () => {
    const groups = await read(`/api/v1/channels/${channelID}/groups`);
    return groups?.data?.items?.some((item: { id: string }) => item.id === "room/main");
  }, "testsource directory sync");

  const configure = async (method: string, path: string, data: unknown) => {
    const response = await fetch(`${BASE_URL}/api/v1/${path}`, {
      method, headers: { Cookie: cookie, Origin: BASE_URL, "Content-Type": "application/json" },
      body: JSON.stringify(data),
    });
    if (!response.ok) throw new Error(`E2E model setup: ${response.status} ${await response.text()}`);
  };
  await configure("POST", "modelproviders", {
    id: "e2e_fake", name: "E2E Fake", preset: "custom-responses", baseURL: MODEL_URL,
    models: [{ modelID: "e2e-model", name: "E2E Model", kind: "llm", contextWindow: 32768, toolCalling: true, streaming: true }],
  });
  await configure("PUT", "settings", { defaultModelID: "e2e-model" });
  console.log(`E2E stack ready: ${BASE_URL}`);
}
