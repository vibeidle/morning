import { useLocale } from "@/locales/runtime";
import type { Reaction } from "@/lib/message-payload";
import { cn, mediaHref } from "@/lib/utils";
import { formatCompactCount } from "../cards/card-frame";

/** ReactionsBar displays read-only message reactions with chosen highlight and custom media:// emojis. */
export function ReactionsBar({ reactions }: { reactions: readonly Reaction[] }) {
  useLocale();
  if (reactions.length === 0) return null;

  return (
    <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
      {reactions.map((item, idx) => {
        const imgHref = mediaHref(item.image);
        const label = item.name || item.emoji || "reaction";
        return (
          <span
            key={`${item.emoji ?? ""}-${item.image ?? ""}-${item.name ?? ""}-${idx}`}
            title={item.name}
            aria-label={`${label} ${item.count}`}
            className={cn(
              "inline-flex h-6 items-center gap-1 rounded-pill border px-2 text-xs tabular select-none",
              item.chosen
                ? "border-primary/40 bg-highlight font-medium text-foreground"
                : "border-border bg-muted/50 text-muted-foreground",
            )}
          >
            {imgHref ? (
              <img src={imgHref} alt={item.name || ""} referrerPolicy="no-referrer" className="size-3.5 object-contain" />
            ) : (
              <span className="leading-none">{item.emoji || item.name}</span>
            )}
            <span>{formatCompactCount(item.count)}</span>
          </span>
        );
      })}
    </div>
  );
}
