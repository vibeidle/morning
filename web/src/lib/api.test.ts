import { describe, expect, it } from "vitest";
import { ApiError, assertEnvelopeOK, errorFrom, unwrap } from "./api";

describe("api envelope contract", () => {
  it("unwrap accepts explicit code === 'ok' and returns data", async () => {
    const response = new Response(null, { status: 200 });
    const data = await unwrap<{ id: string }>(
      Promise.resolve({ data: { code: "ok", data: { id: "item_1" } }, response }),
    );
    expect(data).toEqual({ id: "item_1" });
  });

  it("unwrap rejects HTTP 200 with missing, numeric, or non-ok code", async () => {
    const cases: Array<{ name: string; data: unknown; wantCode: string }> = [
      { name: "missing code", data: { data: { id: "1" } }, wantCode: "common.upstream_error" },
      { name: "numeric zero", data: { code: 0, data: { id: "1" } }, wantCode: "common.upstream_error" },
      { name: "non-ok string", data: { code: "common.internal", message: "Unexpected" }, wantCode: "common.internal" },
      { name: "non-object", data: "<html>proxy</html>", wantCode: "common.upstream_error" },
    ];
    for (const tc of cases) {
      const response = new Response(null, { status: 200, statusText: "OK", headers: { "X-Reqid": "req_1" } });
      await expect(unwrap(Promise.resolve({ data: tc.data, response }))).rejects.toMatchObject({
        name: "ApiError",
        status: 200,
        code: tc.wantCode,
        requestID: "req_1",
      });
    }
  });

  it("errorFrom preserves semantic code and filters messageParams to safe scalars", () => {
    const response = new Response(null, { status: 413, statusText: "Payload Too Large", headers: { "X-Reqid": "req_413" } });
    const err = errorFrom(response, {
      code: "file.too_large",
      message: "File exceeds 2147483648 bytes.",
      messageParams: {
        maxBytes: 2147483648,
        unit: "bytes",
        badNaN: Number.NaN,
        badInf: Number.POSITIVE_INFINITY,
        badBool: true,
        badObj: { nested: 1 },
      },
      data: { limit: 2147483648 },
    });
    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(413);
    expect(err.code).toBe("file.too_large");
    expect(err.message).toBe("File exceeds 2147483648 bytes.");
    expect(err.requestID).toBe("req_413");
    expect(err.messageParams).toEqual({ maxBytes: 2147483648, unit: "bytes" });
    expect(err.data).toEqual({ limit: 2147483648 });
  });

  it("assertEnvelopeOK throws ApiError when code !== 'ok' with default envelope error metadata", () => {
    const response = new Response(null, { status: 200, headers: { "X-Reqid": "req_bad" } });
    expect(() => assertEnvelopeOK(response, { data: [] })).toThrow(ApiError);
    try {
      assertEnvelopeOK(response, { data: [] });
    } catch (err) {
      expect(err).toMatchObject({
        name: "ApiError",
        status: 200,
        code: "common.upstream_error",
        message: "Invalid API response envelope.",
        requestID: "req_bad",
      });
    }
  });

  it("unwrap maps decodeText failure to common.upstream_error ApiError", async () => {
    const response = new Response(null, { status: 200, headers: { "X-Reqid": "req_dec" } });
    await expect(
      unwrap(Promise.resolve({ data: "{bad", response }), () => {
        throw new SyntaxError("bad json");
      }),
    ).rejects.toMatchObject({
      name: "ApiError",
      status: 200,
      code: "common.upstream_error",
      message: "Invalid API response envelope.",
      requestID: "req_dec",
    });
  });
});
