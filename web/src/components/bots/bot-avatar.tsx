import { useState, type ReactNode } from "react";
import { resolveBotAvatar } from "@/lib/bot-avatar";
import {
  BOT_AVATAR_SHAPES,
  BOT_AVATAR_VIEWBOX,
  BOT_AVATAR_XS_VIEWBOX,
  type BotAvatarShape,
} from "@/lib/bot-avatar-shapes";
import { cn } from "@/lib/utils";

export type BotAvatarSize = "xs" | "sm" | "md" | "lg";

const SIZE_CLASSES: Record<BotAvatarSize, string> = {
  xs: "size-[18px] rounded-[5px]",
  sm: "size-5 rounded-[5px]",
  md: "size-7 rounded-[7px]",
  lg: "size-[52px] rounded-[14px]",
};

function renderShape(shape: BotAvatarShape, key: string): ReactNode {
  if (shape.tag === "path") {
    return <path key={key} d={shape.d} fill={shape.fill} />;
  }
  return (
    <rect
      key={key}
      x={shape.x}
      y={shape.y}
      width={shape.width}
      height={shape.height}
      rx={shape.rx}
      fill={shape.fill}
    />
  );
}

export interface BotAvatarProps {
  id?: string;
  avatar?: string;
  name?: string;
  size?: BotAvatarSize;
  disabled?: boolean;
  className?: string;
}

/** BotAvatar renders a Style D rounded micro-pixel SVG preset or external image avatar for a Bot. */
export function BotAvatar({ id, avatar, name, size = "md", disabled = false, className }: BotAvatarProps) {
  const [failedSrc, setFailedSrc] = useState<string | null>(null);
  const trimmedName = (name ?? "").trim();
  const resolved = resolveBotAvatar({ id, avatar, name: trimmedName });
  const showImage = resolved.kind === "image" && failedSrc !== resolved.src;
  const preset = resolved.kind === "preset" ? resolved.preset : resolved.fallback;
  const viewBox = size === "xs" ? BOT_AVATAR_XS_VIEWBOX : BOT_AVATAR_VIEWBOX;

  return (
    <span
      aria-hidden="true"
      data-bot-avatar={trimmedName || id?.trim() || ""}
      data-bot-avatar-preset={`${preset.mascot}/${preset.color}`}
      data-bot-avatar-bg={showImage ? undefined : preset.color}
      className={cn(
        "inline-flex shrink-0 select-none items-center justify-center overflow-hidden",
        SIZE_CLASSES[size],
        disabled && "grayscale opacity-50",
        className,
      )}
    >
      {showImage ? (
        <img
          src={resolved.src}
          alt=""
          className="size-full object-cover"
          onError={() => setFailedSrc(resolved.src)}
        />
      ) : (
        <svg viewBox={viewBox} aria-hidden="true" className="block size-full">
          {BOT_AVATAR_SHAPES[preset.mascot].map((shape, idx) => renderShape(shape, `${preset.mascot}-${idx}`))}
        </svg>
      )}
    </span>
  );
}
