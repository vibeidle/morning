// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { client } from "@/lib/api";
import type { WorkspaceRefs } from "@/lib/workspace-refs";
import type { FieldInfo, Row, Table } from "@/lib/workspace-rows";
import { chooseLocale } from "@/locales/locale-state";
import { formatMessage } from "@/locales/format-message";
import { shellText, tableText as wt } from "@/locales/workspace";
import { BoardView } from "./board-view";
import type { CellSurfaceHandle } from "./cell-surface";
import { clearMessagePreviewCache, dedupeMessageReferences, IdentityStack, MessageCount } from "./reference-summary";
import { clearRecordTextSampleCache, RecordOpenPage } from "./row-peek";
import { fieldHeaders } from "@/test/row-fixtures";

function okJSON(data: unknown) {
  return {
    data: { code: "ok", data },
    response: new Response(JSON.stringify({ code: "ok", data }), {
      status: 200,
      headers: { "content-type": "application/json" },
    }),
  } as never;
}

function makeField(partial: Partial<FieldInfo> & Pick<FieldInfo, "id" | "name" | "kind">): FieldInfo {
  return {
    description: "",
    primary: false,
    writable: true,
    sortable: false,
    groupable: false,
    orderedIndex: false,
    membershipIndex: false,
    fullTextEligible: false,
    fullTextSelected: false,
    operators: [],
    config: {},
    ...partial,
  };
}

function makeMockSurface(table: Table, refs: WorkspaceRefs, onActivate?: (fieldID: string) => void): CellSurfaceHandle {
  return {
    table,
    refs,
    titleID: table.primary ?? undefined,
    preview: false,
    locale: "zh-Hans",
    writeFocused: false,
    hasValidation: false,
    validationID: "val",
    longDraft: false,
    setLongDraft: () => {},
    hasLeave: false,
    hasDeletion: false,
    inputRef: createRef<HTMLInputElement>(),
    textRef: createRef<HTMLTextAreaElement>(),
    proxyRef: createRef<HTMLTextAreaElement>(),
    relationDuplicates: new Map(),
    optimisticByRow: new Map(),
    cellStatus: () => undefined,
    pendingWrite: () => undefined,
    setNull: () => {},
    dispatch: () => {},
    setValidation: () => {},
    setWriteFocus: () => {},
    handleKey: () => {},
    commit: async () => true,
    cancelEdit: () => {},
    focusEditor: () => {},
    restoreProxy: () => {},
    selectOption: () => {},
    createOption: () => {},
    chooseReference: () => {},
    toggleCheckbox: () => {},
    patchOptions: () => {},
    openDeleteOption: () => {},
    reloadProperties: () => {},
    showPeek: () => {},
    activatePeekCell: (_row, field) => onActivate?.(field.id),
    retryInsert: () => {},
    discardInsert: () => {},
    checkCellWrite: async () => undefined,
    discardCellWrite: () => {},
    retryCellWrite: async () => undefined,
    useCurrentCell: () => {},
    keepMineCell: () => {},
  };
}

describe("P0-B ReferenceSummary, RecordOpenPage, and BoardView redesign", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
    clearMessagePreviewCache();
    clearRecordTextSampleCache();
    vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  });

  afterEach(() => {
    cleanup();
    chooseLocale("");
    clearMessagePreviewCache();
    clearRecordTextSampleCache();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("renders 33 participants and 5 same-session evidence messages cleanly in RecordOpenPage without wrapping or showing group names", async () => {
    const user = userEvent.setup();
    const participants = Array.from({ length: 33 }, (_, i) => `morning://channels/ch_1/contacts/u_${i + 1}`);
    const evidenceURIs = Array.from({ length: 5 }, (_, i) => `morning://channels/ch_1/sessions/ses_grp/messages/m_${i + 1}`);

    const identitiesRef: NonNullable<WorkspaceRefs["identities"]> = {};
    for (let i = 0; i < 33; i++) {
      identitiesRef[participants[i]] = {
        name: i === 0 ? "林晨" : `成员${i + 1}`,
        kind: "contact",
        channelID: "ch_1",
        sourceID: `u_${i + 1}`,
        channelName: "研发群",
      };
    }

    const refs: WorkspaceRefs = {
      identities: identitiesRef,
      sessions: {
        "morning://channels/ch_1/sessions/ses_grp": {
          channelID: "ch_1",
          sessionID: "ses_grp",
          name: "产品研发核心群",
          channelName: "Telegram",
        },
      },
    };

    const fields: FieldInfo[] = [
      makeField({ id: "f_title", name: "议题", kind: "text", primary: true }),
      makeField({ id: "f_people", name: "参与者", kind: "identity", config: { multiple: true } }),
      makeField({ id: "f_evidence", name: "证据", kind: "message", config: { multiple: true } }),
      makeField({ id: "f_anchor", name: "message", kind: "message", config: { multiple: false } }),
      makeField({ id: "f_body", name: "讨论要点", kind: "text", config: { display: "long" } }),
    ];

    const table: Table = {
      id: "tbl_topics",
      path: "/群聊议题",
      name: "群聊议题",
      tableETag: "t1",
      definitionETag: "d1",
      primary: "f_title",
      fields,
      indexes: [],
      fullText: ["f_title", "f_body"],
      views: [{ id: "v1", name: "全部", isDefault: true, status: "ready", viewETag: "ve1", queryRev: "qr1" }],
      defaultView: {
        view: { id: "v1", name: "全部", layout: "table", fieldOrder: fields.map((f) => f.id), hidden: [], widths: {}, sort: [] },
        isDefault: true,
        issues: [],
        status: "ready",
        viewETag: "ve1",
        queryRev: "qr1",
      },
    };

    const row: Row = {
      rowID: "r_1",
      etag: "re_1",
      values: {
        f_title: "长文字段在侧栏里的阅读体验讨论",
        f_people: participants,
        f_evidence: evidenceURIs,
        f_anchor: evidenceURIs[0],
        f_body: "【结论】侧栏顶部属性区固定单行，避免被多人和证据撑高。",
      },
    };

    let activeFetches = 0;
    let peakConcurrency = 0;
    const fetchedMessages: string[] = [];

    vi.spyOn(client, "GET").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/backlinks") {
        return okJSON({ items: [], total: 0, hasMore: false });
      }
      if (endpoint === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}") {
        const params = (options as { params: { path: { messageID: string } } }).params.path;
        fetchedMessages.push(params.messageID);
        activeFetches++;
        peakConcurrency = Math.max(peakConcurrency, activeFetches);
        await new Promise((resolve) => setTimeout(resolve, 15));
        activeFetches--;
        if (params.messageID === "m_5") {
          return {
            error: { message: "Forbidden" },
            response: new Response(JSON.stringify({ message: "Forbidden" }), { status: 403 }),
          } as never;
        }
        return okJSON({
          id: params.messageID,
          channelID: "ch_1",
          sessionID: "ses_grp",
          senderName: `发言人${params.messageID}`,
          content: `这是 ${params.messageID} 的真实原文预览内容`,
          time: "2026-12-31T08:00:00Z",
        });
      }
      if (endpoint === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
        const params = (options as { params: { path: { messageID: string } } }).params.path;
        const target = {
          id: params.messageID,
          channelID: "ch_1",
          sessionID: "ses_grp",
          senderName: `发言人${params.messageID}`,
          content: `证据抽屉里的 ${params.messageID} 全文`,
          time: "2026-12-31T08:00:00Z",
          type: "text",
          isSelf: false,
        };
        return okJSON({ target, items: [target] });
      }
      return okJSON({});
    });

    const activated: string[] = [];
    const surface = makeMockSurface(table, refs, (fid) => activated.push(fid));
    const panelRef = createRef<HTMLElement>();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <EvidencePeekProvider>
          <RecordOpenPage
            panelRef={panelRef}
            table={table}
            view={table.defaultView}
            surface={surface}
            target={{ rowID: "r_1", row, error: false, retry: () => {} }}
            fullPage={false}
            navigation={{ rowIDs: ["r_1", "r_2"], totalCount: 1434, onClose: () => {}, navigate: () => {} }}
            actions={{ deleting: false, addProperty: null, rowOperation: null }}
          />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const peek = screen.getByRole("region", { name: wt("Details") });
    expect(peek.querySelector("[data-record-position]")?.textContent).toBe("1 / 1,434");

    const propsSection = peek.querySelector('[data-record-section="properties"]') as HTMLElement;
    expect(propsSection.className).not.toContain("bg-sidebar/35");
    expect(propsSection.className).not.toContain("border-border-subtle");
    expect(within(propsSection).queryByText("产品研发核心群")).toBeNull();
    expect(within(propsSection).queryByRole("button", { name: `${wt("Edit")} 参与者` })).toBeNull();

    const evidenceRow = propsSection.querySelector('[data-record-property="f_evidence"]') as HTMLElement;
    expect(evidenceRow.className).toContain("col-span-full");

    const identityTrigger = within(propsSection).getByRole("button", { name: "参与者: 林晨 等 33 人" });
    expect(identityTrigger.className).toContain("h-8");
    expect(identityTrigger.querySelectorAll("[data-identity-avatar]")).toHaveLength(4);

    await user.click(identityTrigger);
    const peopleList = await screen.findByRole("list", { name: "参与者" });
    expect(within(peopleList).getAllByRole("listitem")).toHaveLength(33);
    expect(within(peopleList).getByText("成员33")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: wt("EditReferences") }));
    expect(activated).toEqual(["f_people"]);

    expect(fetchedMessages).toHaveLength(0);
    const evidenceTrigger = within(propsSection).getByRole("button", { name: "证据: 5 条消息" });
    expect(evidenceTrigger.className).toContain("h-8");
    await user.click(evidenceTrigger);

    await waitFor(() => expect(fetchedMessages).toHaveLength(5));
    expect(peakConcurrency).toBeLessThanOrEqual(4);
    expect(await screen.findByText("这是 m_1 的真实原文预览内容")).toBeTruthy();
    expect(await screen.findByText(formatMessage(wt("MessageFallbackLabel"), { n: 5 }))).toBeTruthy();

    await user.click(screen.getByText("这是 m_1 的真实原文预览内容").closest("button")!);
    const evidenceDialog = await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") });
    expect(await within(evidenceDialog).findByText("证据抽屉里的 m_1 全文")).toBeTruthy();

    expect(within(propsSection).getByRole("button", { name: "message: 查看消息" })).toBeTruthy();
  });

  it("hides restricted reader redacted names and deduplicates message URIs across BoardView cards, hides empty Uncategorized until drag, and auto-backfills count>0 empty lanes (X1)", async () => {
    const user = userEvent.setup();
    expect(
      dedupeMessageReferences([
        "morning://channels/ch_1/sessions/s1/messages/m1",
        "morning://channels/ch_1/sessions/s1/messages/m1",
        "morning://channels/ch_1/sessions/s1/messages/m2",
      ]),
    ).toHaveLength(2);

    const redactedField = makeField({ id: "f_p", name: "参与者", kind: "identity", config: { multiple: true } });
    const { unmount } = render(
      <>
        <IdentityStack
          field={redactedField}
          captions={[{ id: "morning://redacted/abcdef1234567890", name: wt("ReferenceUnavailable"), unavailable: true }]}
          variant="peek"
        />
        <MessageCount uris={["morning://redacted/abcdef1234567890"]} variant="peek" />
      </>,
    );
    expect(screen.getAllByText(wt("ReferenceUnavailable"))).toHaveLength(2);
    unmount();

    const participants = Array.from({ length: 9 }, (_, i) => `morning://channels/ch_1/contacts/p_${i + 1}`);
    const evidence = Array.from({ length: 5 }, (_, i) => `morning://channels/ch_1/sessions/ses_1/messages/msg_${i + 1}`);
    const refs: WorkspaceRefs = {
      identities: Object.fromEntries(
        participants.map((id, i) => [id, { name: `用户${i + 1}`, kind: "contact" as const, channelID: "ch_1", sourceID: `p_${i + 1}` }]),
      ),
      sessions: {
        "morning://channels/ch_1/sessions/ses_1": { channelID: "ch_1", sessionID: "ses_1", name: "固定群聊名", channelName: "TG" },
      },
    };

    const statusField = makeField({
      id: "f_status",
      name: "分类",
      kind: "select",
      groupable: true,
      config: {
        options: [
          { id: "opt_a", name: "版本发布", color: "blue" },
          { id: "opt_b", name: "性能优化", color: "green" },
        ],
      },
    });
    const tagsField = makeField({
      id: "f_tags",
      name: "标签",
      kind: "multiSelect",
      config: {
        options: [
          { id: "t1", name: "高优先", color: "red" },
          { id: "t2", name: "架构", color: "purple" },
          { id: "t3", name: "网络", color: "blue" },
          { id: "t4", name: "移动端", color: "gray" },
        ],
      },
    });
    const fields: FieldInfo[] = [
      makeField({ id: "f_title", name: "标题", kind: "text", primary: true }),
      makeField({ id: "f_summary", name: "摘要", kind: "text" }),
      statusField,
      tagsField,
      makeField({ id: "f_date", name: "讨论日期", kind: "date" }),
      makeField({ id: "f_people", name: "参与者", kind: "identity", config: { multiple: true } }),
      makeField({ id: "f_ev", name: "证据", kind: "message", config: { multiple: true } }),
      makeField({ id: "f_main", name: "message", kind: "message", config: { multiple: false } }),
    ];

    const boardView: Table["defaultView"] = {
      view: {
        id: "v_board",
        name: "看板",
        layout: "board",
        groupByFieldID: "f_status",
        fieldOrder: fields.map((f) => f.id),
        hidden: [],
        widths: {},
        sort: [],
      },
      isDefault: true,
      issues: [],
      status: "ready",
      viewETag: "vb1",
      queryRev: "qb1",
    };
    const table: Table = {
      id: "tbl_board",
      path: "/BoardTable",
      name: "BoardTable",
      tableETag: "tb1",
      definitionETag: "db1",
      primary: "f_title",
      fields,
      indexes: [],
      fullText: ["f_title"],
      views: [{ id: "v_board", name: "看板", isDefault: true, status: "ready", viewETag: "vb1", queryRev: "qb1" }],
      defaultView: boardView,
    };

    const currentYear = new Date().getFullYear();
    const rowInA: Row = {
      rowID: "r_a1",
      etag: "e_a1",
      values: {
        f_title: "5G 速率下降分析",
        f_summary: "多位成员反馈升级后速率下降",
        f_status: "opt_a",
        f_tags: ["t1", "t2", "t3", "t4"],
        f_date: `${currentYear}-12-08`,
        f_people: participants,
        f_ev: evidence,
        f_main: evidence[0],
      },
    };
    const rowInB: Row = {
      rowID: "r_b1",
      etag: "e_b1",
      values: {
        f_title: "延迟补拉的性能优化卡片",
        f_status: "opt_b",
      },
    };

    const laneBackfillFilters: unknown[] = [];
    vi.spyOn(client, "POST").mockImplementation(async (endpoint, options) => {
      const body = (options as { body: { aggregate?: unknown[]; filter?: { field?: string; value?: string }; fields?: string[]; offset?: number } }).body;
      if (endpoint === "/api/v1/workspace/tables/{id}/stats" || body.aggregate) {
        return okJSON({
          kind: "aggregate",
          items: [
            { group: { f_status: "opt_a" }, count: 1 },
            { group: { f_status: "opt_b" }, count: 48 },
          ],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      if (body.filter?.field === "f_status" && body.filter?.value === "opt_b") {
        laneBackfillFilters.push(body.filter);
        return okJSON({
          kind: "window",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, body.fields ?? []),
          refs,
          items: [rowInB],
          total: 48,
          offset: 0,
          hasMore: true,
          nextOffset: 1,
        });
      }
      return okJSON({
        kind: "window",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        refs,
        items: [rowInA],
        total: 49,
        offset: 0,
        hasMore: true,
        nextOffset: 1,
      });
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <EvidencePeekProvider>
          <BoardView table={table} view={boardView} readOnly={false} onOpenRow={() => {}} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const laneA = await screen.findByRole("region", { name: "版本发布" });
    expect(laneA.className).toContain("w-[264px]");
    expect(laneA.className).toContain("bg-sidebar");

    const cardA = (await within(laneA).findByText("5G 速率下降分析")).closest("article") as HTMLElement;
    expect(cardA.textContent).not.toContain("固定群聊名");
    expect(within(cardA).getByText("12/08")).toBeTruthy();
    expect(within(cardA).getByText("+1")).toBeTruthy();
    const msgChip = cardA.querySelector('[data-message-count="5"]') as HTMLElement;
    expect(msgChip).toBeTruthy();
    expect(msgChip.textContent).toBe("5");
    const idStack = cardA.querySelector('[data-identity-stack="board"]') as HTMLElement;
    expect(idStack.querySelectorAll("[data-identity-avatar]")).toHaveLength(3);
    expect(within(idStack).getByText("+6")).toBeTruthy();

    const laneB = screen.getByRole("region", { name: "性能优化" });
    await waitFor(() => expect(laneBackfillFilters).toHaveLength(1));
    expect(await within(laneB).findByText("延迟补拉的性能优化卡片")).toBeTruthy();

    expect(screen.queryByRole("region", { name: wt("Uncategorized") })).toBeNull();
    const transfer = {
      data: {} as Record<string, string>,
      get types() { return Object.keys(this.data); },
      setData(k: string, v: string) { this.data[k] = v; },
      getData(k: string) { return this.data[k] ?? ""; },
      effectAllowed: "move",
    };
    fireEvent.dragStart(cardA, { dataTransfer: transfer });
    expect(await screen.findByRole("region", { name: wt("Uncategorized") })).toBeTruthy();
    fireEvent.dragEnd(cardA);
    await waitFor(() => expect(screen.queryByRole("region", { name: wt("Uncategorized") })).toBeNull());
    await user.keyboard("{Escape}");
  });
});
