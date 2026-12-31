// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { chooseLocale } from "@/locales/locale-state";
import { ChannelFilterChipStrip, ChannelFilterSelect, type ChannelFilterOption } from "./channel-filter-select";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = (() => ({
    matches: true,
    addEventListener() {},
    removeEventListener() {},
  })) as never;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const sampleOptions: ChannelFilterOption[] = [
  { id: "ch_tg", label: "Telegram · 海外客户支持值班", type: "telegram", online: true },
  { id: "ch_wx", label: "微信 · 客户交付一线", type: "wechat", online: false },
  { id: "ch_fs", label: "飞书 · 产品研发", type: "feishu", online: true },
  { id: "ch_dc", label: "Discord · 值班群", type: "discord", online: true },
];

describe("ChannelFilterSelect", () => {
  it("renders rich channel trigger, filters options via search input, shows offline status, and selects via click or keyboard", () => {
    const onChange = vi.fn();
    render(
      <ChannelFilterSelect
        value=""
        onChange={onChange}
        options={sampleOptions}
        ariaLabel="按通道筛选"
        allLabel="全部通道"
        offlineLabel="离线"
      />,
    );

    const trigger = screen.getByRole("combobox", { name: "按通道筛选" });
    expect(trigger.textContent).toContain("全部通道");

    fireEvent.click(trigger);
    const listbox = screen.getByRole("listbox", { name: "按通道筛选" });
    expect(within(listbox).getByRole("option", { name: /全部通道/ })).toBeTruthy();
    expect(within(listbox).getByRole("option", { name: /Telegram · 海外客户支持值班/ })).toBeTruthy();
    expect(within(listbox).getByRole("option", { name: /微信 · 客户交付一线.*离线/ })).toBeTruthy();

    const searchInput = screen.getByRole("textbox", { name: /搜索/i });
    expect(searchInput.getAttribute("spellcheck")).toBe("false");
    expect(searchInput.getAttribute("autocomplete")).toBe("off");
    fireEvent.change(searchInput, { target: { value: "飞书" } });

    expect(within(listbox).queryByRole("option", { name: /Telegram/ })).toBeNull();
    const feishuOption = within(listbox).getByRole("option", { name: /飞书 · 产品研发/ });
    fireEvent.click(feishuOption);
    expect(onChange).toHaveBeenCalledWith("ch_fs");
  });

  it("renders lightweight inline channel chip strip with icon, summary, and clear action", () => {
    const onClear = vi.fn();
    render(
      <ChannelFilterChipStrip
        channelName="Telegram · 海外客户支持值班"
        channelType="telegram"
        summary="共 10 个工具：8 个标准协议工具，2 个扩展工具"
        clearLabel="清除通道筛选"
        onClear={onClear}
      />,
    );

    expect(screen.getByText("Telegram · 海外客户支持值班")).toBeTruthy();
    expect(screen.getByText("共 10 个工具：8 个标准协议工具，2 个扩展工具")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "清除通道筛选" }));
    expect(onClear).toHaveBeenCalledTimes(1);
  });

  it("M2: selects the focused option when Tabbing to a channel option and pressing Enter", () => {
    const onChange = vi.fn();
    render(
      <ChannelFilterSelect
        value=""
        onChange={onChange}
        options={sampleOptions}
        ariaLabel="按通道筛选"
        allLabel="全部通道"
        offlineLabel="离线"
      />,
    );

    fireEvent.click(screen.getByRole("combobox", { name: "按通道筛选" }));
    const listbox = screen.getByRole("listbox", { name: "按通道筛选" });
    const telegramOption = within(listbox).getByRole("option", { name: /Telegram · 海外客户支持值班/ });

    telegramOption.focus();
    fireEvent.keyDown(telegramOption, { key: "Enter" });
    expect(onChange).toHaveBeenCalledWith("ch_tg");
  });

  it("M2 mixed keyboard: Tab to first option then ArrowDown then Enter selects the highlighted option and moves focus", () => {
    const onChange = vi.fn();
    render(
      <ChannelFilterSelect
        value=""
        onChange={onChange}
        options={sampleOptions}
        ariaLabel="按通道筛选"
        allLabel="全部通道"
        offlineLabel="离线"
      />,
    );

    fireEvent.click(screen.getByRole("combobox", { name: "按通道筛选" }));
    const listbox = screen.getByRole("listbox", { name: "按通道筛选" });
    const allOption = within(listbox).getByRole("option", { name: /全部通道/ });
    const telegramOption = within(listbox).getByRole("option", { name: /Telegram · 海外客户支持值班/ });

    allOption.focus();
    fireEvent.keyDown(allOption, { key: "ArrowDown" });
    expect(document.activeElement).toBe(telegramOption);
    fireEvent.keyDown(document.activeElement as HTMLElement, { key: "Enter" });
    expect(onChange).toHaveBeenCalledWith("ch_tg");
  });

  it("C8: shows 'No matching channels' / '没有匹配的通道' instead of allLabel when search yields zero matches", () => {
    chooseLocale("zh-Hans");
    const { rerender } = render(
      <ChannelFilterSelect
        value=""
        onChange={vi.fn()}
        options={sampleOptions}
        ariaLabel="按通道筛选"
        allLabel="全部通道"
        offlineLabel="离线"
      />,
    );

    fireEvent.click(screen.getByRole("combobox", { name: "按通道筛选" }));
    const searchInput = screen.getByRole("textbox", { name: /搜索/i });
    fireEvent.change(searchInput, { target: { value: "does-not-exist" } });

    const listbox = screen.getByRole("listbox", { name: "按通道筛选" });
    expect(within(listbox).getByText("没有匹配的通道")).toBeTruthy();
    expect(within(listbox).queryByText("全部通道")).toBeNull();

    chooseLocale("en");
    rerender(
      <ChannelFilterSelect
        value=""
        onChange={vi.fn()}
        options={sampleOptions}
        ariaLabel="Filter by channel"
        allLabel="All channels"
        offlineLabel="Offline"
      />,
    );
    expect(within(screen.getByRole("listbox", { name: "Filter by channel" })).getByText("No matching channels")).toBeTruthy();
  });
});
