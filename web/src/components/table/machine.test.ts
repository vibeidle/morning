import { expect, it } from "vitest";
import { computeMoveTarget, gridBounds, gridMachine, resolveOptionChoice, type GridState } from "./machine";

const rows = ["r1", "r2", "r3"];
const fields = ["title", "notes", "amount"];

it("keeps a chosen property type until the name is submitted or cancelled", () => {
  const adding = gridMachine({}, { type: "addProperty", kind: "date" });
  expect(adding.adding).toBe("date");
  expect(gridMachine(adding, { type: "addProperty" }).adding).toBeUndefined();
});
const start: GridState = { cell: { rowID: "r2", fieldID: "notes" } };

it.each([
  ["ArrowLeft", 0, -1, "r2", "title"],
  ["ArrowRight", 0, 1, "r2", "amount"],
  ["ArrowUp", -1, 0, "r1", "notes"],
  ["ArrowDown", 1, 0, "r3", "notes"],
  ["Tab", 0, 1, "r2", "amount"],
  ["Shift+Tab", 0, -1, "r2", "title"],
  ["Home", 0, -10, "r2", "title"],
  ["End", 0, 10, "r2", "amount"],
  ["Ctrl+Home", -10, -10, "r1", "title"],
  ["Ctrl+End", 10, 10, "r3", "amount"],
  ["PageUp", -10, 0, "r1", "notes"],
  ["PageDown", 10, 0, "r3", "notes"],
])("moves selection for %s", (_key, rowDelta, fieldDelta, rowID, fieldID) => {
  expect(gridMachine(start, { type: "move", rows, fields, rowDelta, fieldDelta }).cell).toEqual({ rowID, fieldID });
});

it("retains typed and composed drafts, cancels without a commit, and commits the selected identity", () => {
  const editing = gridMachine(start, { type: "edit", value: "Dune", original: "Dune" });
  expect(editing.editing).toEqual({ cell: start.cell, value: "Dune", original: "Dune" });
  const composed = gridMachine(editing, { type: "composition", value: "沙丘" });
  expect(composed.editing?.value).toBe("沙丘");
  expect(gridMachine(composed, { type: "cancel" })).toEqual({ cell: start.cell });
  expect(gridMachine(composed, { type: "commit" })).toEqual({ cell: start.cell });
});

it("wraps Tab across rows but clamps horizontal arrow navigation", () => {
  const state = { cell: { rowID: "r2", fieldID: "amount" } };
  const move = { type: "move", rows, fields, rowDelta: 0, fieldDelta: 1 } as const;
  expect(gridMachine(state, move)).toEqual(state);
  expect(gridMachine(state, { ...move, wrap: true }).cell).toEqual({ rowID: "r3", fieldID: "title" });
});

it("extends a range with Shift+Arrow and selects the whole loaded grid with Ctrl+A", () => {
  const extended = gridMachine(start, { type: "move", rows, fields, rowDelta: -1, fieldDelta: 0, extend: true });
  expect(gridBounds(extended, rows, fields)).toEqual({ top: 0, bottom: 1, left: 1, right: 1 });
  expect(gridBounds(gridMachine(extended, { type: "all", rows, fields }), rows, fields)).toEqual({ top: 0, bottom: 2, left: 0, right: 2 });
  expect(gridMachine(extended, { type: "clear" })).toEqual({});
});

it("clamps movement to the loaded grid bounds", () => {
  const last: GridState = { cell: { rowID: "r3", fieldID: "amount" } };
  expect(gridMachine(last, { type: "move", rows, fields, rowDelta: 0, fieldDelta: 1 }).cell).toEqual(last.cell);
  expect(gridMachine({ cell: { rowID: "gone", fieldID: "amount" } }, { type: "move", rows, fields, rowDelta: 1, fieldDelta: 0 })).toEqual({ cell: { rowID: "gone", fieldID: "amount" } });
});

it("retargets a just-created row from its temporary identity", () => {
  const editing = gridMachine({ cell: { rowID: "tmp", fieldID: "title" } }, { type: "edit", value: "draft", original: "" });
  expect(gridMachine(editing, { type: "replaceRow", from: "tmp", to: "r4" })).toEqual({
    cell: { rowID: "r4", fieldID: "title" },
    editing: { cell: { rowID: "r4", fieldID: "title" }, value: "draft", original: "" },
  });
});

it("keeps multi-select toggles and a created name in one editable draft", () => {
  const editing = gridMachine({ cell: { rowID: "r1", fieldID: "tags" } }, { type: "editOptions", original: ["pilot"], selected: ["pilot"] });
  const toggled = gridMachine(editing, { type: "optionToggle", option: "enterprise", multiple: true });
  const created = gridMachine(toggled, { type: "optionCreate", name: "New tag", multiple: true });
  expect(created.editing).toMatchObject({ original: ["pilot"], selected: ["pilot", "enterprise", "New tag"] });
  expect(gridMachine(created, { type: "optionRemoveLast" }).editing?.selected).toEqual(["pilot", "enterprise"]);
  expect(gridMachine(created, { type: "cancel" })).toEqual({ cell: { rowID: "r1", fieldID: "tags" } });
});

it("tracks peekRow navigation in origin and restores the navigated row in the origin column on closePeek", () => {
  const opened = gridMachine({}, { type: "openPeek", cell: { rowID: "r1", fieldID: "amount" } });
  const stepped = gridMachine(opened, { type: "peekRow", rowID: "r3" });
  expect(stepped).toEqual({
    cell: { rowID: "r3", fieldID: "amount" },
    peek: { rowID: "r3", origin: { rowID: "r3", fieldID: "amount" } },
  });
  expect(gridMachine(stepped, { type: "closePeek" })).toEqual({ cell: { rowID: "r3", fieldID: "amount" } });
});

it("resolves single-select commits, multi-select query clearing, move targets, and resetView cleanly", () => {
  const single = gridMachine({ cell: { rowID: "r1", fieldID: "status" } }, { type: "editOptions", original: "opt_a", selected: ["opt_a"], query: "ent" });
  const chosen = resolveOptionChoice(single.editing, { kind: "toggle", option: "opt_b", multiple: false });
  expect(chosen.commitDraft).toEqual({ cell: { rowID: "r1", fieldID: "status" }, value: "", original: "opt_a", selected: ["opt_b"] });

  const created = resolveOptionChoice(single.editing, { kind: "create", name: "Urgent", multiple: false });
  expect(created.commitDraft).toEqual({ cell: { rowID: "r1", fieldID: "status" }, value: "", original: "opt_a", selected: ["Urgent"], creations: ["Urgent"] });

  const multi = gridMachine({ cell: { rowID: "r1", fieldID: "tags" } }, { type: "editOptions", original: ["opt_a"], selected: ["opt_a"], query: "b" });
  expect(resolveOptionChoice(multi.editing, { kind: "toggle", option: "opt_b", multiple: true }).commitDraft).toBeUndefined();
  expect(gridMachine(multi, { type: "optionToggle", option: "opt_b", multiple: true, clearQuery: true }).editing).toMatchObject({ value: "", selected: ["opt_a", "opt_b"] });

  expect(computeMoveTarget({ cell: { rowID: "r2", fieldID: "amount" } }, { rows, fields, rowDelta: 0, fieldDelta: 1, wrap: true })).toEqual({ rowID: "r3", fieldID: "title" });
  const peeked = gridMachine({}, { type: "openPeek", cell: { rowID: "r2", fieldID: "amount" } });
  expect(gridMachine(peeked, { type: "resetView" })).toEqual({});
});

it("selects single and contiguous full rows across all fields via selectRows", () => {
  const single = gridMachine({}, { type: "selectRows", anchorRow: 1, endRow: 1, rows, fields });
  expect(gridBounds(single, rows, fields)).toEqual({ top: 1, bottom: 1, left: 0, right: 2 });
  expect(single.anchor).toEqual({ rowID: "r2", fieldID: "title" });
  expect(single.cell).toEqual({ rowID: "r2", fieldID: "amount" });

  const upward = gridMachine(single, { type: "selectRows", anchorRow: 2, endRow: 0, rows, fields });
  expect(gridBounds(upward, rows, fields)).toEqual({ top: 0, bottom: 2, left: 0, right: 2 });
  expect(upward.selection).toEqual({ rows: ["r1", "r2", "r3"], fields });
});
