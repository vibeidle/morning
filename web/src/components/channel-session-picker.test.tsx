// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { client, type SessionRule } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { automationsText } from "@/locales/automations";
import { outboxText } from "@/locales/outbox";
import { ChannelSessionRulesPicker, ChannelSessionTargetsPicker } from "./channel-session-picker";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = (() => ({
    matches: true,
    addEventListener() {},
    removeEventListener() {},
  })) as never;
});

function PickerHarness({
  initial,
  initialSessionNames,
  onChangeSpy,
}: {
  initial: SessionRule[];
  initialSessionNames?: Record<string, string>;
  onChangeSpy?: (next: SessionRule[]) => void;
}) {
  const [rules, setRules] = useState<SessionRule[]>(initial);
  return (
    <ChannelSessionRulesPicker
      value={rules}
      initialSessionNames={initialSessionNames}
      onChange={(next) => {
        setRules(next);
        onChangeSpy?.(next);
      }}
    />
  );
}

function renderPicker(
  initial: SessionRule[],
  options?: { initialSessionNames?: Record<string, string>; onChangeSpy?: (next: SessionRule[]) => void },
) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={query}>
      <PickerHarness
        initial={initial}
        initialSessionNames={options?.initialSessionNames}
        onChangeSpy={options?.onChangeSpy}
      />
    </QueryClientProvider>,
  );
}

describe("ChannelSessionPicker v4", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("merges server search results, supports incremental select-visible/deselect-visible/invert without clearing out-of-filter selections, and commits only on Done", async () => {
    const searchCalls: Array<{ q?: string; limit?: number }> = [];
    vi.spyOn(client, "GET").mockImplementation((async (
      path: string,
      opts?: { params?: { path?: { channelID?: string }; query?: { q?: string; limit?: number; after?: string } } },
    ) => {
      if (path === "/api/v1/channels") {
        return ok({
          items: [{ id: "ch_wk", type: "wechat", name: "微信 · 工作号", online: true }],
          pagination: {},
        });
      }
      if (path === "/api/v1/channels/{channelID}/tools") {
        return ok({ online: true, items: [{ name: "session.list" }] });
      }
      if (path === "/api/v1/identities/labels") {
        return ok({ items: [{ label: "VIP 客户", count: 3 }] });
      }
      if (path === "/api/v1/channels/{channelID}/sessions") {
        return ok({
          items: [
            { id: "g0", name: "恒越精密 · 华东交付群", groupID: "g0", content: "已上线", lastMessageTime: "2026-12-30T10:00:00Z" },
            { id: "other_1", name: "锐驰传动 · 售后群", groupID: "other_1", content: "备件报价", lastMessageTime: "2026-12-30T09:00:00Z" },
          ],
          pagination: { has_more_after: true, after_cursor: "cur_2" },
        });
      }
      if (path === "/api/v1/channels/{channelID}/sessions/search") {
        const q = opts?.params?.query?.q ?? "";
        searchCalls.push({ q, limit: opts?.params?.query?.limit });
        if (q === "恒越") {
          return ok({
            channelID: "ch_wk",
            items: [
              { id: "g0", name: "恒越精密 · 华东交付群", kind: "group", source: "online", lastMessageTime: "2026-12-30T10:00:00Z" },
              { id: "p0", name: "陈雨薇", remark: "恒越精密 采购负责人", kind: "contact", source: "backup", lastMessageTime: "2026-12-30T08:00:00Z" },
              { id: "g6", name: "恒越精密 · 高层对接", kind: "group", source: "directory" },
            ],
            total: 3,
            hasMore: false,
          });
        }
        return ok({ channelID: "ch_wk", items: [], total: 0, hasMore: false });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const committed: SessionRule[][] = [];
    renderPicker([{ channelID: "ch_wk", sessionIDs: ["other_1"] }], {
      onChangeSpy: (next) => committed.push(next),
    });

    await screen.findByRole("option", { name: "微信 · 工作号" });
    const trigger = screen.getByRole("button", { name: "指定会话 (1)" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(trigger);

    const dialog = await screen.findByRole("dialog", { name: automationsText.sessionPickerTitle });
    expect(within(dialog).getByText("已选 1 项")).toBeTruthy();
    expect(await within(dialog).findByText("恒越精密 · 华东交付群")).toBeTruthy();

    const searchInput = within(dialog).getByPlaceholderText(automationsText.searchSessionsPlaceholder);
    fireEvent.change(searchInput, { target: { value: "恒越" } });

    await waitFor(() => expect(searchCalls.some((c) => c.q === "恒越")).toBe(true));
    expect(await within(dialog).findByText("陈雨薇")).toBeTruthy();
    expect(within(dialog).getByText("恒越精密 · 高层对接")).toBeTruthy();
    expect(within(dialog).getByText(/备注：恒越精密 采购负责人/)).toBeTruthy();

    const selectAllBtn = within(dialog).getByRole("button", { name: "全选当前 (3)" });
    fireEvent.click(selectAllBtn);
    expect(within(dialog).getByText("已选 4 项")).toBeTruthy();
    const deselectBtn = within(dialog).getByRole("button", { name: automationsText.deselectVisible });
    expect(deselectBtn).toBeTruthy();

    fireEvent.click(within(dialog).getByRole("checkbox", { name: /恒越精密 · 华东交付群/ }));
    expect(within(dialog).getByText("已选 3 项")).toBeTruthy();

    fireEvent.click(within(dialog).getByRole("button", { name: automationsText.invertSelection }));
    expect(within(dialog).getByText("已选 2 项")).toBeTruthy();

    fireEvent.click(within(dialog).getByRole("button", { name: automationsText.cancel }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(committed).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: "指定会话 (1)" }));
    const dialog2 = await screen.findByRole("dialog", { name: automationsText.sessionPickerTitle });
    fireEvent.change(within(dialog2).getByPlaceholderText(automationsText.searchSessionsPlaceholder), {
      target: { value: "恒越" },
    });
    expect(await within(dialog2).findByText("陈雨薇")).toBeTruthy();
    fireEvent.click(within(dialog2).getByRole("button", { name: "全选当前 (3)" }));
    expect(within(dialog2).getByText("已选 4 项")).toBeTruthy();

    fireEvent.click(within(dialog2).getByRole("button", { name: automationsText.deselectVisible }));
    expect(within(dialog2).getByText("已选 1 项")).toBeTruthy();

    fireEvent.click(within(dialog2).getByRole("button", { name: "全选当前 (3)" }));
    fireEvent.click(within(dialog2).getByRole("button", { name: automationsText.done }));

    await waitFor(() => expect(committed).toHaveLength(1));
    expect(committed[0][0].sessionIDs).toEqual(["other_1", "g0", "p0", "g6"]);
  });

  it("adds raw sessionID on Enter ONLY when zero matches exist, never when matches exist", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (
      path: string,
      opts?: { params?: { query?: { q?: string } } },
    ) => {
      if (path === "/api/v1/channels") {
        return ok({ items: [{ id: "ch_wk", type: "wechat", name: "微信 · 工作号", online: true }], pagination: {} });
      }
      if (path === "/api/v1/channels/{channelID}/tools") {
        return ok({ online: true, items: [{ name: "session.list" }] });
      }
      if (path === "/api/v1/channels/{channelID}/sessions") {
        return ok({
          items: [{ id: "g0", name: "恒越精密交付群" }],
          pagination: { has_more_after: false },
        });
      }
      if (path === "/api/v1/channels/{channelID}/sessions/search") {
        const q = opts?.params?.query?.q ?? "";
        if (q === "恒越") {
          return ok({
            channelID: "ch_wk",
            items: [{ id: "g0", name: "恒越精密交付群", kind: "group", source: "online" }],
            total: 1,
            hasMore: false,
          });
        }
        return ok({ channelID: "ch_wk", items: [], total: 0, hasMore: false });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const committed: SessionRule[][] = [];
    renderPicker([{ channelID: "ch_wk", sessionIDs: [] }], {
      onChangeSpy: (next) => committed.push(next),
    });

    await screen.findByRole("option", { name: "微信 · 工作号" });
    const trigger = screen.getByRole("button", { name: automationsText.allSessionsScope });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(trigger);

    const dialog = await screen.findByRole("dialog", { name: automationsText.sessionPickerTitle });
    const searchInput = within(dialog).getByPlaceholderText(automationsText.searchSessionsPlaceholder);

    fireEvent.change(searchInput, { target: { value: "恒越" } });
    expect(await within(dialog).findByText("恒越精密交付群")).toBeTruthy();
    fireEvent.keyDown(searchInput, { key: "Enter" });
    expect(within(dialog).getByText("已选 0 项")).toBeTruthy();

    fireEvent.change(searchInput, { target: { value: "53928810477@chatroom" } });
    expect(await within(dialog).findByText(automationsText.noMatchingSessions)).toBeTruthy();
    fireEvent.keyDown(searchInput, { key: "Enter" });
    expect(within(dialog).getByText("已选 1 项")).toBeTruthy();

    fireEvent.click(within(dialog).getByRole("button", { name: automationsText.done }));
    await waitFor(() => expect(committed).toHaveLength(1));
    expect(committed[0][0].sessionIDs).toEqual(["53928810477@chatroom"]);
  });

  it("collapses > 6 selected session chips and expands on click", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels") {
        return ok({ items: [{ id: "ch_wk", type: "wechat", name: "微信 · 工作号", online: true }], pagination: {} });
      }
      if (path === "/api/v1/channels/{channelID}/tools") {
        return ok({ online: true, items: [{ name: "session.list" }] });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const eightIDs = ["s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8"];
    const names = Object.fromEntries(eightIDs.map((id, idx) => [`ch_wk:${id}`, `会话 ${idx + 1}`]));
    renderPicker([{ channelID: "ch_wk", sessionIDs: eightIDs }], { initialSessionNames: names });

    expect(await screen.findByText("会话 1")).toBeTruthy();
    expect(screen.getByText("会话 6")).toBeTruthy();
    expect(screen.queryByText("会话 7")).toBeNull();

    const expandBtn = screen.getByRole("button", { name: "还有 2 个" });
    fireEvent.click(expandBtn);
    expect(screen.getByText("会话 7")).toBeTruthy();
    expect(screen.getByText("会话 8")).toBeTruthy();
  });

  it("M2: preserves leading # on existing directory label suggestions instead of stripping it", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels") {
        return ok({ items: [{ id: "ch_wk", type: "wechat", name: "微信 · 工作号", online: true }], pagination: {} });
      }
      if (path === "/api/v1/channels/{channelID}/tools") {
        return ok({ online: true, items: [{ name: "session.list" }] });
      }
      if (path === "/api/v1/identities/labels") {
        return ok({ items: [{ label: "#VIP", count: 5 }, { label: "售前", count: 2 }] });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const committed: SessionRule[][] = [];
    renderPicker([{ channelID: "ch_wk", sessionIDs: [] }], {
      onChangeSpy: (next) => committed.push(next),
    });

    const hashSuggestion = await screen.findByRole("button", { name: "#VIP" });
    fireEvent.click(hashSuggestion);

    await waitFor(() => expect(committed).toHaveLength(1));
    expect(committed[0][0].labels).toEqual(["#VIP"]);
  });

  it("M4: shows limit-reached guidance instead of load-more prompt when search hits cap 100 with hasMore=true", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (
      path: string,
      opts?: { params?: { query?: { q?: string; limit?: number } } },
    ) => {
      if (path === "/api/v1/channels") {
        return ok({ items: [{ id: "ch_wk", type: "wechat", name: "微信 · 工作号", online: true }], pagination: {} });
      }
      if (path === "/api/v1/channels/{channelID}/tools") {
        return ok({ online: true, items: [{ name: "session.list" }] });
      }
      if (path === "/api/v1/channels/{channelID}/sessions") {
        return ok({ items: [], pagination: { has_more_after: false } });
      }
      if (path === "/api/v1/channels/{channelID}/sessions/search") {
        const limit = opts?.params?.query?.limit ?? 50;
        const items = Array.from({ length: limit }, (_, idx) => ({
          id: `sess_${idx + 1}`,
          name: `恒越项目群 ${idx + 1}`,
          kind: "group",
          source: "backup",
        }));
        return ok({ channelID: "ch_wk", items, hasMore: true });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    renderPicker([{ channelID: "ch_wk", sessionIDs: [] }]);
    await screen.findByRole("option", { name: "微信 · 工作号" });
    const trigger = screen.getByRole("button", { name: automationsText.allSessionsScope });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(trigger);

    const dialog = await screen.findByRole("dialog", { name: automationsText.sessionPickerTitle });
    fireEvent.change(within(dialog).getByPlaceholderText(automationsText.searchSessionsPlaceholder), {
      target: { value: "恒越" },
    });

    const loadMoreBtn = await within(dialog).findByRole("button", { name: /加载更多/ });
    expect(within(dialog).getByText(/可先加载更多/)).toBeTruthy();

    fireEvent.click(loadMoreBtn);

    await waitFor(() => expect(within(dialog).queryByRole("button", { name: /加载更多/ })).toBeNull());
    expect(within(dialog).queryByText(/可先加载更多/)).toBeNull();
    expect(within(dialog).getByText(automationsText.searchLimitReachedHint)).toBeTruthy();
  });

  it("A1: disables macOS auto-capitalization, auto-correct, spellcheck, and autocomplete on search, label, and manual ID inputs", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels") {
        return ok({ items: [{ id: "ch_wk", type: "wechat", name: "微信 · 工作号", online: true }], pagination: {} });
      }
      if (path === "/api/v1/channels/{channelID}/tools") {
        return ok({ online: true, items: [{ name: "session.list" }] });
      }
      if (path === "/api/v1/channels/{channelID}/sessions") {
        return ok({ items: [], pagination: { has_more_after: false } });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    renderPicker([{ channelID: "ch_wk", sessionIDs: [] }]);
    await screen.findByRole("option", { name: "微信 · 工作号" });

    const labelInput = screen.getByRole("textbox", { name: automationsText.sessionLabels });
    expect(labelInput.getAttribute("autocapitalize")).toBe("none");
    expect(labelInput.getAttribute("autocorrect")).toBe("off");
    expect(labelInput.getAttribute("spellcheck")).toBe("false");
    expect(labelInput.getAttribute("autocomplete")).toBe("off");

    const manualIDInput = screen.getByPlaceholderText(automationsText.sessionIdsEmptyReadsAll);
    expect(manualIDInput.getAttribute("autocapitalize")).toBe("none");
    expect(manualIDInput.getAttribute("autocorrect")).toBe("off");
    expect(manualIDInput.getAttribute("spellcheck")).toBe("false");
    expect(manualIDInput.getAttribute("autocomplete")).toBe("off");

    const trigger = screen.getByRole("button", { name: automationsText.allSessionsScope });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(trigger);

    const dialog = await screen.findByRole("dialog", { name: automationsText.sessionPickerTitle });
    const searchInput = within(dialog).getByPlaceholderText(automationsText.searchSessionsPlaceholder);
    expect(searchInput.getAttribute("autocapitalize")).toBe("none");
    expect(searchInput.getAttribute("autocorrect")).toBe("off");
    expect(searchInput.getAttribute("spellcheck")).toBe("false");
    expect(searchInput.getAttribute("autocomplete")).toBe("off");

    cleanup();
    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={query}>
        <ChannelSessionTargetsPicker
          channelID="ch_wk"
          onChannelChange={() => {}}
          sessionIDs={[]}
          onSessionIDsChange={() => {}}
        />
      </QueryClientProvider>,
    );
    const manualTextarea = screen.getByRole("textbox", { name: outboxText.sessionIds });
    expect(manualTextarea.getAttribute("autocapitalize")).toBe("none");
    expect(manualTextarea.getAttribute("autocorrect")).toBe("off");
    expect(manualTextarea.getAttribute("spellcheck")).toBe("false");
    expect(manualTextarea.getAttribute("autocomplete")).toBe("off");
  });
});
