import { type MCPMode } from "@/lib/mcp";
import { cn } from "@/lib/utils";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

export interface MCPModeSegmentedProps {
  value: MCPMode;
  onChange: (next: MCPMode) => void;
  disabled?: boolean;
  size?: "sm" | "default";
  ariaLabel?: string;
  className?: string;
}

/**
 * MCPModeSegmented renders the 3-way server default availability segmented control
 * (Off | On | On demand) aligned with the Main and ServerDetail prototypes.
 */
export function MCPModeSegmented({
  value,
  onChange,
  disabled = false,
  size = "default",
  ariaLabel,
  className,
}: MCPModeSegmentedProps) {
  useLocale();
  const options: { value: MCPMode; label: string }[] = [
    { value: "disabled", label: mcpText.modeOff },
    { value: "enabled", label: mcpText.modeOn },
    { value: "on_demand", label: mcpText.modeOnDemand },
  ];

  return (
    <div
      role="radiogroup"
      aria-label={ariaLabel ?? mcpText.defaultAvailability}
      className={cn(
        "inline-flex shrink-0 items-center gap-0.5 rounded-card bg-seg-track p-0.5",
        className,
      )}
    >
      {options.map((option) => {
        const active = value === option.value;
        return (
          <button
            key={option.value}
            type="button"
            role="radio"
            aria-checked={active}
            disabled={disabled}
            onClick={() => {
              if (!disabled && !active) onChange(option.value);
            }}
            className={cn(
              "inline-flex items-center justify-center rounded-control text-xs whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50",
              size === "sm" ? "h-6 px-2.5" : "h-7 px-3",
              active
                ? "bg-sidebar-active font-medium text-foreground shadow-xs"
                : "text-sidebar-foreground hover:text-foreground",
            )}
          >
            {option.label}
          </button>
        );
      })}
    </div>
  );
}
