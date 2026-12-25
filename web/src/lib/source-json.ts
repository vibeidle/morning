import { wt } from "@/locales/workspace";

const raw = JSON as JSON & { rawJSON(source: string): unknown };

class ExactNumber {
  constructor(private readonly source: string) {}

  toJSON() {
    return raw.rawJSON(this.source);
  }
}

const originalMembers = new WeakMap<object, Map<string, string>>();

function parse(source: string, mode: { originalCells?: boolean } | { path: readonly string[] }): unknown {
  const workspace = !("path" in mode);
  const originalCells = workspace && mode.originalCells;
  const token =
    /\s*("(?:[^"\\\u0000-\u001f]|\\.)*"|-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?|true|false|null|[{}[\],:])/y;
  let offset = 0;
  const invalid = (): never => {
    throw new Error(wt("InvalidJSON"));
  };
  function next() {
    token.lastIndex = offset;
    const match = token.exec(source);
    if (!match || /[^\x20\t\r\n]/.test(match[0].slice(0, -match[1].length))) return invalid();
    offset = token.lastIndex;
    return match[1];
  }
  function read(text: string, path?: readonly string[], cellMap = false): unknown {
    if (text === "{" || text === "[") {
      const array = text === "[",
        end = array ? "]" : "}";
      const items: unknown[] = [],
        members: Record<string, unknown> = Object.create(null);
      const sources = cellMap && !array ? new Map<string, string>() : undefined;
      let item = next();
      if (item !== end)
        for (;;) {
          if (array) items.push(read(item, path, cellMap));
          else {
            if (!item.startsWith('"')) return invalid();
            const key: string = JSON.parse(item);
            if (workspace && Object.hasOwn(members, key)) throw new Error(wt("DuplicateKey"));
            if (next() !== ":") return invalid();
            const first = next();
            const start = offset - first.length;
            const remaining = path?.[0] === key ? path.slice(1) : undefined;
            const value = read(first, remaining, originalCells && (key === "rows" || key === "values"));
            members[key] = remaining?.length === 0 ? { value, source: source.slice(start, offset) } : value;
            sources?.set(key, source.slice(start, offset));
          }
          const separator = next();
          if (separator === end) break;
          if (separator !== ",") return invalid();
          item = next();
        }
      if (sources) originalMembers.set(members, sources);
      return array ? items : members;
    }
    if (/[\]}:,]/.test(text[0])) return invalid();
    const value: unknown = JSON.parse(text);
    return typeof value === "number" && JSON.stringify(value) !== text ? new ExactNumber(text) : value;
  }
  const value = read(next(), "path" in mode ? mode.path : undefined, originalCells);
  if (!/^[\x20\t\r\n]*$/.test(source.slice(offset))) return invalid();
  return value;
}

export function parseCellJSON(source: string): unknown {
  return parse(source, {});
}

export function parseOriginalJSON(source: string): unknown {
  return parse(source, { originalCells: true });
}

export function originalMemberJSON(record: Record<string, unknown>, name: string): string {
  return originalMembers.get(record)?.get(name) ?? JSON.stringify(record[name]);
}

export type Sourced<T> = { value: T; source: string };

export function parseWithFieldSource(source: string, path: readonly string[]): unknown {
  return parse(source, { path });
}

export const numberToken = (value: unknown) => typeof value === "number" || value instanceof ExactNumber;
