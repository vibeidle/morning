// @vitest-environment node
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { expect, it } from "vitest";
import { adminSystemChinese, adminSystemEnglish } from "./admin-system";
import { adminAPIKeysChinese, adminAPIKeysEnglish } from "./admin-apikeys";
import { adminStorageChinese, adminStorageEnglish } from "./admin-storage";
import { remotesChinese, remotesEnglish } from "./remotes";
import { sharedChinese, sharedEnglish } from "./shared";
import { pluginsEnglish, pluginsChinese } from "./plugins";
import { libraryChinese, libraryEnglish } from "./library";
import { mcpChinese, mcpEnglish } from "./mcp";
import { modelsChinese, modelsEnglish } from "./models";
import { skillsChinese, skillsEnglish } from "./skills";
import { toolsChinese, toolsEnglish } from "./tools";
import { agentSessionChinese, agentSessionEnglish } from "./agent-session";
import { assistantChinese, assistantEnglish } from "./assistant";
import { automationsChinese, automationsEnglish } from "./automations";
import { botsChinese, botsEnglish } from "./bots";
import { channelsChinese, channelsEnglish } from "./channels";
import { chatChinese, chatEnglish } from "./chat";
import { conversationChinese, conversationEnglish } from "./conversation";
import { entitiesChinese, entitiesEnglish } from "./entities";
import { errorsChinese, errorsEnglish } from "./errors";
import { eventsChinese, eventsEnglish } from "./events";
import { filesChinese, filesEnglish } from "./files";
import { messageChinese, messageEnglish } from "./message";
import { notificationsChinese, notificationsEnglish } from "./notifications";
import { operationsControlsChinese, operationsControlsEnglish } from "./operations-controls";
import { outboxChinese, outboxEnglish } from "./outbox";
import { runsChinese, runsEnglish } from "./runs";
import { webhooksChinese, webhooksEnglish } from "./webhooks";
import { workbenchChinese, workbenchEnglish } from "./workbench";

function contract(value: unknown): unknown {
  if (typeof value === "string") return [...value.matchAll(/\{([^{}]+)\}/g)].map(match => match[1]).sort();
  if (typeof value === "function") return { arguments: value.length };
  if (Array.isArray(value)) return value.map(contract);
  if (typeof value === "object" && value !== null) return Object.fromEntries(Object.entries(value).map(([key, child]) => [key, contract(child)]));
  return typeof value;
}

type CatalogUsage = {
  keys: Set<string>;
  used: Set<string>;
  types: Set<ts.Type>;
};

const lookupFunctionNames = new Set(["wt", "shellText", "tableText", "pt", "nt", "fieldTerm", "tableFieldTerm"]);
const nonCatalogLocaleFiles = new Set(["errors.ts", "format-message.ts", "locale-state.ts", "localized-error.ts"]);

function isProductionSource(srcDir: string, filePath: string): boolean {
  const rel = path.relative(srcDir, path.resolve(filePath)).split(path.sep).join("/");
  if (rel.startsWith("..") || rel.startsWith("locales/") || rel.startsWith("test/")) return false;
  if (/\.(?:test|spec|typecheck)\.(?:ts|tsx)$/.test(rel) || rel.endsWith(".d.ts")) return false;
  return true;
}

function stringLiteralsOf(type: ts.Type | undefined): string[] {
  if (!type) return [];
  if (type.isStringLiteral()) return [type.value];
  if (type.isUnion()) return type.types.flatMap((member) => (member.isStringLiteral() ? [member.value] : []));
  return [];
}

function resolveAlias(checker: ts.TypeChecker, symbol: ts.Symbol | undefined): ts.Symbol | undefined {
  if (!symbol) return undefined;
  return symbol.flags & ts.SymbolFlags.Alias ? checker.getAliasedSymbol(symbol) : symbol;
}

function propertyNameText(name: ts.PropertyName): string | undefined {
  if (ts.isIdentifier(name) || ts.isStringLiteral(name) || ts.isNumericLiteral(name)) return name.text;
  return undefined;
}

function findOrphanLocaleKeys(): string[] {
  const localesDir = path.dirname(fileURLToPath(import.meta.url));
  const srcDir = path.resolve(localesDir, "..");
  const webDir = path.resolve(srcDir, "..");
  const configPath = path.join(webDir, "tsconfig.json");
  const configFile = ts.readConfigFile(configPath, ts.sys.readFile);
  const parsed = ts.parseJsonConfigFileContent(configFile.config, ts.sys, webDir);

  const programFiles = parsed.fileNames.filter((filePath) => {
    const rel = path.relative(srcDir, path.resolve(filePath)).split(path.sep).join("/");
    if (rel.startsWith("locales/")) return !rel.endsWith(".test.ts");
    return isProductionSource(srcDir, filePath) || rel === "lib/schema.d.ts";
  });

  const program = ts.createProgram(programFiles, parsed.options);
  const checker = program.getTypeChecker();

  const localeFiles = fs
    .readdirSync(localesDir)
    .filter((file) => file.endsWith(".ts") && !file.endsWith(".test.ts") && !nonCatalogLocaleFiles.has(file))
    .sort();

  const catalogMap = new Map<string, CatalogUsage>();
  const lookupSymbols = new Map<ts.Symbol, string>();

  for (const localeFile of localeFiles) {
    const fullPath = path.join(localesDir, localeFile);
    const sourceFile = program.getSourceFile(fullPath);
    if (!sourceFile) continue;

    const keys = new Set<string>();
    const types = new Set<ts.Type>();

    const scanDecls = (node: ts.Node) => {
      if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
        if (node.name.text.endsWith("English")) {
          const catalogType = checker.getTypeAtLocation(node.name);
          for (const prop of checker.getPropertiesOfType(catalogType)) {
            keys.add(prop.getName());
          }
          types.add(catalogType);
        } else if (node.name.text.endsWith("Chinese")) {
          types.add(checker.getTypeAtLocation(node.name));
        }
        if (node.name.text.endsWith("Text") || node.name.text === "shared") {
          types.add(checker.getTypeAtLocation(node.name));
        }
        if (lookupFunctionNames.has(node.name.text)) {
          const symbol = checker.getSymbolAtLocation(node.name);
          if (symbol) lookupSymbols.set(symbol, localeFile);
        }
      }
      ts.forEachChild(node, scanDecls);
    };
    scanDecls(sourceFile);

    const moduleSymbol = checker.getSymbolAtLocation(sourceFile);
    if (moduleSymbol) {
      for (const exported of checker.getExportsOfModule(moduleSymbol)) {
        if (lookupFunctionNames.has(exported.name)) {
          lookupSymbols.set(exported, localeFile);
          const aliased = resolveAlias(checker, exported);
          if (aliased) lookupSymbols.set(aliased, localeFile);
        }
      }
    }

    catalogMap.set(localeFile, { keys, used: new Set<string>(), types });
  }

  const allCatalogKeys = new Set<string>();
  for (const usage of catalogMap.values()) {
    for (const key of usage.keys) allCatalogKeys.add(key);
  }

  const matchCatalog = (type: ts.Type | undefined): string | undefined => {
    if (!type) return undefined;
    const members = type.isUnion() ? type.types : [type];
    for (const [localeFile, usage] of catalogMap) {
      if (members.some((member) => usage.types.has(member))) return localeFile;
    }
    return undefined;
  };

  const visitedLocaleDecls = new Set<ts.Declaration>();

  const visit = (node: ts.Node, inLocaleHelper = false) => {
    if (ts.isPropertyAccessExpression(node)) {
      if (allCatalogKeys.has(node.name.text)) {
        const localeFile = matchCatalog(checker.getTypeAtLocation(node.expression));
        if (localeFile) catalogMap.get(localeFile)!.used.add(node.name.text);
      }
    } else if (ts.isElementAccessExpression(node) && node.argumentExpression && !inLocaleHelper) {
      const localeFile = matchCatalog(checker.getTypeAtLocation(node.expression));
      if (localeFile) {
        const usage = catalogMap.get(localeFile)!;
        const literals = stringLiteralsOf(checker.getTypeAtLocation(node.argumentExpression));
        if (literals.length > 0 && literals.length < usage.keys.size) {
          for (const key of literals) usage.used.add(key);
        }
      }
    } else if (ts.isObjectBindingPattern(node) && node.parent && (ts.isVariableDeclaration(node.parent) || ts.isParameter(node.parent))) {
      const localeFile = matchCatalog(checker.getTypeAtLocation(node.parent));
      if (localeFile) {
        const usage = catalogMap.get(localeFile)!;
        for (const element of node.elements) {
          const propName = element.propertyName
            ? propertyNameText(element.propertyName)
            : ts.isIdentifier(element.name) ? element.name.text : undefined;
          if (propName) usage.used.add(propName);
        }
      }
    } else if (ts.isCallExpression(node)) {
      const calleeSymbol = resolveAlias(checker, checker.getSymbolAtLocation(node.expression));
      const localeFile = calleeSymbol ? lookupSymbols.get(calleeSymbol) : undefined;
      if (localeFile && node.arguments[0]) {
        const usage = catalogMap.get(localeFile)!;
        if (inLocaleHelper) {
          if (ts.isStringLiteral(node.arguments[0]) || ts.isNoSubstitutionTemplateLiteral(node.arguments[0])) {
            usage.used.add(node.arguments[0].text);
          }
        } else {
          const literals = stringLiteralsOf(checker.getTypeAtLocation(node.arguments[0]));
          if (literals.length > 0 && literals.length < usage.keys.size) {
            for (const key of literals) usage.used.add(key);
          }
        }
      }
      for (const decl of calleeSymbol?.declarations ?? []) {
        const declFile = decl.getSourceFile().fileName;
        const rel = path.relative(srcDir, path.resolve(declFile)).split(path.sep).join("/");
        if (rel.startsWith("locales/") && !visitedLocaleDecls.has(decl)) {
          visitedLocaleDecls.add(decl);
          if ((ts.isFunctionDeclaration(decl) || ts.isVariableDeclaration(decl)) && (!calleeSymbol || !["wt", "shellText", "tableText", "pt"].includes(calleeSymbol.name))) {
            ts.forEachChild(decl, (child) => visit(child, true));
          }
        }
      }
      if (
        !inLocaleHelper &&
        !localeFile &&
        node.arguments[0] &&
        ((ts.isIdentifier(node.expression) && node.expression.text === "fail") ||
          (ts.isPropertyAccessExpression(node.expression) && node.expression.name.text === "fail"))
      ) {
        const arg = node.arguments[0];
        const noticeObject = ts.isObjectLiteralExpression(arg) ? arg : undefined;
        const keyProp = noticeObject?.properties.find(
          (prop): prop is ts.PropertyAssignment => ts.isPropertyAssignment(prop) && propertyNameText(prop.name) === "key",
        );
        if (keyProp) {
          for (const key of stringLiteralsOf(checker.getTypeAtLocation(keyProp.initializer))) {
            if (catalogMap.get("library.ts")?.keys.has(key)) catalogMap.get("library.ts")!.used.add(key);
          }
        }
      }
    } else if (!inLocaleHelper && ts.isNewExpression(node) && ts.isIdentifier(node.expression) && node.expression.text === "SourcePageError" && node.arguments?.[0]) {
      for (const key of stringLiteralsOf(checker.getTypeAtLocation(node.arguments[0]))) {
        catalogMap.get("operations-controls.ts")?.used.add(key);
      }
    }

    if (!inLocaleHelper && (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) && allCatalogKeys.has(node.text)) {
      const contextual = checker.getContextualType(node);
      const contextualKeys = stringLiteralsOf(contextual);
      if (contextualKeys.length > 0) {
        const contextualSet = new Set(contextualKeys);
        for (const [, usage] of catalogMap) {
          if (
            usage.keys.has(node.text) &&
            contextualSet.has(node.text) &&
            contextualSet.size === usage.keys.size &&
            [...contextualSet].every((key) => usage.keys.has(key))
          ) {
            usage.used.add(node.text);
          }
        }
      }
    }
    ts.forEachChild(node, (child) => visit(child, inLocaleHelper));
  };

  for (const filePath of programFiles) {
    if (!isProductionSource(srcDir, filePath)) continue;
    const sourceFile = program.getSourceFile(filePath);
    if (sourceFile) visit(sourceFile);
  }

  const orphans: string[] = [];
  for (const [localeFile, usage] of catalogMap) {
    const name = localeFile.replace(/\.ts$/, "");
    for (const key of usage.keys) {
      if (!usage.used.has(key)) {
        orphans.push(`${name}.${key}`);
      }
    }
  }
  return orphans;
}

const catalogs = [
  ["library", libraryEnglish, libraryChinese],
  ["plugins", pluginsEnglish, pluginsChinese],
  ["shared", sharedEnglish, sharedChinese],
  ["admin system", adminSystemEnglish, adminSystemChinese],
  ["admin API keys", adminAPIKeysEnglish, adminAPIKeysChinese],
  ["admin storage", adminStorageEnglish, adminStorageChinese],
  ["remotes", remotesEnglish, remotesChinese],
  ["models", modelsEnglish, modelsChinese],
  ["mcp", mcpEnglish, mcpChinese],
  ["skills", skillsEnglish, skillsChinese],
  ["tools", toolsEnglish, toolsChinese],
  ["agent sessions", agentSessionEnglish, agentSessionChinese],
  ["assistant", assistantEnglish, assistantChinese],
  ["automations", automationsEnglish, automationsChinese],
  ["bots", botsEnglish, botsChinese],
  ["channels", channelsEnglish, channelsChinese],
  ["chat", chatEnglish, chatChinese],
  ["conversation", conversationEnglish, conversationChinese],
  ["entities", entitiesEnglish, entitiesChinese],
  ["errors", errorsEnglish, errorsChinese],
  ["events", eventsEnglish, eventsChinese],
  ["files", filesEnglish, filesChinese],
  ["message", messageEnglish, messageChinese],
  ["notifications", notificationsEnglish, notificationsChinese],
  ["operations controls", operationsControlsEnglish, operationsControlsChinese],
  ["outbox", outboxEnglish, outboxChinese],
  ["runs", runsEnglish, runsChinese],
  ["webhooks", webhooksEnglish, webhooksChinese],
  ["workbench", workbenchEnglish, workbenchChinese],
] as const;

it.each(catalogs)("keeps %s catalog keys, structure and placeholders in sync", (_name, english, chinese) => {
  expect(contract(chinese)).toEqual(contract(english));
});

it("uses glossary Chinese Library terminology and prototype English Code labels", () => {
  for (const key of ["ShellLibrary", "OpenLibrary", "CreationReceiptMissing", "LibraryEmpty", "PreviewCut"] as const) {
    expect(libraryChinese[key]).toContain("资料");
  }
  expect(libraryChinese.ShellLibrary).toBe("资料库");
  expect(libraryChinese.ShellLibraryGroup).toBe("资料");
  expect(sharedChinese.automationArguments).toBe("资料参数");
  expect(sharedEnglish.automationArguments).toBe("Library arguments");
  expect(libraryEnglish.DocCodeBlock).toBe("Code");
  expect(libraryEnglish.DocInlineCode).toBe("Code");
  expect(libraryChinese.DocCodeBlock).toBe("代码块");
});

it("references every locale catalog key from production source code", () => {
  expect(findOrphanLocaleKeys()).toEqual([]);
}, 90_000);

it("keeps diagnostic-bearing library.* codes out of the error dictionary while retaining fixed state/conflict codes", () => {
  const diagnosticCodes = [
    "library.invalid_field",
    "library.invalid_value",
    "library.invalid_config",
    "library.invalid_date",
    "library.invalid_number",
    "library.invalid_reference",
    "library.invalid_json",
    "library.invalid_cursor",
    "library.unknown_field",
    "library.unknown_option",
    "library.out_of_range",
    "library.limit_exceeded",
    "library.unsupported_operation",
    "library.unsupported_operator",
    "library.read_only_field",
    "library.duplicate_field",
    "library.duplicate_value",
    "library.view_needs_repair",
    "library.not_found",
    "library.storage_error",
  ];
  for (const code of diagnosticCodes) {
    expect(Object.hasOwn(errorsEnglish, code)).toBe(false);
    expect(Object.hasOwn(errorsChinese, code)).toBe(false);
  }

  const fixedLibraryCodes = [
    "library.etag_conflict",
    "library.cell_conflict",
    "library.schema_changed",
    "library.force_required",
    "library.path_conflict",
    "library.idempotency_conflict",
    "library.key_conflict",
    "library.count_mismatch",
    "library.reference_in_use",
    "library.cursor_stale",
    "library.last_view",
    "library.requires_atomic_patch",
    "library.context_required",
    "library.ambiguous_context",
    "library.context_not_found",
    "library.ambiguous_match",
    "library.canceled",
    "library.expired_request",
    "library.permission_denied",
  ] as const;
  for (const code of fixedLibraryCodes) {
    expect(errorsEnglish[code]).toBeTruthy();
    expect(errorsChinese[code]).toBeTruthy();
  }
});
