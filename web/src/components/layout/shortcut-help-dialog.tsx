import { Fragment } from "react";
import { Dialog, DialogContent, DialogHeader } from "@/components/ui/dialog";
import { isMacPlatform } from "@/lib/platform";
import { shellText, type WorkspaceCopyKey } from "@/locales/workspace";

export { isMacPlatform };

type KeyToken = "mod" | "alt" | "shift" | "enter" | "backspace" | "esc" | "space" | "tab" | string;

type ShortcutItem = {
  labelKey: WorkspaceCopyKey;
  readOnlyLabelKey?: WorkspaceCopyKey;
  combos: ReadonlyArray<ReadonlyArray<KeyToken>>;
  readOnlyCombos?: ReadonlyArray<ReadonlyArray<KeyToken>>;
  adminOnly?: boolean;
};

type ShortcutGroup = {
  titleKey: WorkspaceCopyKey;
  requiresWorkspace?: boolean;
  items: readonly ShortcutItem[];
};

const SHORTCUT_GROUPS: readonly ShortcutGroup[] = [
  {
    titleKey: "ShortcutGroupGlobal",
    items: [
      { labelKey: "ShortcutQuickOpen", combos: [["mod", "P"]], adminOnly: true },
      { labelKey: "ShortcutHelpToggle", combos: [["mod", "/"]] },
      { labelKey: "ShortcutOpenSettings", combos: [["mod", ","]], adminOnly: true },
      { labelKey: "ShortcutToggleSidebar", combos: [["mod", "\\"]] },
    ],
  },
  {
    titleKey: "ShortcutGroupTable",
    requiresWorkspace: true,
    items: [
      { labelKey: "ShortcutTableFind", combos: [["mod", "F"]] },
      { labelKey: "ShortcutTableSelectAll", combos: [["mod", "A"]] },
      { labelKey: "ShortcutUndoRedo", combos: [["mod", "Z"], ["mod", "shift", "Z"]], adminOnly: true },
      {
        labelKey: "ShortcutTableClipboard",
        readOnlyLabelKey: "ShortcutTableCopyCells",
        combos: [["mod", "C"], ["mod", "X"], ["mod", "V"]],
        readOnlyCombos: [["mod", "C"]],
      },
      { labelKey: "ShortcutTableFillDown", combos: [["mod", "D"]], adminOnly: true },
      { labelKey: "ShortcutTableSpace", readOnlyLabelKey: "ShortcutTableOpenRow", combos: [["space"]] },
      { labelKey: "ShortcutTableEdit", combos: [["enter"], ["F2"]], adminOnly: true },
      { labelKey: "ShortcutTableInsertRow", combos: [["shift", "enter"]], adminOnly: true },
      { labelKey: "ShortcutTableClearCells", combos: [["Delete"], ["backspace"]], adminOnly: true },
      { labelKey: "ShortcutTableDeleteRows", combos: [["mod", "backspace"]], adminOnly: true },
    ],
  },
  {
    titleKey: "ShortcutGroupDocument",
    requiresWorkspace: true,
    items: [
      { labelKey: "ShortcutDocSave", combos: [["mod", "S"]], adminOnly: true },
      { labelKey: "ShortcutDocFind", combos: [["mod", "F"]] },
      { labelKey: "ShortcutDocLink", combos: [["mod", "K"]], adminOnly: true },
      { labelKey: "ShortcutDocInlineFormat", combos: [["mod", "B"], ["mod", "I"], ["mod", "E"], ["mod", "shift", "X"]], adminOnly: true },
      { labelKey: "ShortcutDocHeadings", combos: [["mod", "alt", "1–3"], ["mod", "alt", "0"]], adminOnly: true },
      { labelKey: "ShortcutDocLists", combos: [["mod", "shift", "7"], ["mod", "shift", "8"], ["mod", "shift", "9"]], adminOnly: true },
      { labelKey: "ShortcutDocQuote", combos: [["mod", "shift", "B"]], adminOnly: true },
      { labelKey: "ShortcutDocListIndent", combos: [["tab"], ["shift", "tab"]], adminOnly: true },
      { labelKey: "ShortcutUndoRedo", combos: [["mod", "Z"], ["mod", "shift", "Z"]], adminOnly: true },
    ],
  },
];

const keyCapClass =
  "inline-flex min-w-[22px] items-center justify-center rounded-[4px] border border-border bg-muted/60 px-1.5 py-0.5 font-sans text-[11px] leading-none font-medium text-foreground shadow-[0_1px_0_var(--border)]";

function formatKeyToken(token: KeyToken, mac: boolean): string {
  switch (token) {
    case "mod":
      return mac ? "⌘" : "Ctrl";
    case "alt":
      return mac ? "⌥" : "Alt";
    case "shift":
      return mac ? "⇧" : "Shift";
    case "enter":
      return mac ? "↵" : "Enter";
    case "backspace":
      return mac ? "⌫" : "Backspace";
    case "esc":
      return "Esc";
    case "space":
      return "Space";
    case "tab":
      return "Tab";
    default:
      return token;
  }
}

function visibleShortcutGroups(isAdmin: boolean, canAccessWorkspace: boolean): ShortcutGroup[] {
  const workspaceReadable = isAdmin || canAccessWorkspace;
  return SHORTCUT_GROUPS.flatMap((group) => {
    if (group.requiresWorkspace && !workspaceReadable) return [];
    const items = group.items.flatMap((item) => {
      if (item.adminOnly && !isAdmin) return [];
      const labelKey = !isAdmin && item.readOnlyLabelKey ? item.readOnlyLabelKey : item.labelKey;
      const combos = !isAdmin && item.readOnlyCombos ? item.readOnlyCombos : item.combos;
      return [{ labelKey, combos }];
    });
    return items.length > 0 ? [{ titleKey: group.titleKey, items }] : [];
  });
}

export function ShortcutHelpDialog({
  open,
  onOpenChange,
  isAdmin,
  canAccessWorkspace = false,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  isAdmin: boolean;
  canAccessWorkspace?: boolean;
}) {
  const mac = isMacPlatform();
  const groups = visibleShortcutGroups(isAdmin, canAccessWorkspace);
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        closeLabel={shellText("Close")}
        className="max-h-[82dvh] max-w-2xl overflow-y-auto"
      >
        <DialogHeader
          title={shellText("ShellKeyboardShortcuts")}
          description={shellText("ShortcutHelpDescription")}
        />
        <div className="grid gap-5 pt-1">
          {groups.map((group) => (
            <section key={group.titleKey} aria-label={shellText(group.titleKey)} className="grid gap-1.5">
              <h3 className="text-xs font-semibold tracking-wide text-muted-foreground">
                {shellText(group.titleKey)}
              </h3>
              <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card/50">
                {group.items.map((item) => (
                  <div
                    key={`${group.titleKey}:${item.labelKey}`}
                    className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-sm"
                  >
                    <span className="text-foreground">{shellText(item.labelKey)}</span>
                    <span className="flex flex-wrap items-center gap-1.5">
                      {item.combos.map((combo, comboIndex) => (
                        <Fragment key={`${item.labelKey}:${combo.join("+")}`}>
                          {comboIndex > 0 && (
                            <span aria-hidden="true" className="text-xs text-faint">
                              /
                            </span>
                          )}
                          <span className="inline-flex items-center gap-0.5">
                            {combo.map((token) => (
                              <kbd key={token} className={keyCapClass}>
                                {formatKeyToken(token, mac)}
                              </kbd>
                            ))}
                          </span>
                        </Fragment>
                      ))}
                    </span>
                  </div>
                ))}
              </div>
            </section>
          ))}
        </div>
      </DialogContent>
    </Dialog>
  );
}
