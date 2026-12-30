import type { ReactNode } from "react";
import { getLocale } from "@/locales/locale-state";
import { cn } from "@/lib/utils";

export type CardSize = "S" | "M" | "L";

const sizeClasses: Record<CardSize, string> = {
  S: "w-[280px]",
  M: "w-[380px]",
  L: "w-[460px]",
};

/** CardFrame provides the consistent bordered surface and width preset for structured IM cards. */
export function CardFrame({
  size = "M",
  className,
  children,
}: {
  size?: CardSize;
  className?: string;
  children: ReactNode;
}) {
  return (
    <div className={cn("max-w-full overflow-hidden rounded-card border bg-card", sizeClasses[size], className)}>
      {children}
    </div>
  );
}

/** Format large integer counts compactly in the active locale without fabricating zero values. */
export function formatCompactCount(count: number): string {
  const locale = getLocale();
  if (locale === "zh-Hans") {
    if (count >= 100_000_000) return `${(count / 100_000_000).toFixed(1).replace(/\.0$/, "")} 亿`;
    if (count >= 10_000) return `${(count / 10_000).toFixed(1).replace(/\.0$/, "")} 万`;
    return count.toLocaleString("zh-CN");
  }
  if (count >= 1_000_000) return `${(count / 1_000_000).toFixed(1).replace(/\.0$/, "")}M`;
  if (count >= 1_000) return `${(count / 1_000).toFixed(1).replace(/\.0$/, "")}K`;
  return count.toLocaleString("en-US");
}
