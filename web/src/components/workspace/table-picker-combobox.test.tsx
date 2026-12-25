// @vitest-environment jsdom
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { tableText } from "@/locales/workspace";
import { ConfigInputs } from "./definition";
import { TablePickerCombobox } from "./table-picker-combobox";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const ok = (data: unknown) =>
  ({ data: { code: "ok", data }, response: new Response(JSON.stringify({ code: "ok", data })) }) as never;

describe("TablePickerCombobox (AC-5)", () => {
  it("fetches kind=table nodes, pins sibling tables first, filters by keyword, and selects target nodeID", async () => {
    const user = userEvent.setup();
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue(
      ok([
        { nodeID: "node_tickets", parentID: "dir_ops", path: "/Ops/Tickets", kind: "table", name: "Tickets" },
        { nodeID: "node_customers", parentID: "dir_crm", path: "/CRM/Customers", kind: "table", name: "Customers" },
        { nodeID: "node_deals", parentID: "dir_crm", path: "/CRM/Deals", kind: "table", name: "Deals" },
        { nodeID: "node_readme", parentID: "dir_crm", path: "/CRM/Readme", kind: "document", name: "Readme" },
      ]),
    );
    const onChange = vi.fn();

    render(
      <TablePickerCombobox
        currentTablePath="/CRM/Contacts"
        currentParentID="dir_crm"
        onChange={onChange}
      />,
    );

    await user.click(screen.getByRole("combobox", { name: tableText("RelationTargetName") }));

    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith(
        "/api/v1/workspace/nodes",
        expect.objectContaining({
          params: { query: { kind: "table", limit: 100 } },
        }),
      );
    });

    const listbox = await screen.findByRole("listbox");
    const options = within(listbox).getAllByRole("option");
    expect(options).toHaveLength(3);
    expect(options[0].textContent).toContain("Customers");
    expect(options[1].textContent).toContain("Deals");
    expect(options[2].textContent).toContain("Tickets");

    const sameFolderGroup = within(listbox).getByRole("group", { name: tableText("SameFolderTables") });
    expect(within(sameFolderGroup).getAllByRole("option")).toHaveLength(2);
    const otherGroup = within(listbox).getByRole("group", { name: tableText("OtherTables") });
    expect(within(otherGroup).getAllByRole("option")).toHaveLength(1);

    const search = screen.getByRole("textbox", { name: tableText("SearchTables") });
    await user.type(search, "tick");
    expect(within(listbox).getAllByRole("option")).toHaveLength(1);
    await user.keyboard("{Enter}");

    expect(onChange).toHaveBeenCalledWith(
      "node_tickets",
      expect.objectContaining({ nodeID: "node_tickets", path: "/Ops/Tickets", name: "Tickets" }),
    );
  });

  it("writes config.table when selecting a target table inside relation ConfigInputs", async () => {
    const user = userEvent.setup();
    vi.spyOn(client, "GET").mockResolvedValue(
      ok([
        { nodeID: "node_customers", parentID: "dir_crm", path: "/CRM/Customers", kind: "table", name: "Customers" },
      ]),
    );
    const setConfig = vi.fn();

    render(<ConfigInputs kind="relation" config={{}} set={setConfig} currentTablePath="/CRM/Deals" />);
    await user.click(screen.getByRole("combobox", { name: tableText("RelationTargetName") }));
    const option = await screen.findByRole("option", { name: /Customers/i });
    await user.click(option);

    expect(setConfig).toHaveBeenCalledWith({ table: "node_customers" });
  });

  it("renders root-level tables in Other tables without duplicate slash prefix", async () => {
    const user = userEvent.setup();
    vi.spyOn(client, "GET").mockResolvedValue(
      ok([
        { nodeID: "node_deals", parentID: "dir_crm", path: "/CRM/Deals", kind: "table", name: "Deals" },
        { nodeID: "node_other", parentID: "dir_root", path: "/Other", kind: "table", name: "Other" },
      ]),
    );

    render(<TablePickerCombobox currentTablePath="/CRM/Contacts" onChange={() => {}} />);
    await user.click(screen.getByRole("combobox", { name: tableText("RelationTargetName") }));

    const otherOption = await screen.findByRole("option", { name: /Other/i });
    expect(otherOption.textContent).toContain("/Other");
    expect(otherOption.textContent).not.toContain("/ · /Other");
  });
});
