import type { Entity } from "./message-payload";

export type ActiveEntity = Entity | { type: "__quote_highlight"; offset: number; length: number };

export type TextSegment = {
  start: number;
  end: number;
  text: string;
  entities: ActiveEntity[];
};

function isHighSurrogate(codeUnit: number): boolean {
  return codeUnit >= 0xd800 && codeUnit <= 0xdbff;
}

function isLowSurrogate(codeUnit: number): boolean {
  return codeUnit >= 0xdc00 && codeUnit <= 0xdfff;
}

/** Report whether splitting a JS string at UTF-16 index pos would cut through a surrogate pair. */
export function splitsSurrogatePair(text: string, pos: number): boolean {
  if (pos <= 0 || pos >= text.length) return false;
  return isHighSurrogate(text.charCodeAt(pos - 1)) && isLowSurrogate(text.charCodeAt(pos));
}

/**
 * Shift UTF-16 entity ranges after stripping a leading substring of length strippedOffset
 * and clamping to nextText. Entities that fall completely outside or split a surrogate pair are dropped.
 */
export function shiftEntities(
  entities: readonly Entity[] | undefined,
  strippedOffset: number,
  nextText: string,
): Entity[] | undefined {
  if (!entities) return undefined;
  if (entities.length === 0) return [];
  const out: Entity[] = [];
  for (const entity of entities) {
    const rawStart = entity.offset - strippedOffset;
    const rawEnd = entity.offset + entity.length - strippedOffset;
    const start = Math.max(0, rawStart);
    const end = Math.min(nextText.length, rawEnd);
    if (end <= start) continue;
    if (splitsSurrogatePair(nextText, start) || splitsSurrogatePair(nextText, end)) continue;
    out.push({ ...entity, offset: start, length: end - start });
  }
  return out;
}

/**
 * Split text strictly by UTF-16 code-unit offsets into non-overlapping segments carrying all active entities.
 * Optionally overlays an exact substring quote highlight.
 */
export function buildEntitySegments(
  text: string,
  entities?: readonly Entity[],
  highlightExcerpt?: string,
): TextSegment[] {
  if (!text) return [];
  const merged: ActiveEntity[] = entities ? [...entities] : [];
  if (highlightExcerpt) {
    const trimmed = highlightExcerpt.trim();
    const idx = trimmed ? text.indexOf(trimmed) : -1;
    if (idx >= 0 && !splitsSurrogatePair(text, idx) && !splitsSurrogatePair(text, idx + trimmed.length)) {
      merged.push({ type: "__quote_highlight", offset: idx, length: trimmed.length });
    }
  }
  const valid = merged
    .filter((e) => {
      if (!Number.isFinite(e.offset) || !Number.isFinite(e.length) || e.length <= 0 || e.offset < 0 || e.offset >= text.length) {
        return false;
      }
      const end = Math.min(text.length, e.offset + e.length);
      return end > e.offset && !splitsSurrogatePair(text, e.offset) && !splitsSurrogatePair(text, end);
    })
    .map((e) => ({
      ...e,
      end: Math.min(text.length, e.offset + e.length),
    }));

  if (valid.length === 0) {
    return [{ start: 0, end: text.length, text, entities: [] }];
  }

  const boundarySet = new Set<number>([0, text.length]);
  for (const e of valid) {
    boundarySet.add(e.offset);
    boundarySet.add(e.end);
  }
  const boundaries = Array.from(boundarySet).sort((a, b) => a - b);
  const segments: TextSegment[] = [];
  for (let i = 0; i < boundaries.length - 1; i += 1) {
    const start = boundaries[i];
    const end = boundaries[i + 1];
    if (start >= end) continue;
    segments.push({
      start,
      end,
      text: text.slice(start, end),
      entities: valid.filter((e) => e.offset <= start && e.end >= end),
    });
  }
  return segments;
}
