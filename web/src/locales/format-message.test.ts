import { expect, it } from "vitest";
import { formatMessage } from "./format-message";

it.each(["$&", "$'", "$`", "$$", "$1", "North"])("inserts %s literally", name => {
  expect(formatMessage("Delete “{name}”?", { name })).toBe(`Delete “${name}”?`);
});

it("fills repeated and reordered slots without expanding slots inside values", () => {
  expect(formatMessage("{count} rows use {name}; {count} will be updated.", { name: "Keep {count}", count: 2 }))
    .toBe("2 rows use Keep {count}; 2 will be updated.");
  expect(formatMessage("{count} · {name} · {missing} · {constructor}", { name: "", count: 0 }))
    .toBe("0 ·  · {missing} · {constructor}");
});
