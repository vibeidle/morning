// @vitest-environment node
import { fileURLToPath } from "node:url";
import { ESLint } from "eslint";
import { expect, it, vi } from "vitest";

vi.setConfig({ testTimeout: 30_000 });

const eslint = new ESLint({ cwd: fileURLToPath(new URL("../..", import.meta.url)), overrideConfigFile: "web/eslint.config.cjs" });

async function lint(source: string, filePath: string) {
  const [result] = await eslint.lintText(source, { filePath });
  return result.messages.map(({ ruleId, line, messageId }) => [ruleId, line, messageId]);
}

it("blocks web/src/lib production files from importing components or pages", async () => {
  const bad = [
    'import { Button } from "../components/ui/button";',
    'import { ComposerBox } from "@/components/composer-box";',
    'import { FilesPage } from "../pages/files";',
    'import type { ChatPage } from "@/pages/chat";',
    'export { Markdown } from "@/components/markdown";',
    'export const load = () => import("../pages/runs");',
    'export type ReviewButton = import("../components/ui/button").ButtonProps;',
    'export type ReviewPage = typeof import("@/pages/chat");',
    'export type TemplateButton = import(`@/components/ui/button`).ButtonProps;',
    "export { Button, ComposerBox, FilesPage };",
    "export type { ChatPage };",
  ].join("\n");
  expect(await lint(bad, "web/src/lib/file-upload.ts")).toEqual([
    ["morning/no-lib-ui-imports", 1, "uiLayer"],
    ["morning/no-lib-ui-imports", 2, "uiLayer"],
    ["morning/no-lib-ui-imports", 3, "uiLayer"],
    ["morning/no-lib-ui-imports", 4, "uiLayer"],
    ["morning/no-lib-ui-imports", 5, "uiLayer"],
    ["morning/no-lib-ui-imports", 6, "uiLayer"],
    ["morning/no-lib-ui-imports", 7, "uiLayer"],
    ["morning/no-lib-ui-imports", 8, "uiLayer"],
    ["morning/no-lib-ui-imports", 9, "uiLayer"],
  ]);
});

it("allows web/src/lib tests and peer lib/locale imports", async () => {
  expect(await lint('import { api } from "@/lib/api";\nimport { wt } from "@/locales/workspace";\nexport type ApiRef = typeof import("@/lib/api");\nexport { api, wt };', "web/src/lib/file-upload.ts")).toEqual([]);
  expect(await lint('import { Button } from "@/components/ui/button";\nimport { FilesPage } from "@/pages/files";\nexport type ReviewButton = import("../components/ui/button").ButtonProps;\nexport { Button, FilesPage };', "web/src/lib/bridge.test.ts")).toEqual([]);
});

it("blocks web/src/pages production files from importing other pages", async () => {
  const bad = [
    'import { ChatPage } from "./chat";',
    'import { FilesPage } from "@/pages/files";',
    'import type { RunsPage } from "../pages/runs";',
    'export { ModelsPage } from "./models";',
    'export const load = () => import("@/pages/tools");',
    'export type ReviewChat = typeof import("@/pages/chat");',
    'export type SiblingRuns = import("./runs").RunsPage;',
    "export { ChatPage, FilesPage };",
    "export type { RunsPage };",
  ].join("\n");
  expect(await lint(bad, "web/src/pages/files.tsx")).toEqual([
    ["morning/no-page-cross-imports", 1, "siblingPage"],
    ["morning/no-page-cross-imports", 2, "siblingPage"],
    ["morning/no-page-cross-imports", 3, "siblingPage"],
    ["morning/no-page-cross-imports", 4, "siblingPage"],
    ["morning/no-page-cross-imports", 5, "siblingPage"],
    ["morning/no-page-cross-imports", 6, "siblingPage"],
    ["morning/no-page-cross-imports", 7, "siblingPage"],
  ]);
});

it("allows web/src/pages tests to import pages and pages to import components or lib", async () => {
  expect(await lint('import { api } from "@/lib/api";\nimport { Button } from "@/components/ui/button";\nexport type ButtonProps = import("@/components/ui/button").ButtonProps;\nexport { api, Button };', "web/src/pages/files.tsx")).toEqual([]);
  expect(await lint('import { FilesPage } from "./files";\nimport { ChatPage } from "@/pages/chat";\nexport type ReviewChat = typeof import("@/pages/chat");\nexport { FilesPage, ChatPage };', "web/src/pages/files.test.tsx")).toEqual([]);
});

it("blocks production web/src files from importing vitest or testing-library", async () => {
  const bad = [
    'import { expect } from "vitest";',
    'import { defineConfig } from "vitest/config";',
    'import { render } from "@testing-library/react";',
    'import userEvent from "@testing-library/user-event";',
    'export const load = () => import("vitest");',
    'export type ReviewMock = import("vitest").Mock;',
    'export type ReviewRender = typeof import("@testing-library/react");',
    "export { expect, defineConfig, render, userEvent };",
  ].join("\n");
  for (const filePath of ["web/src/lib/file-upload.ts", "web/src/components/agent-transcript.tsx", "web/src/pages/files.tsx", "web/src/router.tsx"]) {
    expect(await lint(bad, filePath)).toEqual([
      ["morning/no-test-imports", 1, "testDependency"],
      ["morning/no-test-imports", 2, "testDependency"],
      ["morning/no-test-imports", 3, "testDependency"],
      ["morning/no-test-imports", 4, "testDependency"],
      ["morning/no-test-imports", 5, "testDependency"],
      ["morning/no-test-imports", 6, "testDependency"],
      ["morning/no-test-imports", 7, "testDependency"],
    ]);
  }
});

it("allows test files and web/src/test helpers to import vitest and testing-library", async () => {
  const testCode = [
    'import { expect, vi } from "vitest";',
    'import { render } from "@testing-library/react";',
    'export type ReviewMock = import("vitest").Mock;',
    'export type ReviewRender = typeof import("@testing-library/react");',
    "export { expect, vi, render };",
  ].join("\n");
  for (const filePath of [
    "web/src/lib/bridge.test.ts",
    "web/src/components/assistant-turn.test.tsx",
    "web/src/pages/files.test.tsx",
    "web/src/test/api-fixture.ts",
    "web/src/test-setup.ts",
  ]) {
    expect(await lint(testCode, filePath)).toEqual([]);
  }
});
