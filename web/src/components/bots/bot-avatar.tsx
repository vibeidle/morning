import { useState, type ReactNode } from "react";
import { resolveBotAvatar } from "@/lib/bot-avatar";
import { BOT_AVATAR_SHAPES, type BotAvatarShape } from "@/lib/bot-avatar-shapes";
import { cn } from "@/lib/utils";

export type BotAvatarSize = "xs" | "sm" | "md" | "lg";

const SIZE_CLASSES: Record<BotAvatarSize, string> = {
  xs: "size-[18px] rounded-[5px]",
  sm: "size-5 rounded-[5px]",
  md: "size-7 rounded-[7px]",
  lg: "size-[52px] rounded-[14px]",
};

const DETAIL_MODE: Record<BotAvatarSize, "hide" | "show"> = {
  xs: "hide",
  sm: "hide",
  md: "show",
  lg: "show",
};

function renderShape(shape: BotAvatarShape, key: string): ReactNode {
  if (shape.tag === "g") {
    return (
      <g key={key} transform={shape.transform}>
        {shape.children.map((child, idx) => renderShape(child, `${key}-${idx}`))}
      </g>
    );
  }
  const detailClass = shape.detail ? "bot-avatar-detail" : undefined;
  if (shape.tag === "path") {
    return (
      <path
        key={key}
        className={detailClass}
        d={shape.d}
        fill={shape.fill}
        stroke={shape.stroke}
        strokeWidth={shape.strokeWidth}
        strokeLinecap={shape.strokeLinecap}
        strokeLinejoin={shape.strokeLinejoin}
        transform={shape.transform}
        opacity={shape.opacity}
      />
    );
  }
  if (shape.tag === "ellipse") {
    return (
      <ellipse
        key={key}
        className={detailClass}
        cx={shape.cx}
        cy={shape.cy}
        rx={shape.rx}
        ry={shape.ry}
        fill={shape.fill}
        opacity={shape.opacity}
      />
    );
  }
  if (shape.tag === "circle") {
    return (
      <circle
        key={key}
        className={detailClass}
        cx={shape.cx}
        cy={shape.cy}
        r={shape.r}
        fill={shape.fill}
        opacity={shape.opacity}
      />
    );
  }
  return (
    <rect
      key={key}
      className={detailClass}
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

/** BotAvatar renders a flat geometric cartoon SVG preset or external image avatar for a Bot. */
export function BotAvatar({ id, avatar, name, size = "md", disabled = false, className }: BotAvatarProps) {
  const [failedSrc, setFailedSrc] = useState<string | null>(null);
  const trimmedName = (name ?? "").trim();
  const resolved = resolveBotAvatar({ id, avatar, name: trimmedName });
  const showImage = resolved.kind === "image" && failedSrc !== resolved.src;
  const preset = resolved.kind === "preset" ? resolved.preset : resolved.fallback;

  return (
    <span
      aria-hidden="true"
      data-bot-avatar={trimmedName || id?.trim() || ""}
      data-bot-avatar-preset={`${preset.mascot}/${preset.color}`}
      data-bot-avatar-bg={showImage ? undefined : preset.color}
      data-bot-avatar-detail={DETAIL_MODE[size]}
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
        <svg viewBox="0 0 32 32" aria-hidden="true" className="block size-full">
          {BOT_AVATAR_SHAPES[preset.mascot].map((shape, idx) => renderShape(shape, `${preset.mascot}-${idx}`))}
        </svg>
      )}
    </span>
  );
}
