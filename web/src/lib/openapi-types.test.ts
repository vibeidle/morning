// @vitest-environment node
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { afterEach, describe, expect, it } from "vitest";

const currentDir = dirname(fileURLToPath(import.meta.url));
const webRoot = resolve(currentDir, "../..");
const scriptPath = join(webRoot, "scripts", "openapi-types.mjs");

const tempDirs: string[] = [];

function makeTempDir(): string {
  const dir = mkdtempSync(join(tmpdir(), "morning-openapi-types-"));
  tempDirs.push(dir);
  return dir;
}

function runCLI(args: string[]) {
  return spawnSync(process.execPath, [scriptPath, ...args], {
    cwd: webRoot,
    encoding: "utf8",
  });
}

function generateFromSpec(spec: unknown): string {
  const dir = makeTempDir();
  const inputPath = join(dir, "openapi.json");
  const outputPath = join(dir, "schema.d.ts");
  writeFileSync(inputPath, JSON.stringify(spec, null, 2), "utf8");
  const result = runCLI([inputPath, "-o", outputPath]);
  expect(result.status, result.stderr).toBe(0);
  return readFileSync(outputPath, "utf8");
}

function assertValidTypeScript(sourceText: string): void {
  const file = ts.createSourceFile("schema.d.ts", sourceText, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
  const parseDiagnostics = (file as unknown as { parseDiagnostics?: ts.Diagnostic[] }).parseDiagnostics ?? [];
  expect(parseDiagnostics.map((d) => ts.flattenDiagnosticMessageText(d.messageText, "\n"))).toEqual([]);
}

afterEach(() => {
  while (tempDirs.length > 0) {
    const dir = tempDirs.pop();
    if (dir) rmSync(dir, { recursive: true, force: true });
  }
});

describe("web/scripts/openapi-types.mjs", () => {
  it("generates valid TypeScript covering all OpenAPI 3.1/3.0 edge cases and contracts", () => {
    const spec = {
      openapi: "3.1.0",
      info: { title: "Edge Cases", version: "1.0.0" },
      paths: {
        "/z/items/{id}/export": {
          post: {
            operationId: "exportItem",
            summary: "Export item",
            description: "Contains closing comment sequence */ and\nsecond line",
            parameters: [
              {
                name: "id",
                in: "path",
                description: "Missing required: true must still be required",
                schema: { type: "string" },
              },
              {
                name: "X-Trace-ID",
                in: "header",
                required: true,
                schema: { type: "string" },
              },
              {
                name: "X-Optional",
                in: "header",
                schema: { type: "integer" },
              },
              {
                name: "limit",
                in: "query",
                schema: { type: "integer" },
              },
            ],
            requestBody: {
              required: false,
              content: {
                "multipart/form-data": {
                  schema: {
                    type: "object",
                    properties: {
                      file: {
                        type: "string",
                        format: "binary",
                        description: "Binary upload stays string",
                      },
                    },
                  },
                },
                "application/octet-stream": {
                  schema: { type: "string", format: "binary" },
                },
              },
            },
            responses: {
              default: {
                description: "Fallback error",
                content: {
                  "application/json": {
                    schema: { $ref: "#/components/schemas/http.ErrorResp" },
                  },
                },
              },
              "404": {
                description: "Not found",
                content: {
                  "application/json": {
                    schema: { $ref: "#/components/schemas/http.ErrorResp" },
                  },
                },
              },
              "200": {
                description: "OK",
                headers: {
                  "Cache-Control": {
                    description: "no-store",
                    schema: { type: "string" },
                  },
                  "X-Call-ID": {
                    required: true,
                    schema: { type: "string" },
                  },
                },
                content: {
                  "application/json": {
                    schema: { $ref: "#/components/schemas/http.ExactItemResp" },
                  },
                },
              },
              "304": {
                description: "Not Modified",
              },
            },
          },
        },
        "/a/health": {
          head: {
            operationId: "headHealth",
            responses: {
              "200": {
                description: "Liveness without content",
              },
            },
          },
          post: {
            operationId: "createRequiredBody",
            requestBody: {
              required: true,
              content: {
                "application/json": {
                  schema: { $ref: "#/components/schemas/http.Composite" },
                },
              },
            },
            responses: {
              "201": {
                description: "Created",
                content: {
                  "application/json": {
                    schema: { $ref: "#/components/schemas/http.OptionalRef" },
                  },
                },
              },
            },
          },
        },
      },
      components: {
        schemas: {
          "http.ErrorResp": {
            type: "object",
            required: ["code"],
            properties: {
              code: { type: "string" },
            },
          },
          "http.ExactItemResp": {
            type: "object",
            additionalProperties: false,
            oneOf: [{ required: ["error"] }, { required: ["row"] }],
            properties: {
              row: {
                type: "object",
                required: ["rowID"],
                properties: { rowID: { type: "string" } },
              },
              error: { $ref: "#/components/schemas/http.ErrorResp" },
            },
          },
          "http.OptionalRef": {
            oneOf: [
              {
                anyOf: [{ type: "string" }, { type: "null" }],
              },
            ],
          },
          "http.Composite": {
            type: "object",
            required: [
              "assumed",
              "emptyObj",
              "values",
              "options",
              "boolEnum",
              "intEnum",
              "emptyStrEnum",
              "constTag",
              "nullable30",
              "typeArray31",
              "merged",
            ],
            properties: {
              assumed: {
                type: "array",
                items: { type: "string", enum: ["fast", "thinking"] },
              },
              emptyObj: {
                description: "Arbitrary JSON value without type",
              },
              values: {
                type: "array",
                items: {},
              },
              options: {
                type: "object",
                additionalProperties: {
                  type: "object",
                  additionalProperties: { type: "string" },
                },
              },
              openMap: {
                type: "object",
                additionalProperties: {},
              },
              closedEmpty: {
                type: "object",
                additionalProperties: false,
              },
              boolEnum: {
                type: "boolean",
                enum: [true],
              },
              intEnum: {
                type: "integer",
                enum: [1, 2],
              },
              emptyStrEnum: {
                type: "string",
                enum: ["", "llm", "decision"],
              },
              constTag: {
                const: "fixed",
              },
              nullable30: {
                type: "string",
                nullable: true,
              },
              typeArray31: {
                type: ["number", "null"],
              },
              merged: {
                allOf: [
                  { $ref: "#/components/schemas/http.ErrorResp" },
                  {
                    type: "object",
                    properties: { extra: { type: "boolean" } },
                  },
                ],
              },
            },
          },
        },
      },
    };

    const output = generateFromSpec(spec);
    assertValidTypeScript(output);

    expect(output.endsWith("\n")).toBe(true);
    expect(output.endsWith("\n\n")).toBe(false);
    expect(output.includes("\r")).toBe(false);
    expect(output).toContain("@generated");
    expect(output).toContain("*\\/");

    expect(output.indexOf('"/a/health":')).toBeLessThan(output.indexOf('"/z/items/{id}/export":'));

    expect(output).toContain("200: {");
    expect(output).toContain("304: {");
    expect(output).toContain("404: {");
    expect(output).toContain("default: {");
    expect(output).not.toContain('"200":');
    expect(output).not.toContain('"404":');
    expect(output).not.toContain('"default":');
    expect(output.indexOf("200: {")).toBeLessThan(output.indexOf("304: {"));
    expect(output.indexOf("304: {")).toBeLessThan(output.indexOf("404: {"));
    expect(output.indexOf("404: {")).toBeLessThan(output.indexOf("default: {"));

    expect(output).toMatch(/path: \{\n\s+\/\*\* @description Missing required: true must still be required \*\/\n\s+id: string;\n\s+\};/);
    expect(output).toMatch(/header: \{\n\s+"X-Trace-ID": string;\n\s+"X-Optional"\?: number;\n\s+\};/);
    expect(output).toMatch(/query\?: \{\n\s+limit\?: number;\n\s+\};/);
    expect(output).toContain("cookie?: never;");

    expect(output).toMatch(/exportItem: \{[\s\S]*?requestBody\?: \{\n\s+content: \{\n\s+"application\/octet-stream": string;\n\s+"multipart\/form-data": \{\n\s+\/\*\* @description Binary upload stays string \*\/\n\s+file\?: string;\n\s+\};\n\s+\};\n\s+\};/);
    expect(output).toMatch(/createRequiredBody: \{[\s\S]*?requestBody: \{\n\s+content: \{\n\s+"application\/json": components\["schemas"\]\["http\.Composite"\];\n\s+\};\n\s+\};/);
    expect(output).toMatch(/headHealth: \{[\s\S]*?requestBody\?: never;[\s\S]*?content\?: never;/);

    expect(output).toContain('"Cache-Control"?: string;');
    expect(output).toContain('"X-Call-ID": string;');
    expect(output).toContain("[name: string]: unknown;");

    expect(output).toMatch(/"http\.ExactItemResp": \{\n\s+error\?: components\["schemas"\]\["http\.ErrorResp"\];\n\s+row\?: \{\n\s+rowID: string;\n\s+\};\n\s+\};/);
    expect(output).toContain('"http.OptionalRef": string | null;');
    expect(output).toContain('assumed: ("fast" | "thinking")[];');
    expect(output).toContain("emptyObj: unknown;");
    expect(output).toContain("values: unknown[];");
    expect(output).toMatch(/options: \{\n\s+\[key: string\]: \{\n\s+\[key: string\]: string;\n\s+\};\n\s+\};/);
    expect(output).toMatch(/openMap\?: \{\n\s+\[key: string\]: unknown;\n\s+\};/);
    expect(output).toContain("closedEmpty?: Record<string, never>;");
    expect(output).toContain("boolEnum: true;");
    expect(output).toContain("intEnum: 1 | 2;");
    expect(output).toContain('emptyStrEnum: "" | "llm" | "decision";');
    expect(output).toContain('constTag: "fixed";');
    expect(output).toContain("nullable30: string | null;");
    expect(output).toContain("typeArray31: number | null;");
    expect(output).toMatch(/merged: components\["schemas"\]\["http\.ErrorResp"\] & \{\n\s+extra\?: boolean;\n\s+\};/);
  });

  it("supports deterministic output and --check without modifying disk on mismatch", () => {
    const dir = makeTempDir();
    const inputPath = join(dir, "openapi.json");
    const outputPath = join(dir, "schema.d.ts");
    const spec = {
      openapi: "3.1.0",
      info: { title: "Check", version: "1.0.0" },
      paths: {
        "/ping": {
          get: {
            operationId: "ping",
            responses: { "200": { description: "OK" } },
          },
        },
      },
      components: { schemas: {} },
    };
    writeFileSync(inputPath, JSON.stringify(spec), "utf8");

    const missingCheck = runCLI([inputPath, "-o", outputPath, "--check"]);
    expect(missingCheck.status).toBe(1);
    expect(missingCheck.stderr).toContain("npm run api:types");

    const firstWrite = runCLI([inputPath, "-o", outputPath]);
    expect(firstWrite.status, firstWrite.stderr).toBe(0);
    const firstBytes = readFileSync(outputPath);

    const passCheck = runCLI([inputPath, "-o", outputPath, "--check"]);
    expect(passCheck.status, passCheck.stderr).toBe(0);

    const secondWrite = runCLI([inputPath, "-o", outputPath]);
    expect(secondWrite.status, secondWrite.stderr).toBe(0);
    expect(readFileSync(outputPath).equals(firstBytes)).toBe(true);

    const stale = "// stale file\n";
    writeFileSync(outputPath, stale, "utf8");
    const mismatchCheck = runCLI([inputPath, "-o", outputPath, "--check"]);
    expect(mismatchCheck.status).toBe(1);
    expect(mismatchCheck.stderr).toContain("npm run api:types");
    expect(readFileSync(outputPath, "utf8")).toBe(stale);
  });

  it.each([
    [
      "unsupported $ref prefix",
      {
        openapi: "3.1.0",
        paths: {},
        components: { schemas: { Broken: { $ref: "#/components/responses/Other" } } },
      },
      /unsupported \$ref/i,
    ],
    [
      "unresolved schema $ref",
      {
        openapi: "3.1.0",
        paths: {},
        components: { schemas: { Broken: { $ref: "#/components/schemas/Missing" } } },
      },
      /unresolved \$ref/i,
    ],
    [
      "unknown schema type",
      {
        openapi: "3.1.0",
        paths: {},
        components: { schemas: { Broken: { type: "decimal" } } },
      },
      /Unsupported schema type: decimal/,
    ],
    [
      "unknown schema type with enum",
      {
        openapi: "3.1.0",
        paths: {},
        components: { schemas: { Broken: { type: "decimal", enum: ["a", "b"] } } },
      },
      /Unsupported schema type: decimal/,
    ],
    [
      "unknown schema type in type array with enum",
      {
        openapi: "3.1.0",
        paths: {},
        components: { schemas: { Broken: { type: ["string", "decimal"], enum: ["a", "b"] } } },
      },
      /Unsupported schema type: decimal/,
    ],
    [
      "unknown schema type in type array",
      {
        openapi: "3.1.0",
        paths: {},
        components: { schemas: { Broken: { type: ["string", "decimal"] } } },
      },
      /Unsupported schema type: decimal/,
    ],
    [
      "unknown schema type with oneOf",
      {
        openapi: "3.1.0",
        paths: {},
        components: { schemas: { Broken: { type: "decimal", oneOf: [{ type: "string" }] } } },
      },
      /Unsupported schema type: decimal/,
    ],
    [
      "missing operationId",
      {
        openapi: "3.1.0",
        paths: { "/x": { get: { responses: { "200": { description: "OK" } } } } },
        components: { schemas: {} },
      },
      /missing operationId/i,
    ],
    [
      "duplicate operationId",
      {
        openapi: "3.1.0",
        paths: {
          "/a": { get: { operationId: "dup", responses: { "200": { description: "OK" } } } },
          "/b": { post: { operationId: "dup", responses: { "200": { description: "OK" } } } },
        },
        components: { schemas: {} },
      },
      /duplicate operationId/i,
    ],
  ])("fails fast on %s", (_label, spec, pattern) => {
    const dir = makeTempDir();
    const inputPath = join(dir, "bad.json");
    const outputPath = join(dir, "out.d.ts");
    writeFileSync(inputPath, JSON.stringify(spec), "utf8");
    const res = runCLI([inputPath, "-o", outputPath]);
    expect(res.status).toBe(1);
    expect(res.stderr).toMatch(pattern);

    const checkRes = runCLI([inputPath, "-o", outputPath, "--check"]);
    expect(checkRes.status).toBe(1);
    expect(checkRes.stderr).toMatch(pattern);
  });
});
