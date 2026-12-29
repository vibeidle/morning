import { Check, Copy, ExternalLink, MapPin, Radio } from "lucide-react";
import { useState } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import { LocationMap, osmLink } from "@/components/location-map";
import { copyTextToClipboard } from "@/lib/clipboard";
import type { Location } from "@/lib/message-payload";
import { formatRelative } from "@/lib/utils";
import { CardFrame } from "./card-frame";

/** LocationCard renders coordinates on an embedded OpenStreetMap preview with copy & OSM links. */
export function LocationCard({ location }: { location: Location }) {
  useLocale();
  const [copied, setCopied] = useState(false);
  const known =
    location.latitude !== undefined &&
    location.longitude !== undefined &&
    (location.latitude !== 0 || location.longitude !== 0);
  const title = location.name || location.address || messageText.location;
  const coords = known ? `${location.latitude!.toFixed(5)}, ${location.longitude!.toFixed(5)}` : undefined;
  const mapPoint = known ? { lat: location.latitude!, lng: location.longitude!, name: title } : undefined;

  return (
    <CardFrame size="S">
      {mapPoint && (
        <a
          href={osmLink(mapPoint)}
          target="_blank"
          rel="noreferrer noopener"
          aria-label={formatMessage(messageText.openInMap, { title })}
          className="block overflow-hidden border-b border-border-subtle"
        >
          <LocationMap location={mapPoint} width={280} height={148} />
        </a>
      )}
      <div className="grid gap-1.5 p-3">
        <div className="flex items-start gap-2">
          <MapPin className="mt-0.5 size-4 shrink-0 text-primary" aria-hidden />
          <div className="grid min-w-0 flex-1 gap-0.5">
            <span className="line-clamp-2 text-sm font-medium text-foreground wrap-anywhere">{title}</span>
            {location.address && location.address !== location.name && (
              <span className="line-clamp-2 text-xs text-muted-foreground wrap-anywhere">{location.address}</span>
            )}
          </div>
        </div>

        {location.liveUntil && (
          <div className="flex items-center gap-1.5 text-[11px] font-medium text-success">
            <Radio className="size-3 shrink-0" aria-hidden />
            <span>{formatMessage(conversationText.liveLocationUntil, { time: formatRelative(location.liveUntil) || location.liveUntil })}</span>
          </div>
        )}

        {coords && mapPoint && (
          <div className="flex items-center justify-between gap-2 border-t border-border-subtle pt-1.5 text-[11px] text-muted-foreground">
            <span className="truncate tabular">{coords}</span>
            <div className="flex shrink-0 items-center gap-1">
              <button
                type="button"
                aria-label={conversationText.copyCoordinates}
                title={conversationText.copyCoordinates}
                onClick={() => {
                  void copyTextToClipboard(coords).then(() => {
                    setCopied(true);
                    setTimeout(() => setCopied(false), 1500);
                  });
                }}
                className="inline-flex size-6 items-center justify-center rounded-chip text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
              >
                {copied ? <Check className="size-3 text-success" aria-hidden /> : <Copy className="size-3" aria-hidden />}
              </button>
              <a
                href={osmLink(mapPoint)}
                target="_blank"
                rel="noreferrer noopener"
                aria-label={conversationText.openInOsm}
                title={conversationText.openInOsm}
                className="inline-flex size-6 items-center justify-center rounded-chip text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
              >
                <ExternalLink className="size-3" aria-hidden />
              </a>
            </div>
          </div>
        )}
      </div>
    </CardFrame>
  );
}
