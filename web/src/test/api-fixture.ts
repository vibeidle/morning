import { defaultPathSerializer, type MiddlewareRequestParams } from "openapi-fetch";
import { afterEach, beforeEach, expect, vi } from "vitest";
import { client } from "@/lib/api";

const unexpected: string[] = [];
const methods = ["GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS", "TRACE"] as const;

export function unexpectedRequest(method: string, path: string): never {
  const message = `Unexpected ${method} ${path}`;
  unexpected.push(message);
  throw new Error(message);
}

export function mockRequest(method: (typeof methods)[number], respond: (path: string, query: Record<string, unknown>) => unknown) {
  return vi.spyOn(client, method).mockImplementation(async (template: string, options?: { params?: MiddlewareRequestParams }) => {
    const params = options?.params;
    return respond(defaultPathSerializer(template, params?.path ?? {}), params?.query ?? {}) as never;
  });
}

beforeEach(() => {
  unexpected.length = 0;
  for (const method of methods) mockRequest(method, (path) => unexpectedRequest(method, path));
});

afterEach(() => expect(unexpected).toEqual([]));

export function replyTo(method: "GET" | "POST", path: string, data: unknown) {
  return mockRequest(method, (requested) => {
    if (requested !== path) return unexpectedRequest(method, requested);
    return { data: { code: "ok", data }, response: new Response(null) };
  });
}
