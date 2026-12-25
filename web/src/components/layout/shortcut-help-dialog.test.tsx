// @vitest-environment jsdom
import { cleanup, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";
import { ShortcutHelpDialog } from "./shortcut-help-dialog";

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

function mockNavigatorPlatform(platform: string) {
  Object.defineProperty(window.navigator, "userAgentData", {
    configurable: true,
    value: undefined,
  });
  Object.defineProperty(window.navigator, "platform", {
    configurable: true,
    value: platform,
  });
}

describe("ShortcutHelpDialog role and platform filtering", () => {
  it("shows only non-admin global shortcuts when user has neither admin nor workspace access", () => {
    chooseLocale("en");
    mockNavigatorPlatform("MacIntel");

    render(
      <ShortcutHelpDialog
        open
        onOpenChange={() => undefined}
        isAdmin={false}
        canAccessWorkspace={false}
      />,
    );

    const dialog = within(screen.getByRole("dialog", { name: shellText("ShellKeyboardShortcuts") }));
    const globalSection = within(dialog.getByRole("region", { name: shellText("ShortcutGroupGlobal") }));

    expect(globalSection.getByText(shellText("ShortcutHelpToggle"))).toBeTruthy();
    expect(globalSection.getByText(shellText("ShortcutToggleSidebar"))).toBeTruthy();
    expect(globalSection.queryByText(shellText("ShortcutQuickOpen"))).toBeNull();
    expect(globalSection.queryByText(shellText("ShortcutOpenSettings"))).toBeNull();

    const kbdTexts = Array.from(dialog.getByRole("region", { name: shellText("ShortcutGroupGlobal") }).querySelectorAll("kbd")).map((el) => el.textContent);
    expect(kbdTexts).toContain("/");
    expect(kbdTexts).toContain("\\");
    expect(kbdTexts).not.toContain("P");
    expect(kbdTexts).not.toContain("K");
    expect(kbdTexts).not.toContain(",");

    expect(dialog.queryByRole("region", { name: shellText("ShortcutGroupTable") })).toBeNull();
    expect(dialog.queryByRole("region", { name: shellText("ShortcutGroupDocument") })).toBeNull();
  });

  it("shows only read-only workspace shortcuts and read-only labels in English and Chinese for non-admin workspace readers", () => {
    for (const locale of ["en", "zh-Hans"] as const) {
      chooseLocale(locale);
      mockNavigatorPlatform("MacIntel");

      const { unmount } = render(
        <ShortcutHelpDialog
          open
          onOpenChange={() => undefined}
          isAdmin={false}
          canAccessWorkspace
        />,
      );

      const dialog = within(screen.getByRole("dialog", { name: shellText("ShellKeyboardShortcuts") }));

      const globalSection = within(dialog.getByRole("region", { name: shellText("ShortcutGroupGlobal") }));
      expect(globalSection.getByText(shellText("ShortcutHelpToggle"))).toBeTruthy();
      expect(globalSection.getByText(shellText("ShortcutToggleSidebar"))).toBeTruthy();
      expect(globalSection.queryByText(shellText("ShortcutQuickOpen"))).toBeNull();
      expect(globalSection.queryByText(shellText("ShortcutOpenSettings"))).toBeNull();

      const tableRegion = dialog.getByRole("region", { name: shellText("ShortcutGroupTable") });
      const tableSection = within(tableRegion);
      expect(tableSection.getByText(shellText("ShortcutTableFind"))).toBeTruthy();
      expect(tableSection.getByText(shellText("ShortcutTableSelectAll"))).toBeTruthy();
      expect(tableSection.getByText(shellText("ShortcutTableCopyCells"))).toBeTruthy();
      expect(tableSection.getByText(shellText("ShortcutTableOpenRow"))).toBeTruthy();
      expect(tableSection.queryByText(shellText("ShortcutTableClipboard"))).toBeNull();
      expect(tableSection.queryByText(shellText("ShortcutTableSpace"))).toBeNull();
      expect(tableRegion.textContent).not.toMatch(/Cut|Paste|toggle checkbox|剪切|粘贴|切换复选框/);
      expect(tableSection.queryByText(shellText("ShortcutUndoRedo"))).toBeNull();
      expect(tableSection.queryByText(shellText("ShortcutTableFillDown"))).toBeNull();
      expect(tableSection.queryByText(shellText("ShortcutTableEdit"))).toBeNull();
      expect(tableSection.queryByText(shellText("ShortcutTableInsertRow"))).toBeNull();
      expect(tableSection.queryByText(shellText("ShortcutTableClearCells"))).toBeNull();
      expect(tableSection.queryByText(shellText("ShortcutTableDeleteRows"))).toBeNull();

      const copyRow = tableSection.getByText(shellText("ShortcutTableCopyCells")).parentElement;
      expect(copyRow).toBeTruthy();
      expect(Array.from(copyRow!.querySelectorAll("kbd")).map((el) => el.textContent)).toEqual(["⌘", "C"]);

      const openRow = tableSection.getByText(shellText("ShortcutTableOpenRow")).parentElement;
      expect(openRow).toBeTruthy();
      expect(Array.from(openRow!.querySelectorAll("kbd")).map((el) => el.textContent)).toEqual(["Space"]);

      const docSection = within(dialog.getByRole("region", { name: shellText("ShortcutGroupDocument") }));
      expect(docSection.getByText(shellText("ShortcutDocFind"))).toBeTruthy();
      expect(docSection.queryByText(shellText("ShortcutDocSave"))).toBeNull();
      expect(docSection.queryByText(shellText("ShortcutDocLink"))).toBeNull();
      expect(docSection.queryByText(shellText("ShortcutDocInlineFormat"))).toBeNull();
      expect(docSection.queryByText(shellText("ShortcutDocHeadings"))).toBeNull();
      expect(docSection.queryByText(shellText("ShortcutDocLists"))).toBeNull();
      expect(docSection.queryByText(shellText("ShortcutDocQuote"))).toBeNull();
      expect(docSection.queryByText(shellText("ShortcutDocListIndent"))).toBeNull();
      expect(docSection.queryByText(shellText("ShortcutUndoRedo"))).toBeNull();
      unmount();
    }
  });

  it("lists full admin labels and combos, with only mod+P for global QuickOpen and mod+K for document link", () => {
    chooseLocale("en");
    mockNavigatorPlatform("MacIntel");

    render(
      <ShortcutHelpDialog
        open
        onOpenChange={() => undefined}
        isAdmin
        canAccessWorkspace
      />,
    );

    const dialog = within(screen.getByRole("dialog", { name: shellText("ShellKeyboardShortcuts") }));
    const globalSection = within(dialog.getByRole("region", { name: shellText("ShortcutGroupGlobal") }));
    const quickOpenRow = globalSection.getByText(shellText("ShortcutQuickOpen")).parentElement;
    expect(quickOpenRow).toBeTruthy();
    const quickOpenKeys = Array.from(quickOpenRow!.querySelectorAll("kbd")).map((el) => el.textContent);
    expect(quickOpenKeys).toEqual(["⌘", "P"]);

    const tableSection = within(dialog.getByRole("region", { name: shellText("ShortcutGroupTable") }));
    const clipboardRow = tableSection.getByText(shellText("ShortcutTableClipboard")).parentElement;
    expect(clipboardRow).toBeTruthy();
    expect(Array.from(clipboardRow!.querySelectorAll("kbd")).map((el) => el.textContent)).toEqual(["⌘", "C", "⌘", "X", "⌘", "V"]);
    const spaceRow = tableSection.getByText(shellText("ShortcutTableSpace")).parentElement;
    expect(spaceRow).toBeTruthy();
    expect(Array.from(spaceRow!.querySelectorAll("kbd")).map((el) => el.textContent)).toEqual(["Space"]);

    const docSection = within(dialog.getByRole("region", { name: shellText("ShortcutGroupDocument") }));
    const docLinkRow = docSection.getByText(shellText("ShortcutDocLink")).parentElement;
    expect(docLinkRow).toBeTruthy();
    const docLinkKeys = Array.from(docLinkRow!.querySelectorAll("kbd")).map((el) => el.textContent);
    expect(docLinkKeys).toEqual(["⌘", "K"]);
  });

  it("renders Ctrl keycaps including Ctrl+\\ on non-macOS platforms", () => {
    chooseLocale("en");
    mockNavigatorPlatform("Win32");

    render(
      <ShortcutHelpDialog
        open
        onOpenChange={() => undefined}
        isAdmin={false}
        canAccessWorkspace={false}
      />,
    );

    const dialog = within(screen.getByRole("dialog", { name: shellText("ShellKeyboardShortcuts") }));
    const globalSection = within(dialog.getByRole("region", { name: shellText("ShortcutGroupGlobal") }));
    const sidebarRow = globalSection.getByText(shellText("ShortcutToggleSidebar")).parentElement;
    expect(sidebarRow).toBeTruthy();
    const sidebarKeys = Array.from(sidebarRow!.querySelectorAll("kbd")).map((el) => el.textContent);
    expect(sidebarKeys).toEqual(["Ctrl", "\\"]);
  });
});
