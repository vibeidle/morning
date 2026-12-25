import { AlertTriangle, Ban, Check, Eye, Info, Shield, ShieldAlert } from "lucide-react";
import { getPermissionTierSpecs, type PermissionMode } from "@/lib/automations";
import { cn } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

function tierCardDesc(mode: PermissionMode): string {
  switch (mode) {
    case "read_only":
      return automationsText.permissionDescReadOnly;
    case "full_access":
      return automationsText.permissionDescFullAccess;
    default:
      return automationsText.permissionDescStandard;
  }
}

export interface PermissionTierPickerProps {
  value: PermissionMode;
  onChange: (mode: PermissionMode) => void;
  disabled?: boolean;
  ariaLabel?: string;
}

/**
 * PermissionTierPicker renders the shared 3-tier permission radio cards,
 * live Allowed/Blocked matrix, and full-access risk notice used by both
 * AutomationForm step 4 and AutomationDetailPage (SPEC §2.5, D-56).
 */
export function PermissionTierPicker({
  value,
  onChange,
  disabled = false,
  ariaLabel,
}: PermissionTierPickerProps) {
  useLocale();
  const tierSpecs = getPermissionTierSpecs();
  const activeTierSpec = tierSpecs.find((spec) => spec.mode === value) ?? tierSpecs[1];

  return (
    <div className="grid min-w-0 gap-2.5">
      <div className="@container min-w-0">
        <div
          role="radiogroup"
          aria-label={ariaLabel ?? automationsText.permissionModeLabel}
          className="grid gap-2 @[480px]:grid-cols-3"
        >
          {tierSpecs.map((spec) => {
            const selectedTier = value === spec.mode;
            const isFull = spec.mode === "full_access";
            const Icon = spec.mode === "read_only" ? Eye : isFull ? ShieldAlert : Shield;
            return (
              <button
                key={spec.mode}
                type="button"
                role="radio"
                aria-checked={selectedTier}
                disabled={disabled}
                data-permission-card={spec.mode}
                onClick={() => onChange(spec.mode)}
                className={cn(
                  "relative flex flex-col items-start gap-1.5 rounded-card border bg-card p-3 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-60",
                  selectedTier
                    ? isFull
                      ? "border-warning bg-warning-soft/50 ring-1 ring-warning"
                      : "border-primary ring-1 ring-primary"
                    : "border-border hover:border-ring",
                )}
              >
                <span className="flex flex-wrap items-center gap-1.5 pr-5">
                  <Icon
                    className={cn("size-4 shrink-0", isFull ? "text-warning" : "text-sidebar-foreground")}
                    aria-hidden
                  />
                  <span className="text-sm font-semibold text-foreground">{spec.label}</span>
                  {spec.mode === "standard" && spec.badge && (
                    <span className="rounded-chip bg-primary-soft px-1.5 py-0.5 text-[10px] font-medium text-primary">
                      {spec.badge}
                    </span>
                  )}
                </span>
                <span className="text-xs leading-relaxed text-sidebar-foreground">
                  {tierCardDesc(spec.mode)}
                </span>
                {selectedTier && (
                  <span
                    aria-hidden="true"
                    className={cn(
                      "absolute top-2.5 right-2.5 flex size-[18px] items-center justify-center rounded-pill text-primary-foreground",
                      isFull ? "bg-warning" : "bg-primary",
                    )}
                  >
                    <Check className="size-3" aria-hidden />
                  </span>
                )}
              </button>
            );
          })}
        </div>
      </div>

      <div
        data-permission-matrix={value}
        className="@container rounded-card border border-border-subtle bg-sidebar/60 p-3"
      >
        <div className="grid gap-3 @[440px]:grid-cols-2">
          <div className="grid content-start gap-1">
            <span className="flex items-center gap-1 text-[11px] font-semibold text-success">
              <Check className="size-3" aria-hidden />
              <span>{workbenchText.permAllowed}</span>
            </span>
            <p className="text-xs leading-relaxed text-foreground">{activeTierSpec.allow}</p>
          </div>
          <div className="grid content-start gap-1">
            <span className="flex items-center gap-1 text-[11px] font-semibold text-muted-foreground">
              <Ban className="size-3" aria-hidden />
              <span>{workbenchText.permBlocked}</span>
            </span>
            <p
              className={cn(
                "text-xs leading-relaxed",
                value === "full_access" ? "text-warning" : "text-muted-foreground",
              )}
            >
              {value === "full_access" ? automationsText.permissionNoBlocked : activeTierSpec.block}
            </p>
          </div>
        </div>
      </div>

      {value === "full_access" && activeTierSpec.warning ? (
        <div
          role="alert"
          data-full-access-warning=""
          className="flex items-start gap-2 rounded-card border border-warning/40 bg-warning-soft px-3 py-2.5 text-xs leading-relaxed text-warning"
        >
          <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
          <span>{activeTierSpec.warning}</span>
        </div>
      ) : (
        <div className="flex items-start gap-2 px-0.5 text-xs leading-relaxed text-sidebar-foreground">
          <Info className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
          <span>
            {value === "read_only"
              ? automationsText.permissionNoteReadOnly
              : automationsText.permissionNoteStandard}
          </span>
        </div>
      )}
    </div>
  );
}
