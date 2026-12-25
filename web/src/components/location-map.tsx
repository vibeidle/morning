import { MapPin } from "lucide-react";
import { tileOf } from "@/lib/message-payload";

const ZOOM = 15;
const TILE = 256;
const WIDTH = 288;
const HEIGHT = 144;

/** osmLink opens the point on openstreetmap.org with a marker. */
export function osmLink({ lat, lng }: { lat: number; lng: number }): string {
  return `https://www.openstreetmap.org/?mlat=${lat}&mlon=${lng}#map=${ZOOM + 1}/${lat}/${lng}`;
}

/**
 * LocationMap draws the point from OpenStreetMap's public tiles, which need no key. Tiles are
 * loaded by the viewer's browser from tile.openstreetmap.org. Its policy requires attribution
 * and a Referer: tile requests send only the origin, never a path containing Channel or session IDs.
 * Coordinates are shown as the source gave them, without datum conversion.
 */
export function LocationMap({ location }: { location: { lat: number; lng: number } }) {
  const center = tileOf(location.lat, location.lng, ZOOM);
  const left = center.x * TILE - WIDTH / 2;
  const top = center.y * TILE - HEIGHT / 2;
  const tiles: { x: number; y: number }[] = [];
  for (let x = Math.floor(left / TILE); x <= Math.floor((left + WIDTH) / TILE); x++) {
    for (let y = Math.floor(top / TILE); y <= Math.floor((top + HEIGHT) / TILE); y++) tiles.push({ x, y });
  }
  const max = 2 ** ZOOM;
  return (
    <div className="relative overflow-hidden bg-muted" style={{ width: WIDTH, height: HEIGHT }} aria-hidden>
      {tiles.map(({ x, y }) => (
        <img
          key={`${x}/${y}`}
          src={`https://tile.openstreetmap.org/${ZOOM}/${((x % max) + max) % max}/${y}.png`}
          alt=""
          draggable={false}
          loading="lazy"
          referrerPolicy="strict-origin"
          className="absolute max-w-none select-none"
          style={{ width: TILE, height: TILE, left: x * TILE - left, top: y * TILE - top }}
        />
      ))}
      <MapPin className="absolute size-7 -translate-x-1/2 -translate-y-full fill-destructive text-background drop-shadow" style={{ left: WIDTH / 2, top: HEIGHT / 2 }} />
      <span className="absolute right-0 bottom-0 rounded-tl bg-background/80 px-1 text-[10px] text-muted-foreground">© OpenStreetMap contributors</span>
    </div>
  );
}
