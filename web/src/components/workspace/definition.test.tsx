import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import type { Table } from "@/lib/workspace-rows";
import { wt } from "@/locales/workspace";
import { rowField, tableFixture } from "@/test/row-fixtures";
import { TableTools, useTableTools } from "./definition";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(JSON.stringify({ code: "ok", data })) }) as never;

it("opens FieldName dialog when adding a field that is hidden in the active view", async () => {
  const hiddenField = rowField("f_hidden", "Text", "text");
  const updatedTable: Table = {
    ...tableFixture,
    definitionETag: "d2",
    fields: [...tableFixture.fields, hiddenField],
    defaultView: {
      ...tableFixture.defaultView,
      view: {
        ...tableFixture.defaultView.view,
        fieldOrder: [...tableFixture.defaultView.view.fieldOrder, hiddenField.id],
        hidden: [...tableFixture.defaultView.view.hidden, hiddenField.id],
      },
    },
  };
  const renamedTable: Table = {
    ...updatedTable,
    definitionETag: "d3",
    fields: updatedTable.fields.map((field) => (field.id === hiddenField.id ? { ...field, name: "Notes" } : field)),
  };

  let current = tableFixture;
  const post = vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const requestID = (options as { body?: { requestID?: string } } | undefined)?.body?.requestID ?? "req-add";
    return ok({
      requestID,
      status: "committed",
      committed: true,
      items: [{ action: "add", nodeID: tableFixture.id, fieldID: hiddenField.id, definitionETag: "d2", status: "applied" }],
    });
  });
  const patch = vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
    const requestID = (options as { body?: { requestID?: string } } | undefined)?.body?.requestID ?? "req-rename";
    return ok({
      requestID,
      status: "committed",
      committed: true,
      items: [{ action: "configure", nodeID: tableFixture.id, fieldID: hiddenField.id, definitionETag: "d3", status: "applied" }],
    });
  });

  function Harness() {
    const [table, setTable] = useState(tableFixture);
    const tools = useTableTools(
      table,
      table.defaultView,
      false,
      async (committed) => {
        current = committed?.definitionETag === "d3" ? renamedTable : updatedTable;
        setTable(current);
        return current;
      },
      () => {},
    );
    return (
      <>
        <button type="button" onClick={() => tools.add()}>AddHidden</button>
        <TableTools table={table} view={table.defaultView} tools={tools} rowsKey={table.definitionETag} />
      </>
    );
  }

  render(<Harness />);
  fireEvent.click(screen.getByRole("button", { name: "AddHidden" }));

  const input = await screen.findByRole<HTMLInputElement>("textbox", { name: `${wt("Name")} · ${hiddenField.id}` });
  expect(post).toHaveBeenCalledTimes(1);
  fireEvent.change(input, { target: { value: "Notes" } });
  fireEvent.keyDown(input, { key: "Enter" });

  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0][1]).toMatchObject({
    params: { path: { id: tableFixture.id, fid: hiddenField.id } },
    body: { name: "Notes", ifDefinitionETag: "d2" },
  });
  await waitFor(() => expect(screen.queryByRole("textbox", { name: `${wt("Name")} · ${hiddenField.id}` })).toBeNull());
});
