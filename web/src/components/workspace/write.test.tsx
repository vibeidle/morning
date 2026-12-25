import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { errorsChinese, errorsEnglish } from "@/locales/errors";
import { chooseLocale } from "@/locales/locale-state";
import { wt } from "@/locales/workspace";
import { useWorkspaceWrite, WriteView, ReceiptView } from "./write";
import { requestID, workspaceLink } from "@/lib/workspace";
import { planPaste } from "@/lib/workspace-clipboard";
import { rowField, tableFixture } from "@/test/row-fixtures";
import { shared } from "@/locales/shared";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  chooseLocale("");
});
it("keeps unknown writes blocked and replays the identical request only after a missing receipt", async () => {
  const bodies: string[] = [];
  function Sample() {
    const write = useWorkspaceWrite();
    return (
      <>
        <button
          disabled={write.blocked}
          onClick={() =>
            void write.begin((id) => {
              const body = JSON.stringify({ requestID: id, content: "kept" });
              return async () => {
                bodies.push(body);
                throw new Error("connection lost");
              };
            })
          }
        >
          Save
        </button>
        <WriteView write={write} />
      </>
    );
  }
  vi.spyOn(client, "GET").mockResolvedValue({
    error: { code: "common.not_found", message: "not found" },
    response: new Response(null, { status: 404 }),
  });
  render(<Sample />);
  fireEvent.click(screen.getByText("Save"));
  expect(await screen.findByText(shared.statusOutcomeUnknown)).toBeTruthy();
  expect((screen.getByText("Save") as HTMLButtonElement).disabled).toBe(true);
  expect(screen.queryByText(wt("SendAgain"))).toBeNull();
  expect(screen.queryByText(wt("Saved"))).toBeNull();
  fireEvent.click(screen.getByText(wt("CheckReceipt")));
  fireEvent.click(await screen.findByText(wt("SendAgain")));
  await vi.waitFor(() => expect(bodies).toHaveLength(2));
  expect(bodies[1]).toBe(bodies[0]);
});
it("keeps unknown writes blocked on expired_request without advising a new write in EN and zh-Hans", async () => {
  chooseLocale("en");
  const bodies: string[] = [];
  function Sample() {
    const write = useWorkspaceWrite();
    return (
      <>
        <button
          disabled={write.blocked}
          onClick={() =>
            void write.begin((id) => {
              const body = JSON.stringify({ requestID: id, content: "kept" });
              return async () => {
                bodies.push(body);
                throw new Error("connection lost");
              };
            })
          }
        >
          Save
        </button>
        <WriteView write={write} />
      </>
    );
  }
  vi.spyOn(client, "GET").mockResolvedValue({
    error: {
      code: "workspace.expired_request",
      message: "Receipt expired",
      data: { code: "expired_request", message: "Receipt expired" },
    },
    response: new Response(null, { status: 400 }),
  } as never);

  render(<Sample />);
  fireEvent.click(screen.getByText("Save"));
  expect(await screen.findByText(shared.statusOutcomeUnknown)).toBeTruthy();

  fireEvent.click(screen.getByText(wt("CheckReceipt")));
  const alert = await screen.findByRole("alert");
  await vi.waitFor(() => {
    expect(alert.textContent).toContain(errorsEnglish["workspace.expired_request"]);
  });
  expect(alert.textContent).toContain(wt("UnknownHint"));
  expect(alert.textContent).not.toMatch(/start a new request|try again/i);
  expect(screen.queryByText(wt("SendAgain"))).toBeNull();
  expect((screen.getByText("Save") as HTMLButtonElement).disabled).toBe(true);
  expect(bodies).toHaveLength(1);

  act(() => { chooseLocale("zh-Hans"); });
  expect(alert.textContent).toContain(errorsChinese["workspace.expired_request"]);
  expect(alert.textContent).toContain(wt("UnknownHint"));
  expect(alert.textContent).not.toContain("重新发起");
  expect(screen.queryByText(wt("SendAgain"))).toBeNull();
  expect((screen.getByText("Save") as HTMLButtonElement).disabled).toBe(true);
  expect(bodies).toHaveLength(1);
});
it("shows partial section outcomes without an all-or-nothing claim", () => {
  render(
    <ReceiptView
      receipt={{
        requestID: "request",
        atomicity: "file",
        status: "partial",
        items: [
          { action:"add", status: "applied" },
          { action:"update", status: "failed" },
          { action:"delete", status: "not_executed" },
        ],
      }}
    />,
  );
  expect(screen.getByText(wt("Partial"))).toBeTruthy();
  expect(screen.queryByText(wt("Saved"))).toBeNull();
  expect(screen.queryByText(wt("NothingSaved"))).toBeNull();
  expect(screen.getByText(new RegExp(wt("NotExecuted")))).toBeTruthy();
});
it("translates fixed workspace receipt short codes and preserves diagnostic and unknown messages", () => {
  chooseLocale("zh-Hans");
  render(
    <ReceiptView
      receipt={{
        requestID: "req_err",
        atomicity: "patch",
        status: "failed",
        error: { code: "expired_request", message: "Request ID is too old" },
        items: [
          { action: "update", status: "failed", error: { code: "etag_conflict", message: "ETag mismatch" } },
          { action: "update", status: "failed", error: { code: "unknown_field", message: "Field no longer exists" } },
          { action: "update", status: "failed", error: { code: "custom_unlisted", message: "Raw custom detail" } },
        ],
      }}
    />,
  );
  expect(screen.getByText(errorsChinese["workspace.expired_request"])).toBeTruthy();
  expect(screen.getByText(errorsChinese["workspace.etag_conflict"])).toBeTruthy();
  expect(screen.getByText("Field no longer exists")).toBeTruthy();
  expect(screen.getByText("Raw custom detail")).toBeTruthy();

  act(() => { chooseLocale("en"); });
  expect(screen.getByText(errorsEnglish["workspace.expired_request"])).toBeTruthy();
  expect(screen.getByText(errorsEnglish["workspace.etag_conflict"])).toBeTruthy();
  expect(screen.getByText("Field no longer exists")).toBeTruthy();
  expect(screen.getByText("Raw custom detail")).toBeTruthy();
});
it("uses UUIDv7 with the current millisecond timestamp", () => {
  const id = requestID();
  expect(id).toMatch(
    /^[\da-f]{8}-[\da-f]{4}-7[\da-f]{3}-[89ab][\da-f]{3}-[\da-f]{12}$/,
  );
  expect(
    Math.abs(Date.now() - parseInt(id.replaceAll("-", "").slice(0, 12), 16)),
  ).toBeLessThan(1000);
});
it("builds one atomic paste with observed cell guards and typed values", () => {
  expect(
    planPaste(tableFixture,
      [{ rowID: "r", etag: "old", values: {size:null} }],
      [
        rowField("need","Need","text"),rowField("size","Size","number"),
      ],
      [0, 0],
      "123\t123",
    ).items,
  ).toEqual([
    { kind: "table_update", table: "orders", updates: [{
      row: "r", set: {need:"123",size:123},expectMissing:["need"],expect:{size:null},
    }] },
  ]);
});
it("formal navigation contains identity and never an old path fallback", () => {
  const reference = "morning://plugins/local.fixture/pages/board/node_pool/ch_room/room%2FA/inspection-board";
  expect(workspaceLink(reference)).toBe("/plugins/local.fixture/board?" + new URLSearchParams({ reference }));
  const other = "morning://plugins/field.notes/pages/main/node_pool/sales%252Fwest";
  expect(workspaceLink(other)).toBe("/plugins/field.notes/main?" + new URLSearchParams({ reference: other }));
  expect(workspaceLink("morning://plugins/local.fixture/view/node_pool/legacy")).toBeUndefined();
  expect(workspaceLink("morning://plugins/local.fixture/pages/Bad_ID/node_pool")).toBeUndefined();
  expect(workspaceLink("morning://plugins/local.fixture/pages/main")).toBeUndefined();
  expect(workspaceLink("morning://tables/node_1/rows/row_2")).toBe(
    "/workspace?nodeID=node_1&row=row_2",
  );
  expect(workspaceLink("morning://files/node_1")).toBe(
    "/workspace?nodeID=node_1",
  );
});

it("fills every selected cell with one pasted value and appends beyond the loaded page", () => {
  const rows = [
    { rowID: "a", etag: "a1", values: {} },
    { rowID: "b", etag: "b1", values: {} },
  ];
  const fields = [
    rowField("need","Need","text"),rowField("status","Status","text"),
  ];
  expect(planPaste(tableFixture, rows, fields, [1, 1], "same", [0, 0]).items).toEqual([{ kind: "table_update", table: "orders", updates: rows.map(({rowID}) => ({ row: rowID, set: { need: "same", status: "same" }, expectMissing: ["need", "status"] })) }]);
  expect(planPaste(tableFixture, rows, fields, [1, 0], "one\ntwo").items).toEqual([
    { kind: "table_update", table: "orders", updates: [{ row: "b", set: { need: "one" }, expectMissing: ["need"] }] },
    { kind: "table_insert", table: "orders", rows: [{ need: "two" }] },
  ]);
});

it("opens a plugin document URI on Plugins with its complete decoded document name", () => {
  expect(workspaceLink("morning://plugins/local.demo/docs/guides%2Fhello%20world%23%25.md")).toBe(
    "/settings/plugins/installed/local.demo?tab=intro&doc=guides%2Fhello+world%23%25.md",
  );
  expect(workspaceLink("/plugins/local.demo/guide.md")).toBe("/workspace?path=%2Fplugins%2Flocal.demo%2Fguide.md");
  for (const bad of ["morning://plugins/local.demo/docs/", "morning://plugins/local.demo/docs/a/b", "morning://plugins/local.demo/docs/a?admin=true"])
    expect(workspaceLink(bad)).toBeUndefined();
});
