import { icons, type LucideIcon } from "lucide-react";

const LUCIDE_ALIASES: Record<string, string> = {
  "alert-triangle": "TriangleAlert",
  "bar-chart-3": "ChartColumn",
  "check-circle": "CircleCheck",
  "check-circle-2": "CircleCheck",
  "loader-2": "LoaderCircle",
  "more-horizontal": "Ellipsis",
  "more-vertical": "EllipsisVertical",
  "trash-2": "Trash",
};

function kebabToPascal(name: string): string {
  return name
    .split("-")
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join("");
}

/** Resolves any lowercase kebab-case Lucide icon name (or legacy alias) against lucide-react's full icon catalog. */
export function resolveLucideIconFromCatalog(name: string): LucideIcon | null {
  const normalized = name.trim().toLowerCase();
  if (!normalized) return null;
  const alias = Object.hasOwn(LUCIDE_ALIASES, normalized) ? LUCIDE_ALIASES[normalized] : undefined;
  if (alias && Object.hasOwn(icons, alias)) {
    return icons[alias as keyof typeof icons];
  }
  const pascal = kebabToPascal(normalized);
  if (Object.hasOwn(icons, pascal)) {
    return icons[pascal as keyof typeof icons];
  }
  return null;
}
