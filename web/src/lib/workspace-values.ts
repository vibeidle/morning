import type { Middleware } from "openapi-fetch";
import { unwrap } from "./api";
import { parseCellJSON } from "./source-json";

export { numberToken, parseCellJSON } from "./source-json";

export const cellText = (value: unknown): string =>
  typeof value === "string" ? value : (JSON.stringify(value) ?? "");

const errors = new WeakMap<Response, unknown>();
const captureError: Middleware = {
  async onResponse({ response }) {
    if (!response.ok && response.headers.get("content-type")?.includes("json")) {
      errors.set(response, parseCellJSON(await response.clone().text()));
    }
  },
};
export const rawResponse = {
  parseAs: "text",
  middleware: [captureError],
} as const satisfies { parseAs: "text"; middleware: Middleware[] };

export async function unwrapWorkspace<T>(
  request: Promise<{ data?: unknown; error?: unknown; response: Response }>,
  decodeText: (source: string) => unknown = parseCellJSON,
): Promise<T> {
  const result = await request;
  return unwrap<T>(Promise.resolve({ ...result, error: errors.get(result.response) ?? result.error }), decodeText);
}
