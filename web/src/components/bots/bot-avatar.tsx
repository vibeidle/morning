import { botAvatarTone, botInitials } from "@/lib/bots";
import { cn } from "@/lib/utils";

export type BotAvatarSize = "xs" | "sm" | "md" | "lg";

const SIZE_CLASSES: Record<BotAvatarSize, string> = {
  xs: "size-4 rounded-[4px] text-[9.5px]",
  sm: "size-5 rounded-[5px] text-[10.5px]",
  md: "size-7 rounded-[7px] text-xs",
  lg: "size-[52px] rounded-[14px] text-[22px]",
};

export interface BotAvatarProps {
  name?: string;
  size?: BotAvatarSize;
  fallback?: string;
  className?: string;
}

/** BotAvatar renders a deterministic name-tinted initial badge for a Bot. */
export function BotAvatar({ name, size = "md", fallback, className }: BotAvatarProps) {
  const trimmed = (name ?? "").trim();
  const initial = trimmed ? botInitials(trimmed) : (fallback ?? botInitials(""));
  return (
    <span
      aria-hidden="true"
      data-bot-avatar={trimmed}
      className={cn(
        "inline-flex shrink-0 select-none items-center justify-center border font-semibold leading-none",
        SIZE_CLASSES[size],
        botAvatarTone(trimmed),
        className,
      )}
    >
      {initial}
    </span>
  );
}
