import { useEffect, useRef, useState } from "react";
import { Tip } from "@/components/ui/menu";
import { cn } from "@/lib/utils";

/** `label` is the compact text beside the track; `name`, when given, is what assistive tech announces. */
export type EffortStop = { value: string; label: string; name?: string };

export type EffortSliderProps = {
  /** Levels weakest first; empty draws the disabled track. */
  stops: readonly EffortStop[];
  value: string | undefined;
  onValueChange: (value: string) => void;
  ariaLabel: string;
  /** Shown in tooltip/title and announced when there are no stops. */
  emptyReason?: string;
  /** The level column fits the widest of these, so the track starts at one place for every model and level. */
  labelSizers: readonly string[];
  /** Announced when the value is not one of the stops. */
  unsetLabel?: string;
  /** Shown as the level, and announced unless `unsetLabel` says otherwise, when the value is no stop. */
  unsetText?: string;
  disabled?: boolean;
  /** Allows pointer or keyboard selection of the currently displayed stop to emit onValueChange (e.g. confirming a fitted level). */
  allowRecommit?: boolean;
  className?: string;
};

/** Thumb width in pixels; the first and last stops sit under its centre at each end. */
const THUMB_PX = 22;

const KEY_STEPS: Readonly<Record<string, number>> = {
  ArrowRight: 1,
  ArrowUp: 1,
  PageUp: 1,
  ArrowLeft: -1,
  ArrowDown: -1,
  PageDown: -1,
};

const GLIDE =
  "pointer-events-none absolute inset-y-0 left-0 w-[calc(100%-22px)] transition-transform duration-180 ease-[cubic-bezier(.22,.8,.3,1)] group-data-[dragging]/effort:transition-none motion-reduce:transition-none";

const along = (fraction: number, inset: number): string =>
  `calc(${inset}px + ${fraction} * (100% - ${THUMB_PX}px))`;

export function EffortSlider({
  stops,
  value,
  onValueChange,
  ariaLabel,
  emptyReason,
  labelSizers,
  unsetLabel,
  unsetText,
  disabled,
  allowRecommit,
  className,
}: EffortSliderProps) {
  const track = useRef<HTMLDivElement>(null);
  const capturedPointer = useRef<number | null>(null);
  const [tipOpen, setTipOpen] = useState(false);
  const [drag, setDrag] = useState<{
    pointerId: number;
    value: string | undefined;
    x: number;
    moved: boolean;
    f: number;
    stopsKey: string;
  } | null>(null);

  const count = stops.length;
  const stopsKey = stops.map((stop) => stop.value).join("\u0000");
  const empty = count === 0;
  const off = Boolean(disabled) || empty;
  const canShowTip = empty && Boolean(emptyReason);

  if (off && drag !== null) {
    setDrag(null);
  }
  if (!canShowTip && tipOpen) {
    setTipOpen(false);
  }

  useEffect(() => {
    if (!off || capturedPointer.current === null) {
      return;
    }
    const pointerId = capturedPointer.current;
    capturedPointer.current = null;
    try {
      if (track.current?.hasPointerCapture?.(pointerId)) {
        track.current.releasePointerCapture(pointerId);
      }
    } catch {
      void 0;
    }
  }, [off]);

  const activeDrag = off ? null : drag;
  const fractionOf = (index: number): number => (count <= 1 ? 0 : index / (count - 1));
  const valueIndex = stops.findIndex((stop) => stop.value === value);
  const dragIndex = activeDrag ? stops.findIndex((stop) => stop.value === activeDrag.value) : -1;
  const index = dragIndex !== -1 ? dragIndex : valueIndex;
  const f =
    empty || index < 0
      ? 0
      : dragIndex !== -1 && activeDrag?.moved && activeDrag.stopsKey === stopsKey
        ? activeDrag.f
        : fractionOf(index);
  const current = empty || index < 0 ? undefined : stops[index];
  const unplaced = !empty && index < 0;
  const glide = { transform: `translateX(${f * 100}%)` };

  const commit = (next: number, force = false): void => {
    const stop = stops[next];
    if (!stop || (next === valueIndex && stop.value === value && !force)) {
      return;
    }
    onValueChange(stop.value);
  };

  const pointAt = (clientX: number): { f: number; index: number } => {
    const rect = track.current?.getBoundingClientRect();
    if (!rect || rect.width <= THUMB_PX) {
      return { f: 0, index: 0 };
    }
    const raw = (clientX - rect.left - THUMB_PX / 2) / (rect.width - THUMB_PX);
    const fraction = Math.min(1, Math.max(0, raw));
    return { f: fraction, index: Math.round(fraction * (count - 1)) };
  };

  const row = (
    <div className={cn("flex min-w-0 flex-1 items-center gap-2", className)}>
      <span aria-hidden className="relative grid max-w-24 shrink-0 text-xs font-medium">
        {labelSizers.map((label, sizer) => (
          <span key={`${sizer}-${label}`} className="invisible col-start-1 row-start-1 whitespace-nowrap">
            {label}
          </span>
        ))}
        <span
          data-effort-label=""
          className={cn(
            "col-start-1 row-start-1 truncate transition-opacity duration-180 ease-out motion-reduce:transition-none",
            labelSizers.length > 0 && "absolute inset-0",
            off ? "text-muted-foreground" : "text-foreground",
          )}
        >
          {current?.label ?? (empty ? undefined : unsetText) ?? "—"}
        </span>
      </span>
      <div
        ref={track}
        role="slider"
        data-reasoning-slider=""
        aria-label={ariaLabel}
        aria-orientation="horizontal"
        aria-disabled={off || undefined}
        aria-valuemin={empty ? undefined : 0}
        aria-valuemax={empty ? undefined : count - 1}
        aria-valuenow={empty ? undefined : Math.max(0, index)}
        aria-valuetext={
          current ? (current.name ?? current.label) : (unsetLabel ?? unsetText ?? emptyReason)
        }
        title={empty ? (unsetLabel ?? emptyReason) : undefined}
        tabIndex={off ? undefined : 0}
        data-dragging={activeDrag?.moved || undefined}
        className={cn(
          "group/effort relative h-7 min-w-0 flex-1 touch-none select-none outline-none",
          off ? "cursor-not-allowed opacity-50" : "cursor-pointer",
          "transition-opacity duration-180 ease-out motion-reduce:transition-none",
        )}
        onPointerDown={(event) => {
          if (off || drag || event.button !== 0) {
            return;
          }
          event.preventDefault();
          event.currentTarget.focus({ preventScroll: true });
          try {
            event.currentTarget.setPointerCapture(event.pointerId);
            capturedPointer.current = event.pointerId;
          } catch {
            void 0;
          }
          const at = pointAt(event.clientX);
          setDrag({
            pointerId: event.pointerId,
            x: event.clientX,
            moved: false,
            value: stops[at.index]?.value,
            f: fractionOf(at.index),
            stopsKey,
          });
        }}
        onPointerMove={(event) => {
          if (off) {
            if (drag !== null) {
              setDrag(null);
            }
            return;
          }
          if (
            drag?.pointerId !== event.pointerId ||
            (!drag.moved && Math.abs(event.clientX - drag.x) < 3)
          ) {
            return;
          }
          const at = pointAt(event.clientX);
          setDrag({ ...drag, moved: true, value: stops[at.index]?.value, f: at.f, stopsKey });
        }}
        onPointerUp={(event) => {
          if (capturedPointer.current === event.pointerId) {
            capturedPointer.current = null;
          }
          if (drag?.pointerId !== event.pointerId) {
            return;
          }
          setDrag(null);
          const next = stops.findIndex((stop) => stop.value === drag.value);
          if (!off && next !== -1) {
            commit(next, Boolean(allowRecommit));
          }
        }}
        onPointerCancel={(event) => {
          if (capturedPointer.current === event.pointerId) {
            capturedPointer.current = null;
          }
          if (drag?.pointerId === event.pointerId) {
            setDrag(null);
          }
        }}
        onLostPointerCapture={(event) => {
          if (capturedPointer.current === event.pointerId) {
            capturedPointer.current = null;
          }
          if (drag?.pointerId === event.pointerId) {
            setDrag(null);
          }
        }}
        onKeyDown={(event) => {
          if (off) {
            return;
          }
          const step = KEY_STEPS[event.key];
          const next =
            step !== undefined
              ? Math.min(count - 1, Math.max(0, valueIndex + step))
              : event.key === "Home"
                ? 0
                : event.key === "End"
                  ? count - 1
                  : null;
          if (next === null) {
            return;
          }
          event.preventDefault();
          commit(next, Boolean(allowRecommit));
        }}
      >
        <span
          aria-hidden
          className={cn(
            "absolute inset-x-0 top-1.5 h-4 overflow-hidden rounded-full bg-primary/20 transition-colors duration-150 ease-out motion-reduce:transition-none",
            !off && "group-hover/effort:bg-primary/28",
            unplaced &&
              !off &&
              "outline-ring outline-offset-1 group-focus-visible/effort:outline-2 group-focus-visible/effort:ring-1 group-focus-visible/effort:ring-primary/65",
          )}
        >
          {!empty && (
            <span className={cn(GLIDE, unplaced && "invisible")} style={glide}>
              <span className="absolute inset-y-0 right-[calc(100%-11px)] w-[1000%] rounded-full bg-primary" />
            </span>
          )}
        </span>
        {stops.map((stop, stopIndex) => (
          <span
            key={stop.value}
            aria-hidden
            data-effort-stop={stop.value}
            data-on={(!unplaced && fractionOf(stopIndex) <= f + 0.001) || undefined}
            className="absolute top-3 -ml-0.5 size-1 rounded-full bg-primary/45 transition-colors duration-180 ease-out data-[on]:bg-primary-foreground/70 motion-reduce:transition-none"
            style={{ left: along(fractionOf(stopIndex), THUMB_PX / 2) }}
          />
        ))}
        {!empty && (
          <span
            aria-hidden
            data-effort-thumb=""
            style={{ left: along(f, 0) }}
            className={cn(
              "pointer-events-none absolute top-0.75 size-5.5 rounded-full bg-primary-foreground shadow-sm ring-1 ring-primary/40 outline-ring outline-offset-1",
              "transition-[left,box-shadow,outline-color] duration-180 ease-[cubic-bezier(.22,.8,.3,1)] group-data-[dragging]/effort:transition-none motion-reduce:transition-none",
              unplaced && "invisible",
              !off &&
                "group-hover/effort:shadow-md group-hover/effort:ring-primary/65 group-data-[dragging]/effort:shadow-md group-data-[dragging]/effort:ring-primary/65 group-focus-visible/effort:outline-2 group-focus-visible/effort:ring-primary/65",
            )}
          />
        )}
      </div>
    </div>
  );

  return (
    <Tip
      content={emptyReason ?? ""}
      open={canShowTip ? tipOpen : false}
      onOpenChange={(next) => setTipOpen(canShowTip ? next : false)}
    >
      {row}
    </Tip>
  );
}
