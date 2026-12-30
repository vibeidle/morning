// @vitest-environment jsdom
import { cleanup, fireEvent, render, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { TraceNode } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { RunTraceSection } from "./run-activity-stream";

beforeEach(() => {
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  chooseLocale("");
});

describe("RunTraceSection honest observability", () => {
  it("flags soft-failed uncommitted write receipts as failed and surfaces output.error.message + fieldPath", () => {
    const nodes: TraceNode[] = [
      {
        id: "tool_create_fail",
        kind: "tool",
        name: "table.create",
        status: "succeeded",
        input: {
          table: "/collections/Discord/Room/话题",
          fields: [{ name: "主题", kind: "text" }, { name: "类别", kind: "select" }],
        },
        output: [
          {
            role: "tool",
            parts: [
              {
                type: "text",
                text: JSON.stringify({
                  status: "failed",
                  committed: false,
                  error: {
                    code: "invalid_config",
                    message: "Unexpected property or value type",
                    fieldPath: "/fields/1/config/options/0",
                  },
                }),
              },
            ],
          },
        ],
      },
    ];

    render(<RunTraceSection nodes={nodes} defaultExpanded />);
    const item = document.querySelector('[data-activity-node="tool_create_fail"]') as HTMLElement;
    expect(item).not.toBeNull();
    expect(item.className).toContain("bg-destructive-soft/15");

    fireEvent.click(within(item).getByRole("button"));
    const alert = within(item).getByRole("alert");
    expect(alert.textContent).toContain("Unexpected property or value type");
    expect(alert.textContent).toContain("/fields/1/config/options/0");
  });

  it("shows explicit 0-row warning on analyze.map targeting a table with extractedItems > 0 and labels unit_reduce steps", () => {
    const nodes: TraceNode[] = [
      {
        id: "tool_map",
        kind: "tool",
        name: "analyze.map",
        status: "succeeded",
        input: { table: "/collections/Discord/Room/话题" },
        output: {
          table: "/collections/Discord/Room/话题",
          insertedRows: 0,
          updatedRows: 0,
          droppedItems: 11,
          stats: {
            totalChunks: 2,
            succeededChunks: 2,
            failedChunks: 0,
            extractedItems: 11,
          },
        },
      },
      {
        id: "step_chunk_1",
        parentID: "tool_map",
        kind: "step",
        name: "analyze.map/unit_2026-12-01_chunk_1_2",
        status: "succeeded",
        input: { chunkIndex: 1, totalChunks: 2, unitKey: "2026-12-01", phase: "chunk" },
      },
      {
        id: "step_reduce_1",
        parentID: "tool_map",
        kind: "step",
        name: "analyze.map/unit_reduce_2026-12-01",
        status: "succeeded",
        input: { chunkIndex: 1, totalChunks: 1, unitKey: "2026-12-01", phase: "unit_reduce" },
      },
    ];

    render(<RunTraceSection nodes={nodes} defaultExpanded />);
    const mapItem = document.querySelector('[data-activity-node="tool_map"]') as HTMLElement;
    expect(mapItem).not.toBeNull();
    expect(mapItem.getAttribute("data-activity-warning")).toBe("true");
    expect(mapItem.textContent).toContain("写入 0 行（提取 11 条）");
    expect(mapItem.textContent).not.toContain("· 提取 11 条");

    const reduceBtn = document.querySelector('[data-activity-chunk="step_reduce_1"]') as HTMLElement;
    expect(reduceBtn).not.toBeNull();
    expect(reduceBtn.textContent).toContain("归约 · 2026-12-01");

    cleanup();
    chooseLocale("en");
    render(<RunTraceSection nodes={nodes} defaultExpanded />);
    const mapItemEn = document.querySelector('[data-activity-node="tool_map"]') as HTMLElement;
    expect(mapItemEn.textContent).toContain("0 rows written (11 extracted)");
    const reduceBtnEn = document.querySelector('[data-activity-chunk="step_reduce_1"]') as HTMLElement;
    expect(reduceBtnEn.textContent).toContain("Reduce · 2026-12-01");
  });

  it("does not misclassify read-only run.list or run.get returning a failed Run object as a soft write receipt error", () => {
    const nodes: TraceNode[] = [
      {
        id: "tool_run_get",
        kind: "tool",
        name: "run.get",
        status: "succeeded",
        input: { id: "run_prev" },
        output: {
          id: "run_prev",
          status: "failed",
          error: "previous run timed out",
        },
      },
      {
        id: "tool_run_list",
        kind: "tool",
        name: "run.list",
        status: "succeeded",
        input: { limit: 5 },
        output: {
          status: "failed",
          items: [{ id: "run_prev", status: "failed", error: "upstream error" }],
        },
      },
    ];

    render(<RunTraceSection nodes={nodes} defaultExpanded />);
    for (const id of ["tool_run_get", "tool_run_list"]) {
      const item = document.querySelector(`[data-activity-node="${id}"]`) as HTMLElement;
      expect(item).not.toBeNull();
      expect(item.className).not.toContain("bg-destructive-soft/15");
    }
  });

  it("folds analyze.reduce/* steps under the parent analyze.reduce tool and renders localized titles", () => {
    const nodes: TraceNode[] = [
      {
        id: "tool_reduce",
        kind: "tool",
        name: "analyze.reduce",
        status: "succeeded",
        input: { table: "/collections/Telegram/Room/话题" },
        output: {
          coverage: { totalRows: 150, rowsRead: 150, batchCount: 2, complete: true, consolidated: true },
          table: "/collections/Telegram/Room/话题",
          events: [{ id: "evt_01", title: "Event 1" }],
          omittedTopClusters: [],
        },
      },
      {
        id: "step_batch_1",
        parentID: "tool_reduce",
        kind: "step",
        name: "analyze.reduce/batch_1_2",
        status: "succeeded",
        input: { phase: "batch", batchIndex: 1, totalBatches: 2 },
      },
      {
        id: "step_batch_2",
        parentID: "tool_reduce",
        kind: "step",
        name: "analyze.reduce/batch_2_2",
        status: "succeeded",
        input: { phase: "batch", batchIndex: 2, totalBatches: 2 },
      },
      {
        id: "step_consolidate",
        parentID: "tool_reduce",
        kind: "step",
        name: "analyze.reduce/consolidate",
        status: "succeeded",
        input: { phase: "consolidate" },
      },
    ];

    render(<RunTraceSection nodes={nodes} defaultExpanded />);
    const reduceItem = document.querySelector('[data-activity-node="tool_reduce"]') as HTMLElement;
    expect(reduceItem).not.toBeNull();
    expect(reduceItem.textContent).toContain("分层表归约");
    expect(reduceItem.textContent).toContain("话题");
    expect(document.querySelector('[data-activity-node="step_batch_1"]')).toBeNull();
    expect(document.querySelector('[data-activity-node="step_consolidate"]')).toBeNull();
    expect(document.querySelector('[data-activity-chunk="step_batch_1"]')).not.toBeNull();
    expect(document.querySelector('[data-activity-chunk="step_consolidate"]')?.textContent).toContain("归约 · consolidate");

    cleanup();
    chooseLocale("en");
    render(<RunTraceSection nodes={nodes} defaultExpanded />);
    const reduceItemEn = document.querySelector('[data-activity-node="tool_reduce"]') as HTMLElement;
    expect(reduceItemEn.textContent).toContain("Hierarchical table reduction");
    expect(document.querySelector('[data-activity-chunk="step_consolidate"]')?.textContent).toContain("Reduce · consolidate");
  });
});
