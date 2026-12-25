import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

export function Progress({ className, ...props }: ComponentProps<"progress">) {
  return <progress className={cn(
    "block h-1 w-full appearance-none overflow-hidden rounded-pill bg-muted",
    "[&::-webkit-progress-bar]:bg-transparent [&::-webkit-progress-value]:bg-primary [&::-moz-progress-bar]:bg-primary",
    "indeterminate:bg-primary-soft motion-safe:indeterminate:animate-pulse",
    className,
  )} {...props} />;
}
