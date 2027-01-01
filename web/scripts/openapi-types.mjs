import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = dirname(fileURLToPath(import.meta.url));
const webRoot = resolve(__dirname, "..");
const defaultInputPath = resolve(webRoot, "../internal/morning/docs/openapi.json");
const defaultOutputPath = resolve(webRoot, "src/lib/schema.d.ts");

const HTTP_METHODS = ["get", "put", "post", "delete", "options", "head", "patch", "trace"];
const PARAM_LOCATIONS = ["query", "header", "path", "cookie"];
const KNOWN_TYPES = new Set(["string", "integer", "number", "boolean", "null", "array", "object"]);
const IDENTIFIER_RE = /^[A-Za-z_$][A-Za-z0-9_$]*$/;
const DIGITS_RE = /^\d+$/;
const SCHEMA_REF_PREFIX = "#/components/schemas/";
const REQUIRED_ONLY_KEYS = new Set(["required", "description", "title", "summary"]);
const INDENT_UNIT = "    ";

function indentStr(level) {
  return INDENT_UNIT.repeat(level);
}

function compareCodePoint(a, b) {
  return a < b ? -1 : a > b ? 1 : 0;
}

function sortedKeys(obj) {
  return Object.keys(obj).sort(compareCodePoint);
}

function formatPropKey(key) {
  return IDENTIFIER_RE.test(key) ? key : JSON.stringify(key);
}

function formatStatusKey(code) {
  if (DIGITS_RE.test(code) || code === "default") return code;
  return JSON.stringify(code);
}

function compareStatusCodes(a, b) {
  const aNum = DIGITS_RE.test(a);
  const bNum = DIGITS_RE.test(b);
  if (aNum && bNum) return Number(a) - Number(b);
  if (aNum) return -1;
  if (bNum) return 1;
  return compareCodePoint(a, b);
}

function escapeComment(text) {
  return String(text).replaceAll("\r\n", "\n").replaceAll("\r", "\n").replaceAll("*/", "*\\/");
}

function formatJSDoc(level, { summary, description } = {}) {
  const cleanSummary = typeof summary === "string" && summary.length > 0 ? escapeComment(summary) : "";
  const cleanDesc = typeof description === "string" && description.length > 0 ? escapeComment(description) : "";
  if (!cleanSummary && !cleanDesc) return "";

  const pad = indentStr(level);
  if (!cleanSummary && !cleanDesc.includes("\n")) {
    return `${pad}/** @description ${cleanDesc} */\n`;
  }

  const lines = [`${pad}/**`];
  if (cleanSummary) {
    for (const line of cleanSummary.split("\n")) {
      lines.push(line.length > 0 ? `${pad} * ${line}` : `${pad} *`);
    }
  }
  if (cleanDesc) {
    const descLines = cleanDesc.split("\n");
    lines.push(descLines[0].length > 0 ? `${pad} * @description ${descLines[0]}` : `${pad} * @description`);
    for (let i = 1; i < descLines.length; i += 1) {
      lines.push(descLines[i].length > 0 ? `${pad} * ${descLines[i]}` : `${pad} *`);
    }
  }
  lines.push(`${pad} */`);
  return `${lines.join("\n")}\n`;
}

function decodePointerSegment(segment) {
  return segment.replaceAll("~1", "/").replaceAll("~0", "~");
}

function resolveSchemaRef(ref, ctx) {
  if (!ref.startsWith(SCHEMA_REF_PREFIX)) {
    throw new Error(`Unsupported $ref: ${ref}`);
  }
  const rawName = ref.slice(SCHEMA_REF_PREFIX.length);
  const name = decodePointerSegment(rawName);
  if (!Object.hasOwn(ctx.schemas, name)) {
    throw new Error(`Unresolved $ref: ${ref}`);
  }
  return `components["schemas"][${JSON.stringify(name)}]`;
}

function isPlainObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function isRequiredOnlyBranch(branch) {
  if (!isPlainObject(branch) || !Array.isArray(branch.required)) return false;
  for (const key of Object.keys(branch)) {
    if (!REQUIRED_ONLY_KEYS.has(key)) return false;
  }
  return true;
}

function renderLiteralValue(value) {
  if (value === null || typeof value === "string" || typeof value === "number" || typeof value === "boolean") {
    return JSON.stringify(value);
  }
  if (Array.isArray(value)) {
    return `[${value.map(renderLiteralValue).join(", ")}]`;
  }
  if (isPlainObject(value)) {
    const entries = sortedKeys(value).map((k) => `${formatPropKey(k)}: ${renderLiteralValue(value[k])}`);
    return `{ ${entries.join("; ")} }`;
  }
  return "unknown";
}

function applyNullable(rendered, schema) {
  if (schema.nullable !== true || rendered.code === "null") return rendered;
  const base = rendered.prec === "intersection" ? `(${rendered.code})` : rendered.code;
  return { code: `${base} | null`, prec: "union" };
}

function renderObjectSchema(schema, level, ctx) {
  const props = isPlainObject(schema.properties) ? schema.properties : null;
  const propKeys = props ? sortedKeys(props) : [];
  const addl = schema.additionalProperties;
  const pad = indentStr(level);
  const innerPad = indentStr(level + 1);

  if (propKeys.length === 0) {
    if (addl === false) {
      return { code: "Record<string, never>", prec: "atom" };
    }
    const valueType = isPlainObject(addl) ? renderSchema(addl, level + 1, ctx).code : "unknown";
    return {
      code: `{\n${innerPad}[key: string]: ${valueType};\n${pad}}`,
      prec: "atom",
    };
  }

  const requiredSet = new Set(Array.isArray(schema.required) ? schema.required : []);
  const lines = [];
  for (const propName of propKeys) {
    const propSchema = props[propName];
    const doc = isPlainObject(propSchema)
      ? formatJSDoc(level + 1, { summary: propSchema.summary, description: propSchema.description })
      : "";
    const optional = requiredSet.has(propName) ? "" : "?";
    const renderedProp = renderSchema(propSchema, level + 1, ctx);
    lines.push(`${doc}${innerPad}${formatPropKey(propName)}${optional}: ${renderedProp.code};`);
  }

  if (addl === true) {
    lines.push(`${innerPad}[key: string]: unknown;`);
  } else if (isPlainObject(addl)) {
    const valueType = renderSchema(addl, level + 1, ctx).code;
    lines.push(`${innerPad}[key: string]: ${valueType};`);
  }

  return {
    code: `{\n${lines.join("\n")}\n${pad}}`,
    prec: "atom",
  };
}

function validateSchemaType(type) {
  if (type === undefined) return;
  if (Array.isArray(type)) {
    for (const item of type) {
      if (typeof item !== "string" || !KNOWN_TYPES.has(item)) {
        throw new Error(`Unsupported schema type: ${String(item)}`);
      }
    }
    return;
  }
  if (typeof type !== "string" || !KNOWN_TYPES.has(type)) {
    throw new Error(`Unsupported schema type: ${String(type)}`);
  }
}

function renderSchema(schema, level, ctx) {
  if (!isPlainObject(schema)) {
    return { code: "unknown", prec: "atom" };
  }

  validateSchemaType(schema.type);

  if (typeof schema.$ref === "string") {
    return applyNullable({ code: resolveSchemaRef(schema.$ref, ctx), prec: "atom" }, schema);
  }

  if (Object.hasOwn(schema, "const")) {
    return applyNullable({ code: renderLiteralValue(schema.const), prec: "atom" }, schema);
  }

  if (Array.isArray(schema.enum)) {
    if (schema.enum.length === 0) {
      return { code: "never", prec: "atom" };
    }
    const literals = schema.enum.map(renderLiteralValue);
    const hasNullType = Array.isArray(schema.type) && schema.type.includes("null");
    if ((schema.nullable === true || hasNullType) && !literals.includes("null")) {
      literals.push("null");
    }
    return literals.length === 1
      ? { code: literals[0], prec: "atom" }
      : { code: literals.join(" | "), prec: "union" };
  }

  const hasObjectShape = isPlainObject(schema.properties) || schema.additionalProperties !== undefined;

  if (Array.isArray(schema.allOf)) {
    const members = schema.allOf.map((branch) => renderSchema(branch, level, ctx));
    if (hasObjectShape) {
      members.push(renderObjectSchema(schema, level, ctx));
    }
    if (members.length === 0) return { code: "unknown", prec: "atom" };
    if (members.length === 1) return applyNullable(members[0], schema);
    const joined = members.map((m) => (m.prec === "union" ? `(${m.code})` : m.code)).join(" & ");
    return applyNullable({ code: joined, prec: "intersection" }, schema);
  }

  if (Array.isArray(schema.oneOf) || Array.isArray(schema.anyOf)) {
    const branches = Array.isArray(schema.oneOf) ? schema.oneOf : schema.anyOf;
    if (hasObjectShape) {
      const baseObject = renderObjectSchema(schema, level, ctx);
      const typedBranches = branches.filter((branch) => !isRequiredOnlyBranch(branch));
      if (typedBranches.length === 0) {
        return applyNullable(baseObject, schema);
      }
      const renderedBranches = typedBranches.map((branch) => renderSchema(branch, level, ctx));
      const unionCode = renderedBranches.length === 1
        ? renderedBranches[0].code
        : `(${renderedBranches.map((b) => b.code).join(" | ")})`;
      return applyNullable({ code: `${baseObject.code} & ${unionCode}`, prec: "intersection" }, schema);
    }
    if (branches.length === 0) return { code: "never", prec: "atom" };
    if (branches.length === 1) return applyNullable(renderSchema(branches[0], level, ctx), schema);
    const renderedBranches = branches.map((branch) => renderSchema(branch, level, ctx));
    return applyNullable({ code: renderedBranches.map((b) => b.code).join(" | "), prec: "union" }, schema);
  }

  if (Array.isArray(schema.type)) {
    if (schema.type.length === 0) return { code: "never", prec: "atom" };
    const variants = [];
    for (const t of schema.type) {
      const subSchema = { ...schema, type: t };
      delete subSchema.nullable;
      variants.push(renderSchema(subSchema, level, ctx));
    }
    const result = variants.length === 1
      ? variants[0]
      : { code: variants.map((v) => v.code).join(" | "), prec: "union" };
    return applyNullable(result, schema);
  }

  if (schema.type !== undefined) {
    switch (schema.type) {
      case "string":
        return applyNullable({ code: "string", prec: "atom" }, schema);
      case "integer":
      case "number":
        return applyNullable({ code: "number", prec: "atom" }, schema);
      case "boolean":
        return applyNullable({ code: "boolean", prec: "atom" }, schema);
      case "null":
        return { code: "null", prec: "atom" };
      case "array": {
        if (schema.items === undefined) {
          return applyNullable({ code: "unknown[]", prec: "atom" }, schema);
        }
        const item = renderSchema(schema.items, level, ctx);
        const itemCode = item.prec === "union" || item.prec === "intersection" ? `(${item.code})` : item.code;
        return applyNullable({ code: `${itemCode}[]`, prec: "atom" }, schema);
      }
      case "object":
        return applyNullable(renderObjectSchema(schema, level, ctx), schema);
    }
  }

  if (schema.items !== undefined) {
    const item = renderSchema(schema.items, level, ctx);
    const itemCode = item.prec === "union" || item.prec === "intersection" ? `(${item.code})` : item.code;
    return applyNullable({ code: `${itemCode}[]`, prec: "atom" }, schema);
  }

  if (hasObjectShape) {
    return applyNullable(renderObjectSchema(schema, level, ctx), schema);
  }

  return applyNullable({ code: "unknown", prec: "atom" }, schema);
}

function mergeParameters(pathParams, opParams) {
  const merged = [];
  const indexByKey = new Map();
  for (const list of [pathParams, opParams]) {
    if (!Array.isArray(list)) continue;
    for (const param of list) {
      if (!isPlainObject(param)) {
        throw new Error("Invalid parameter entry: expected object");
      }
      if (typeof param.$ref === "string") {
        throw new Error(`Unsupported $ref in parameter: ${param.$ref}`);
      }
      if (typeof param.name !== "string" || param.name.length === 0) {
        throw new Error("Parameter is missing name");
      }
      if (!PARAM_LOCATIONS.includes(param.in)) {
        throw new Error(`Unsupported parameter location "${String(param.in)}" for "${param.name}"`);
      }
      const key = `${param.in}:${param.name}`;
      if (indexByKey.has(key)) {
        merged[indexByKey.get(key)] = param;
      } else {
        indexByKey.set(key, merged.length);
        merged.push(param);
      }
    }
  }
  return merged;
}

function renderParametersBlock(params, level, ctx) {
  const byLoc = { query: [], header: [], path: [], cookie: [] };
  for (const param of params) {
    byLoc[param.in].push(param);
  }

  const pad = indentStr(level);
  const innerPad = indentStr(level + 1);
  const fieldPad = indentStr(level + 2);
  const lines = [`${pad}parameters: {`];

  for (const loc of PARAM_LOCATIONS) {
    const group = byLoc[loc];
    if (group.length === 0) {
      lines.push(`${innerPad}${loc}?: never;`);
      continue;
    }
    const groupRequired = loc === "path" || group.some((p) => p.required === true);
    lines.push(`${innerPad}${loc}${groupRequired ? "" : "?"}: {`);
    for (const param of group) {
      const doc = formatJSDoc(level + 2, { description: param.description });
      const required = loc === "path" || param.required === true;
      const typeCode = renderSchema(param.schema, level + 2, ctx).code;
      lines.push(`${doc}${fieldPad}${formatPropKey(param.name)}${required ? "" : "?"}: ${typeCode};`);
    }
    lines.push(`${innerPad}};`);
  }

  lines.push(`${pad}};`);
  return lines.join("\n");
}

function renderRequestBodyBlock(requestBody, level, ctx) {
  const pad = indentStr(level);
  if (!requestBody) {
    return `${pad}requestBody?: never;`;
  }
  if (!isPlainObject(requestBody)) {
    throw new Error("Invalid requestBody: expected object");
  }
  if (typeof requestBody.$ref === "string") {
    throw new Error(`Unsupported $ref in requestBody: ${requestBody.$ref}`);
  }

  const innerPad = indentStr(level + 1);
  const mediaPad = indentStr(level + 2);
  const doc = formatJSDoc(level, { description: requestBody.description });
  const required = requestBody.required === true;
  const content = isPlainObject(requestBody.content) ? requestBody.content : {};
  const mediaTypes = sortedKeys(content);

  const lines = [`${doc}${pad}requestBody${required ? "" : "?"}: {`];
  if (mediaTypes.length === 0) {
    lines.push(`${innerPad}content?: never;`);
  } else {
    lines.push(`${innerPad}content: {`);
    for (const mediaType of mediaTypes) {
      const mediaObj = content[mediaType];
      const schemaCode = isPlainObject(mediaObj) ? renderSchema(mediaObj.schema, level + 2, ctx).code : "unknown";
      lines.push(`${mediaPad}${JSON.stringify(mediaType)}: ${schemaCode};`);
    }
    lines.push(`${innerPad}};`);
  }
  lines.push(`${pad}};`);
  return lines.join("\n");
}

function renderResponsesBlock(responses, level, ctx) {
  const pad = indentStr(level);
  const codePad = indentStr(level + 1);
  const propPad = indentStr(level + 2);
  const itemPad = indentStr(level + 3);
  const entries = isPlainObject(responses) ? Object.keys(responses).sort(compareStatusCodes) : [];

  if (entries.length === 0) {
    return `${pad}responses: Record<string, never>;`;
  }

  const lines = [`${pad}responses: {`];
  for (const statusCode of entries) {
    const resp = responses[statusCode];
    if (!isPlainObject(resp)) {
      throw new Error(`Invalid response object for status ${statusCode}`);
    }
    if (typeof resp.$ref === "string") {
      throw new Error(`Unsupported $ref in response ${statusCode}: ${resp.$ref}`);
    }

    const doc = formatJSDoc(level + 1, { description: resp.description });
    lines.push(`${doc}${codePad}${formatStatusKey(statusCode)}: {`);

    lines.push(`${propPad}headers: {`);
    const headers = isPlainObject(resp.headers) ? resp.headers : null;
    if (headers) {
      for (const headerName of sortedKeys(headers)) {
        const headerObj = headers[headerName];
        if (isPlainObject(headerObj) && typeof headerObj.$ref === "string") {
          throw new Error(`Unsupported $ref in response header ${headerName}: ${headerObj.$ref}`);
        }
        const headerDoc = isPlainObject(headerObj)
          ? formatJSDoc(level + 3, { description: headerObj.description })
          : "";
        const required = isPlainObject(headerObj) && headerObj.required === true;
        const headerType = isPlainObject(headerObj) ? renderSchema(headerObj.schema, level + 3, ctx).code : "unknown";
        lines.push(`${headerDoc}${itemPad}${formatPropKey(headerName)}${required ? "" : "?"}: ${headerType};`);
      }
    }
    lines.push(`${itemPad}[name: string]: unknown;`);
    lines.push(`${propPad}};`);

    const content = isPlainObject(resp.content) ? resp.content : null;
    const mediaTypes = content ? sortedKeys(content) : [];
    if (mediaTypes.length === 0) {
      lines.push(`${propPad}content?: never;`);
    } else {
      lines.push(`${propPad}content: {`);
      for (const mediaType of mediaTypes) {
        const mediaObj = content[mediaType];
        const schemaCode = isPlainObject(mediaObj) ? renderSchema(mediaObj.schema, level + 3, ctx).code : "unknown";
        lines.push(`${itemPad}${JSON.stringify(mediaType)}: ${schemaCode};`);
      }
      lines.push(`${propPad}};`);
    }
    lines.push(`${codePad}};`);
  }
  lines.push(`${pad}};`);
  return lines.join("\n");
}

export function generateOpenAPITypes(spec) {
  if (!isPlainObject(spec)) {
    throw new Error("OpenAPI specification must be a JSON object");
  }

  const schemas = isPlainObject(spec.components?.schemas) ? spec.components.schemas : {};
  const paths = isPlainObject(spec.paths) ? spec.paths : {};
  const ctx = { schemas };

  const seenOpIds = new Set();
  const operationsList = [];
  const pathLines = [];

  for (const pathKey of sortedKeys(paths)) {
    const pathItem = paths[pathKey];
    if (!isPlainObject(pathItem)) {
      throw new Error(`Invalid path item for ${pathKey}`);
    }
    if (typeof pathItem.$ref === "string") {
      throw new Error(`Unsupported $ref in path item ${pathKey}: ${pathItem.$ref}`);
    }

    const pathParams = mergeParameters(pathItem.parameters, undefined);
    const entryLines = [`${indentStr(1)}${JSON.stringify(pathKey)}: {`];
    entryLines.push(renderParametersBlock(pathParams, 2, ctx));

    for (const method of HTTP_METHODS) {
      const op = pathItem[method];
      if (!op) {
        entryLines.push(`${indentStr(2)}${method}?: never;`);
        continue;
      }
      if (!isPlainObject(op)) {
        throw new Error(`Invalid operation object for ${method.toUpperCase()} ${pathKey}`);
      }
      if (typeof op.operationId !== "string" || op.operationId.length === 0) {
        throw new Error(`Missing operationId for ${method.toUpperCase()} ${pathKey}`);
      }
      if (seenOpIds.has(op.operationId)) {
        throw new Error(`Duplicate operationId "${op.operationId}" at ${method.toUpperCase()} ${pathKey}`);
      }
      seenOpIds.add(op.operationId);

      const opDoc = formatJSDoc(2, { summary: op.summary, description: op.description });
      entryLines.push(`${opDoc}${indentStr(2)}${method}: operations[${JSON.stringify(op.operationId)}];`);
      operationsList.push({
        id: op.operationId,
        op,
        params: mergeParameters(pathItem.parameters, op.parameters),
      });
    }

    entryLines.push(`${indentStr(1)}};`);
    pathLines.push(entryLines.join("\n"));
  }

  const schemaKeys = sortedKeys(schemas);
  const schemaLines = [];
  for (const schemaName of schemaKeys) {
    const schema = schemas[schemaName];
    const doc = isPlainObject(schema)
      ? formatJSDoc(2, { summary: schema.summary, description: schema.description })
      : "";
    const rendered = renderSchema(schema, 2, ctx);
    schemaLines.push(`${doc}${indentStr(2)}${JSON.stringify(schemaName)}: ${rendered.code};`);
  }

  const opLines = [];
  for (const entry of operationsList) {
    const lines = [`${indentStr(1)}${formatPropKey(entry.id)}: {`];
    lines.push(renderParametersBlock(entry.params, 2, ctx));
    lines.push(renderRequestBodyBlock(entry.op.requestBody, 2, ctx));
    lines.push(renderResponsesBlock(entry.op.responses, 2, ctx));
    lines.push(`${indentStr(1)}};`);
    opLines.push(lines.join("\n"));
  }

  const parts = [
    "/**",
    " * @generated",
    " * This file was auto-generated from internal/morning/docs/openapi.json.",
    " * Do not make direct changes to the file.",
    " */",
    "",
    pathLines.length > 0 ? `export interface paths {\n${pathLines.join("\n")}\n}` : "export interface paths {}",
    "export type webhooks = Record<string, never>;",
    "export interface components {",
    schemaLines.length > 0
      ? `${indentStr(1)}schemas: {\n${schemaLines.join("\n")}\n${indentStr(1)}};`
      : `${indentStr(1)}schemas: Record<string, never>;`,
    `${indentStr(1)}responses: never;`,
    `${indentStr(1)}parameters: never;`,
    `${indentStr(1)}requestBodies: never;`,
    `${indentStr(1)}headers: never;`,
    `${indentStr(1)}pathItems: never;`,
    "}",
    "export type $defs = Record<string, never>;",
    opLines.length > 0 ? `export interface operations {\n${opLines.join("\n")}\n}` : "export interface operations {}",
  ];

  return `${parts.join("\n")}\n`;
}

function firstDiffSummary(expectedText, actualText) {
  const expectedLines = expectedText.split("\n");
  const actualLines = actualText.split("\n");
  const limit = Math.max(expectedLines.length, actualLines.length);
  for (let i = 0; i < limit; i += 1) {
    if (expectedLines[i] !== actualLines[i]) {
      return `first difference at line ${i + 1}:\n  expected: ${JSON.stringify(expectedLines[i] ?? "<EOF>")}\n  actual:   ${JSON.stringify(actualLines[i] ?? "<EOF>")}`;
    }
  }
  return "byte content differs";
}

function parseArgs(argv) {
  let inputPath = null;
  let outputPath = null;
  let check = false;

  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "--check") {
      check = true;
    } else if (arg === "-o" || arg === "--output") {
      if (i + 1 >= argv.length) {
        throw new Error(`Missing value for ${arg}`);
      }
      outputPath = resolve(process.cwd(), argv[i + 1]);
      i += 1;
    } else if (arg.startsWith("-")) {
      throw new Error(`Unknown option: ${arg}`);
    } else if (inputPath === null) {
      inputPath = resolve(process.cwd(), arg);
    } else {
      throw new Error(`Unexpected positional argument: ${arg}`);
    }
  }

  return {
    inputPath: inputPath ?? defaultInputPath,
    outputPath: outputPath ?? defaultOutputPath,
    check,
  };
}

export function runCLI(argv = process.argv.slice(2)) {
  const { inputPath, outputPath, check } = parseArgs(argv);
  const spec = JSON.parse(readFileSync(inputPath, "utf8"));
  const generated = generateOpenAPITypes(spec);
  const nextBytes = Buffer.from(generated, "utf8");

  if (check) {
    if (!existsSync(outputPath)) {
      console.error(`OpenAPI types file is missing: ${outputPath}\nRun: cd web && npm run api:types`);
      return 1;
    }
    const existingBytes = readFileSync(outputPath);
    if (!existingBytes.equals(nextBytes)) {
      const diff = firstDiffSummary(generated, existingBytes.toString("utf8"));
      console.error(`OpenAPI types are out of date (${outputPath}): ${diff}\nRun: cd web && npm run api:types`);
      return 1;
    }
    return 0;
  }

  if (existsSync(outputPath) && readFileSync(outputPath).equals(nextBytes)) {
    return 0;
  }
  mkdirSync(dirname(outputPath), { recursive: true });
  writeFileSync(outputPath, nextBytes);
  return 0;
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    process.exitCode = runCLI();
  } catch (err) {
    console.error(`openapi-types error: ${err instanceof Error ? err.message : String(err)}`);
    process.exitCode = 1;
  }
}
