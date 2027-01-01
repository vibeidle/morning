const requireWeb = require("node:module").createRequire(require.resolve("./package.json"));
const { dirname, isAbsolute, relative, resolve } = require("node:path");
const repoRoot = resolve(__dirname, "..");
const ts = requireWeb("typescript");
const tseslint = requireWeb("typescript-eslint");
const reactHooks = requireWeb("eslint-plugin-react-hooks");
const localization = require("../scripts/eslint/localization.cjs");
const design = require("../scripts/eslint/design.cjs");
const sourceRoots = ["web/src", "plugins/*/src"];
const webSource = resolve(repoRoot, "web/src");
const webKit = resolve(webSource, "kit");
const webKitAllowedFiles = new Set([
  resolve(webSource, "lib/url-policy"),
  resolve(repoRoot, "internal/base/pluginview/morning-client"),
]);
const webComponents = resolve(webSource, "components");
const webPages = resolve(webSource, "pages");
const extensions = "{js,jsx,mjs,cjs,ts,tsx,mts,cts}";
const sourceFiles = sourceRoots.map((root) => `${root}/**/*.${extensions}`);
const testName = `*.{test,spec}.${extensions}`;
const webTestDirs = "web/{e2e,shell-checks,library-checks,plugin-checks,perf-checks}";
const testFiles = [`{web,plugins}/**/${testName}`, `${webTestDirs}/**/*.${extensions}`];
const nonTestIgnores = ["**/*.{test,spec,typecheck}.*", "**/{testdata,__tests__,__fixtures__}/**", "**/*.d.{ts,mts,cts}"];
const importSources = "ImportDeclaration, ImportExpression, ExportNamedDeclaration[source], ExportAllDeclaration, TSImportType";
const annotations = require("node:fs").readFileSync(require.resolve("../scripts/test-runner/body-comment-annotation.txt"), "utf8").trim().split(/\s+/);
const docAnnotation = new RegExp(`^(?:${annotations.join("|")})(?:\\s|$)`, "i");

function literalValue(node) {
  if (!node) return undefined;
  if (node.type === "Literal") return node.value;
  if (node.type === "TemplateLiteral" && !node.expressions.length) return node.quasis[0].value.cooked;
}

function importSourceNode(node) {
  if (node.type === "TSImportType") {
    return node.source ?? (node.argument?.type === "TSLiteralType" ? node.argument.literal : node.argument);
  }
  return node.source;
}

function resolveWebImport(filename, source) {
  if (source.startsWith("@/")) return resolve(webSource, source.slice(2));
  if (source.startsWith(".")) return resolve(dirname(resolve(repoRoot, filename)), source);
}

function isInsideDir(target, dir) {
  const rel = relative(dir, target);
  return rel === "" || (!rel.startsWith("..") && !isAbsolute(rel));
}

const noLibUIImports = {
  meta: { messages: { uiLayer: "Do not import from web/src/components or web/src/pages in web/src/lib." } },
  create(context) {
    function check(node) {
      const sourceNode = importSourceNode(node);
      const source = literalValue(sourceNode);
      if (typeof source !== "string") return;
      const target = resolveWebImport(context.filename, source);
      if (target && (isInsideDir(target, webComponents) || isInsideDir(target, webPages))) {
        context.report({ node: sourceNode, messageId: "uiLayer" });
      }
    }
    return { [importSources]: check };
  },
};

const noPageCrossImports = {
  meta: { messages: { siblingPage: "Do not import another page module from web/src/pages. Move shared code to web/src/components or web/src/lib." } },
  create(context) {
    function check(node) {
      const sourceNode = importSourceNode(node);
      const source = literalValue(sourceNode);
      if (typeof source !== "string") return;
      const target = resolveWebImport(context.filename, source);
      if (target && isInsideDir(target, webPages)) {
        context.report({ node: sourceNode, messageId: "siblingPage" });
      }
    }
    return { [importSources]: check };
  },
};

const kitImports = {
  meta: {
    messages: {
      forbiddenPkg: "Do not import '{{source}}' in web/src/kit; morning-kit must remain framework-free.",
      forbiddenInternal: "Do not import main frontend internal module '{{source}}' in web/src/kit.",
    },
  },
  create(context) {
    function check(node) {
      const sourceNode = importSourceNode(node);
      const source = literalValue(sourceNode);
      if (typeof source !== "string") return;
      const clean = source.split("?")[0];
      if (
        clean === "react" ||
        clean.startsWith("react/") ||
        clean === "react-dom" ||
        clean.startsWith("react-dom/") ||
        clean === "radix-ui" ||
        clean.startsWith("radix-ui/") ||
        clean.startsWith("@radix-ui/")
      ) {
        context.report({ node: sourceNode, messageId: "forbiddenPkg", data: { source } });
        return;
      }
      if (clean.startsWith("@/") || clean.startsWith(".")) {
        const target = resolveWebImport(context.filename, clean);
        if (!target) return;
        const normalized = target.replace(/\.[cm]?[jt]sx?$/, "");
        if (!isInsideDir(target, webKit) && !webKitAllowedFiles.has(normalized)) {
          context.report({ node: sourceNode, messageId: "forbiddenInternal", data: { source } });
        }
      }
    }
    return { [importSources]: check };
  },
};

const kitUnsafeApis = {
  meta: {
    messages: {
      unsafeDom: "Do not use '{{name}}' in web/src/kit; construct DOM nodes explicitly.",
      unsafeEval: "Do not use '{{name}}' in web/src/kit.",
      unsafeStorage: "Do not access '{{name}}' in web/src/kit (opaque sandbox iframe).",
    },
  },
  create(context) {
    const forbiddenDomMembers = new Set(["innerHTML", "outerHTML", "insertAdjacentHTML"]);
    const forbiddenGlobals = new Set(["localStorage", "sessionStorage", "indexedDB"]);
    const globalOwners = new Set(["window", "globalThis", "self"]);
    return {
      MemberExpression(node) {
        const name = memberName(node);
        if (!name) return;
        if (forbiddenDomMembers.has(name)) {
          context.report({ node, messageId: "unsafeDom", data: { name } });
          return;
        }
        if (name === "cookie" && node.object?.type === "Identifier" && node.object.name === "document") {
          context.report({ node, messageId: "unsafeStorage", data: { name: "document.cookie" } });
          return;
        }
        if (forbiddenGlobals.has(name) && node.object?.type === "Identifier" && globalOwners.has(node.object.name)) {
          context.report({ node, messageId: "unsafeStorage", data: { name } });
          return;
        }
        if ((name === "eval" || name === "Function") && node.object?.type === "Identifier" && globalOwners.has(node.object.name)) {
          context.report({ node, messageId: "unsafeEval", data: { name } });
        }
      },
      Identifier(node) {
        if (node.parent?.type === "MemberExpression" && node.parent.property === node && !node.parent.computed) return;
        if (node.parent?.type === "Property" && node.parent.key === node && !node.parent.computed) return;
        if (forbiddenGlobals.has(node.name)) {
          context.report({ node, messageId: "unsafeStorage", data: { name: node.name } });
        }
      },
      CallExpression(node) {
        if (node.callee.type === "Identifier" && (node.callee.name === "eval" || node.callee.name === "Function")) {
          context.report({ node: node.callee, messageId: "unsafeEval", data: { name: node.callee.name } });
        }
      },
      NewExpression(node) {
        if (node.callee.type === "Identifier" && node.callee.name === "Function") {
          context.report({ node: node.callee, messageId: "unsafeEval", data: { name: "new Function" } });
        }
      },
    };
  },
};

const noTestImports = {
  meta: { messages: { testDependency: "Do not import vitest or @testing-library/* in production source files." } },
  create(context) {
    function check(node) {
      const sourceNode = importSourceNode(node);
      const source = literalValue(sourceNode);
      if (typeof source !== "string") return;
      if (source === "vitest" || source.startsWith("vitest/") || source === "@testing-library" || source.startsWith("@testing-library/")) {
        context.report({ node: sourceNode, messageId: "testDependency" });
      }
    }
    return { [importSources]: check };
  },
};

const pageImports = {
  meta: { messages: {
    client: "Use the shared client in web/src/lib/api.ts.",
    router: "Use getRouteApi from TanStack Router in pages.",
  } },
  create(context) {
    function check(node) {
      const source = literalValue(node.source);
      if (typeof source !== "string") return;
      if (source === "openapi-fetch") {
        if (node.importKind === "type" || node.exportKind === "type") return;
        if (node.specifiers?.length && node.specifiers.every((item) => item.importKind === "type" || item.exportKind === "type")) return;
        context.report({ node: node.source, messageId: "client" });
      } else if (source.startsWith("@/") || source.startsWith(".")) {
        const target = source.startsWith("@/") ? resolve(webSource, source.slice(2)) : resolve(dirname(context.filename), source);
        if (target.replace(/\.[jt]sx?$/, "") === resolve(webSource, "router")) {
          context.report({ node: node.source, messageId: "router" });
        }
      }
    }
    return { "ImportDeclaration, ImportExpression, ExportNamedDeclaration[source], ExportAllDeclaration": check };
  },
};

function memberName(node) {
  if (node.type === "MemberExpression") return node.computed ? literalValue(node.property) : node.property.name;
}

const noStringPlaceholderReplacement = {
  meta: { messages: { format: "Use formatMessage from @/locales/format-message to insert named values literally." } },
  create(context) {
    const services = context.sourceCode.parserServices;
    const checker = services.program?.getTypeChecker();
    function isCallback(node) {
      if (node.type === "ArrowFunctionExpression" || node.type === "FunctionExpression") return true;
      const type = checker?.getTypeAtLocation(services.esTreeNodeToTSNodeMap.get(node));
      return type && (type.isUnion() ? type.types : [type]).every(member => member.getCallSignatures().length > 0);
    }
    return {
      CallExpression({ callee, arguments: [pattern, replacement] }) {
        const name = memberName(callee);
        if ((name !== "replace" && name !== "replaceAll") || !pattern || !replacement) return;
        const value = literalValue(pattern);
        if (typeof value === "string" && /^\{[^{}]+\}$/.test(value) && !isCallback(replacement)) {
          context.report({ node: callee, messageId: "format" });
        }
      },
    };
  },
};

const pageResources = {
  meta: { messages: {
    useEffect: "Use Query or move this subscription into the named lib hook or shared component that owns it.",
    useLayoutEffect: "Let the shared transcript or a named lib hook own layout measurement and scroll restoration.",
    setTimeout: "Move the delayed refresh and its cleanup to the named hook or shared component that owns the subscription.",
    setInterval: "Let the plugin-session hook own polling and cleanup, or use the query owner's refetchInterval.",
    requestAnimationFrame: "Schedule focus or layout in the shared component that owns the element.",
    fetch: "Use the client in web/src/lib/api.ts or the upload hook that owns multipart data and authentication recovery.",
  } },
  create(context) {
    const hooks = new Set(["useEffect", "useLayoutEffect"]);
    const globals = new Set(["setTimeout", "setInterval", "requestAnimationFrame", "fetch"]);
    function binding(identifier) {
      for (let scope = context.sourceCode.getScope(identifier); scope; scope = scope.upper) {
        const variable = scope.set.get(identifier.name);
        if (variable && variable.isValueVariable !== false) return variable.defs[0];
      }
    }
    function reactImport(def) {
      return def?.type === "ImportBinding" && def.parent.source?.value === "react";
    }
    function importedName(def) {
      return def.node.imported?.name ?? def.node.imported?.value;
    }
    function memberResource(object, name) {
      if (object?.type !== "Identifier") return;
      const def = binding(object);
      if (hooks.has(name) && reactImport(def) && (def.node.type !== "ImportSpecifier" || importedName(def) === "default")) return name;
      if (globals.has(name) && !def && ["window", "globalThis", "self"].includes(object.name)) return name;
    }
    function resource(node, allowConst) {
      if (node?.type === "MemberExpression") return memberResource(node.object, memberName(node));
      if (node?.type !== "Identifier") return;
      const def = binding(node);
      if (!def) return globals.has(node.name) ? node.name : undefined;
      if (reactImport(def)) {
        const name = importedName(def);
        return hooks.has(name) ? name : undefined;
      }
      if (!allowConst || def.type !== "Variable" || def.parent.kind !== "const") return;
      const { id, init } = def.node;
      if (id.type === "Identifier") return resource(init, false);
      if (id.type === "ObjectPattern") {
        const property = id.properties.find(prop => prop.type === "Property" && prop.value === def.name);
        if (property) return memberResource(init, property.computed ? literalValue(property.key) : property.key.name ?? property.key.value);
      }
    }
    return {
      CallExpression({ callee }) {
        const name = resource(callee, true);
        if (name) context.report({ node: callee, messageId: name });
      },
    };
  },
};

const bodyComments = {
  meta: { messages: { remove: "Remove the body comment. Express the behavior in code or a test, or document the contract on its owning declaration." } },
  create(context) {
    const source = context.sourceCode;
    const comments = source.getAllComments();
    const firstToken = source.getFirstToken(source.ast);
    if (!comments.length || !firstToken || source.getCommentsBefore(firstToken).some((comment) =>
      /(?:^|\n)[\s*!]*(?:@generated\b|Code generated .* DO NOT EDIT\.)/.test(comment.value))) return {};

    const bodies = [];
    const allowed = new Set(source.getInlineConfigNodes());
    const file = source.parserServices.esTreeNodeToTSNodeMap.get(source.ast);
    function declarationJSDoc(comment) {
      if (comment.type !== "Block" || !comment.value.startsWith("*")) return false;
      const doc = ts.getTokenAtPosition(file, comment.range[0]);
      return ts.isJSDoc(doc) && (ts.isDeclaration(doc.parent) || ts.isVariableStatement(doc.parent) || ts.isTypeElement(doc.parent));
    }
    function leadingDocs(node) {
      let nextLine = node.loc.start.line;
      for (const comment of source.getCommentsBefore(node).reverse()) {
        if (comment.loc.end.line < nextLine - 1) break;
        const previous = source.getTokenBefore(comment);
        if (comment.loc.end.line < nextLine && previous?.loc.end.line === comment.loc.start.line) break;
        if (node.type !== "VariableDeclaration" || (comment.type === "Block" && comment.value.startsWith("*"))) allowed.add(comment);
        nextLine = comment.loc.start.line;
      }
    }
    function fieldDocs(node) {
      leadingDocs(node);
      const next = source.getTokenAfter(node);
      const end = [",", ";"].includes(next?.value) ? next : node;
      for (const comment of source.getCommentsAfter(end)) {
        if (comment.loc.start.line === node.loc.end.line) allowed.add(comment);
      }
    }
    return {
      "FunctionDeclaration, FunctionExpression"(node) { bodies.push(node.body.range); },
      ArrowFunctionExpression(node) {
        const arrow = source.getTokenBefore(node.body, { filter: (token) => token.value === "=>" });
        bodies.push([arrow.range[1], node.range[1]]);
      },
      "FunctionDeclaration, ClassDeclaration, TSInterfaceDeclaration, TSTypeAliasDeclaration, TSEnumDeclaration, TSModuleDeclaration, TSDeclareFunction, VariableDeclaration": leadingDocs,
      "PropertyDefinition, MethodDefinition, AccessorProperty, TSPropertySignature, TSMethodSignature, TSIndexSignature, TSParameterProperty, TSEnumMember, TSAbstractPropertyDefinition, TSAbstractMethodDefinition, TSAbstractAccessorProperty": fieldDocs,
      "Program:exit"() {
        for (const comment of comments) {
          if (allowed.has(comment) || !bodies.some(([start, end]) => start <= comment.range[0] && comment.range[1] <= end)) continue;
          const text = comment.value.replace(/^[\s*!]+/, "");
          if (declarationJSDoc(comment) || docAnnotation.test(text) || /^(?:@(?:vitest-environment|vite-ignore)|@ts-(?:check|nocheck|ignore|expect-error):?|[#@]__PURE__|(?:c8|istanbul) ignore)(?:\s|$)/.test(text)) continue;
          context.report({ loc: comment.loc, messageId: "remove" });
        }
      },
    };
  },
};

const checkBodyComments = {
  languageOptions: { parserOptions: { jsDocParsingMode: "all" } },
  rules: { "morning/no-body-comments": "error" },
};

module.exports = [
  {
    ignores: [
      `${webTestDirs}/**/testdata/`, `{web,plugins}/**/testdata/**/${testName}`,
      "web/e2e-artifacts/", "web/public/", "web/testdata/", "web/eslint-formatter.js",
      ...sourceFiles.map((glob) => `!${glob}`),
    ],
  },
  {
    files: [...sourceFiles, ...testFiles],
    languageOptions: { parser: tseslint.parser },
    plugins: {
      morning: { rules: {
        "page-imports": pageImports, "page-resources": pageResources, "no-body-comments": bodyComments,
        "no-string-placeholder-replacement": noStringPlaceholderReplacement,
        "no-lib-ui-imports": noLibUIImports, "no-page-cross-imports": noPageCrossImports, "no-test-imports": noTestImports,
        "kit-imports": kitImports, "kit-unsafe-apis": kitUnsafeApis,
        ...localization,
        ...design,
      } },
    },
  },
  {
    files: sourceFiles,
    linterOptions: { reportUnusedDisableDirectives: "error" },
    plugins: {
      "@typescript-eslint": tseslint.plugin,
      "react-hooks": reactHooks,
    },
    rules: {
      "react-hooks/rules-of-hooks": "error",
      "@typescript-eslint/ban-ts-comment": ["error", { "ts-expect-error": true }],
      "@typescript-eslint/no-explicit-any": "error",
      "no-restricted-syntax": ["error", {
        selector: [
          "JSXAttribute[name.name='dangerouslySetInnerHTML']",
          "ObjectExpression > Property[computed=false][key.name='dangerouslySetInnerHTML']",
          "ObjectExpression > Property[key.value='dangerouslySetInnerHTML']",
          "ObjectExpression > Property[key.expressions.length=0][key.quasis.0.value.cooked='dangerouslySetInnerHTML']",
          "AssignmentExpression > MemberExpression.left[computed=false] > Identifier.property[name='dangerouslySetInnerHTML']",
          "AssignmentExpression > MemberExpression.left > Literal.property[value='dangerouslySetInnerHTML']",
          "AssignmentExpression > MemberExpression.left > TemplateLiteral.property[expressions.length=0][quasis.0.value.cooked='dangerouslySetInnerHTML']",
        ].join(", "),
        message: "Use the Markdown renderer owned by web/src/components/markdown.tsx.",
      }],
    },
  },
  {
    files: ["web/src/**/*.{ts,tsx,mts,cts}"],
    languageOptions: { parserOptions: { project: "./web/tsconfig.json", tsconfigRootDir: repoRoot } },
  },
  {
    files: [`web/src/**/*.${extensions}`],
    ignores: ["web/src/locales/format-message.ts"],
    rules: { "morning/no-string-placeholder-replacement": "error" },
  },
  {
    files: [`web/src/**/*.${extensions}`],
    ignores: nonTestIgnores,
    rules: {
      "morning/no-module-catalog-copy": "error",
      "morning/no-stored-catalog-copy": "error",
      "morning/no-error-message-classification": "error",
    },
  },
  {
    files: ["web/src/**/*.{ts,tsx}"],
    ignores: [
      ...nonTestIgnores,
      "web/src/components/channel-icon.tsx",
      "web/src/lib/view-bridge/types.ts",
      "web/src/kit/core/tokens.ts",
    ],
    rules: { "morning/no-raw-colors": "error" },
  },
  {
    files: ["web/src/**/*.{ts,tsx}"],
    ignores: [...nonTestIgnores, "web/src/lib/library.ts"],
    rules: { "morning/no-raw-share-origin": "error" },
  },
  {
    files: ["web/src/**/*.{ts,tsx}"],
    ignores: nonTestIgnores,
    rules: {
      "morning/no-native-dialogs": "error",
      "morning/icon-button-aria-label": "error",
      "morning/no-route-path-concat": "error",
      "morning/no-field-id-override": "error",
      "morning/no-conditional-live-region": "error",
    },
  },
  {
    files: ["web/src/**/*.tsx"],
    ignores: [
      ...nonTestIgnores,
      "web/src/components/layout/page.tsx",
      "web/src/pages/login.tsx",
      "web/src/pages/library.tsx",
    ],
    rules: { "morning/no-raw-h1": "error" },
  },
  {
    files: ["web/src/**/*.tsx"],
    ignores: [...nonTestIgnores, "web/src/components/table/grid.tsx"],
    rules: { "morning/table-chrome-nowrap": "error" },
  },
  {
    files: [`web/src/**/*.${extensions}`],
    ignores: [...nonTestIgnores, "web/src/test/**", "web/src/test-setup.ts", "**/{fixtures,vendor}/**"],
    rules: { "morning/no-test-imports": "error" },
  },
  {
    files: [`web/src/kit/**/*.${extensions}`],
    ignores: nonTestIgnores,
    rules: {
      "morning/kit-imports": "error",
      "morning/kit-unsafe-apis": "error",
    },
  },
  {
    files: [`web/src/lib/**/*.${extensions}`],
    ignores: nonTestIgnores,
    rules: { "morning/no-lib-ui-imports": "error" },
  },
  {
    files: [`web/src/pages/**/*.${extensions}`],
    ignores: nonTestIgnores,
    rules: { "morning/no-page-cross-imports": "error" },
  },
  {
    files: sourceRoots.map((root) => `${root}/**/*.typecheck.ts`),
    rules: { "@typescript-eslint/ban-ts-comment": ["error", { "ts-expect-error": "allow-with-description" }] },
  },
  {
    files: ["web/src/pages/**"],
    rules: { "morning/page-imports": "error", "morning/page-resources": "error" },
  },
  {
    files: sourceFiles,
    ignores: ["**/*.{test,spec,typecheck}.*", "**/{testdata,fixtures,__tests__,__fixtures__,vendor}/**", "**/*.d.{ts,mts,cts}"],
    ...checkBodyComments,
  },
  {
    files: testFiles,
    ignores: ["**/{testdata,vendor}/**", "**/*.d.{ts,mts,cts}"],
    ...checkBodyComments,
  },
];
