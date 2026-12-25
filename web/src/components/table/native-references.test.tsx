import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createRef } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { copyTSV, PasteError, planPaste } from "@/lib/workspace-clipboard";
import { kinds, primaryEligible } from "@/lib/workspace-fields";
import type { FieldInfo, Row, Table } from "@/lib/workspace-rows";
import { IdentityPicker, ReferenceChips, referenceCaptions } from "./references";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeField(id: string, name: string, kind: FieldInfo["kind"], multiple = false): FieldInfo {
  return {
    id,
    name,
    kind,
    description: "",
    config: multiple ? { multiple: true } : {},
    writable: true,
    operators: multiple ? ["exists", "isMissing", "isNull", "isEmpty", "isNotEmpty", "hasAny", "hasAll"] : ["exists", "isMissing", "isNull", "isEmpty", "isNotEmpty", "eq", "in"],
    sortable: !multiple,
    groupable: !multiple,
    orderedIndex: !multiple,
    membershipIndex: multiple,
    fullTextEligible: false,
    fullTextSelected: false,
  };
}

describe("native reference columns (identity / message / session)", () => {
  const identityURI1 = "morning://channels/ch_1/contacts/u1";
  const identityURI2 = "morning://channels/ch_1/groups/g2";
  const msgURI = "morning://channels/ch_1/sessions/room%2F1/messages/msg%3A1";
  const sessURI = "morning://channels/ch_1/sessions/room%2F1";

  it("exposes identity, message, and session kinds and rejects them as primary columns", () => {
    expect(kinds).toEqual(expect.arrayContaining(["identity", "message", "session"]));
    expect(kinds).not.toContain("entity");
    expect(primaryEligible("identity", {})).toBe(false);
    expect(primaryEligible("message", {})).toBe(false);
    expect(primaryEligible("session", {})).toBe(false);
  });

  it("renders identity display name or fallback URI, handles redacted cells, and links identity/message/session chips in peek mode", () => {
    const identityField = makeField("field_1", "Owners", "identity", true);
    const refs = {
      identities: {
        [identityURI1]: { kind: "contact", name: "Alice", channelID: "ch_1", sourceID: "u1" },
        [identityURI2]: { kind: "group", name: "", channelID: "ch_1", sourceID: "g2" },
      },
      sessions: {
        [sessURI]: { channelID: "ch_1", sessionID: "room/1", name: "Engineering Group" },
      },
    };
    const identityCaptions = referenceCaptions(identityField, [identityURI1, identityURI2, "morning://redacted/0123456789abcdef"], refs);
    expect(identityCaptions[0].name).toBe("Alice");
    expect(identityCaptions[1].name).toBe(identityURI2);
    expect(identityCaptions[2].unavailable).toBe(true);

    render(<ReferenceChips field={identityField} captions={identityCaptions} refs={refs} follow />);
    expect(screen.getByRole("link", { name: "Alice" }).getAttribute("href")).toBe(`/entities?uri=${encodeURIComponent(identityURI1)}`);
    expect(screen.getByRole("link", { name: identityURI2 }).getAttribute("href")).toBe(`/entities?uri=${encodeURIComponent(identityURI2)}`);
    expect(screen.queryByRole("link", { name: identityCaptions[2].name })).toBeNull();
    cleanup();

    const messageField = makeField("field_2", "Message", "message");
    const msgNamedCaptions = referenceCaptions(messageField, [msgURI], refs);
    render(<ReferenceChips field={messageField} captions={msgNamedCaptions} refs={refs} follow />);
    expect(screen.getByRole("link", { name: "Engineering Group" }).getAttribute("href")).toBe("/chat/ch_1/room%2F1?message=msg%3A1");
    cleanup();

    const emptySessionRefs = { sessions: { [sessURI]: { channelID: "ch_1", sessionID: "room/1", name: "" } } };
    const msgFallbackCaptions = referenceCaptions(messageField, [msgURI], emptySessionRefs);
    render(<ReferenceChips field={messageField} captions={msgFallbackCaptions} refs={emptySessionRefs} follow />);
    expect(screen.getByRole("link", { name: "来源消息" }).getAttribute("href")).toBe("/chat/ch_1/room%2F1?message=msg%3A1");
    cleanup();

    const sessionField = makeField("field_3", "Session", "session");
    const sessNamedRefs = { sessions: { [sessURI]: { channelID: "ch_1", sessionID: "room/1", name: "Product Sync" } } };
    const sessNamedCaptions = referenceCaptions(sessionField, [sessURI], sessNamedRefs);
    render(<ReferenceChips field={sessionField} captions={sessNamedCaptions} refs={sessNamedRefs} follow />);
    expect(screen.getByRole("link", { name: "Product Sync" }).getAttribute("href")).toBe("/chat/ch_1/room%2F1");
    cleanup();

    const sessFallbackCaptions = referenceCaptions(sessionField, [sessURI], emptySessionRefs);
    render(<ReferenceChips field={sessionField} captions={sessFallbackCaptions} refs={emptySessionRefs} follow />);
    expect(screen.getByRole("link", { name: "会话" }).getAttribute("href")).toBe("/chat/ch_1/room%2F1");
  });

  it("IdentityPicker searches GET /api/v1/directory and selects canonical identityURI", async () => {
    const getSpy = vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/directory") {
        return {
          data: {
            code: "ok",
            data: {
              items: [
                {
                  identityURI: identityURI1,
                  channelID: "ch_1",
                  channelType: "discord",
                  kind: "contact",
                  sourceID: "u1",
                  name: "Alice",
                  notePreview: "PM",
                  refCount: 1,
                },
              ],
              pagination: { has_more_before: false, has_more_after: false },
              coverage: { excludedChannels: [] },
            },
          },
          response: new Response(null),
        };
      }
      return { data: { code: "ok", data: {} }, response: new Response(null) };
    }) as never);

    const choose = vi.fn();
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const identityField = makeField("field_1", "Owners", "identity", false);

    render(
      <QueryClientProvider client={queryClient}>
        <IdentityPicker
          field={identityField}
          query="Alice"
          selected={[]}
          inputRef={createRef<HTMLInputElement>()}
          search={() => {}}
          choose={choose}
          removeLast={() => {}}
          commit={() => {}}
        />
      </QueryClientProvider>,
    );

    const option = await screen.findByRole("option", { name: /Alice/ });
    await waitFor(() => expect(getSpy).toHaveBeenCalledWith("/api/v1/directory", expect.anything()));
    fireEvent.click(option);
    expect(choose).toHaveBeenCalledWith({ id: identityURI1, name: "Alice", kind: "contact" });
  });

  it("round-trips identity, message, and session references through TSV copy/paste and rejects invalid URIs", () => {
    const fields = [
      makeField("field_e", "Owners", "identity", true),
      makeField("field_m", "Message", "message"),
      makeField("field_s", "Session", "session"),
    ];
    const table: Table = {
      id: "node_01",
      path: "/data/Pipeline.data",
      name: "Pipeline",
      fields,
      primary: null,
      indexes: [],
      fullText: [],
      definitionETag: "def_1",
      tableETag: "tbl_1",
      views: [],
      defaultView: {
        view: { id: "view_1", name: "Table", layout: "table", fieldOrder: fields.map((f) => f.id), hidden: [], widths: {}, sort: [] },
        viewETag: "v_1",
        queryRev: "q_1",
        isDefault: true,
        status: "ready",
        issues: [],
      },
    };
    const row: Row = {
      rowID: "row_01",
      etag: "r_1",
      values: {
        field_e: [identityURI1, identityURI2],
        field_m: msgURI,
        field_s: sessURI,
      },
    };
    const tsv = copyTSV([row], fields);
    const planned = planPaste(table, [], fields, [0, 0], tsv);
    expect(planned.appended).toBe(1);

    let thrown: unknown;
    try {
      planPaste(table, [], [fields[1]], [0, 0], sessURI);
    } catch (err) {
      thrown = err;
    }
    expect(thrown).toBeInstanceOf(PasteError);
    expect((thrown as PasteError).detail.code).toBe("invalid_reference");
  });
});
