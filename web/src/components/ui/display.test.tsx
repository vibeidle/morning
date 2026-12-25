import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { StatusBadge, TechInfo } from "@/components/common";
import { Avatar, EmptyState, KeyValue } from "./display";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("keeps technical values collapsed and copies the exact original string", () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const raw = ' { "stamp": 9007199254740993 }\n';
  render(<TechInfo items={[["记录", raw], ["无值", undefined], ["空标识", ""], ["空文本", "", '""']]} />);
  const toggle = screen.getByText("技术信息");
  expect(toggle.closest("details")?.open).toBe(false);
  fireEvent.click(toggle);
  expect(toggle.closest("details")?.open).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "复制记录" }));
  expect(writeText).toHaveBeenCalledExactlyOnceWith(raw);
  expect(screen.queryByText("无值")).toBeNull();
  expect(screen.queryByText("空标识")).toBeNull();
  expect(screen.getByText('""')).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "复制空文本" }));
  expect(writeText).toHaveBeenNthCalledWith(2, "");
});

it("omits absent fields but shows an actual zero", () => {
  const { container } = render(<><StatusBadge /><KeyValue items={[["结束", ""], ["阶段", undefined], ["计数", 0]]} /></>);
  expect(container.textContent).toBe("计数0");
  expect(container.querySelector("dl")?.className).toContain("grid-cols-[minmax(6rem,auto)_1fr]");
});

it("renders stacked single-column layout when KeyValue and TechInfo request stacked", () => {
  const { container } = render(
    <>
      <KeyValue stacked items={[["电话", "13800138000"]]} />
      <TechInfo stacked items={[["会话 ID", "dc_room_1"]]} />
    </>,
  );
  const lists = Array.from(container.querySelectorAll("dl"));
  expect(lists).toHaveLength(2);
  for (const dl of lists) {
    expect(dl.className).toContain("grid-cols-[minmax(0,1fr)]");
    expect(dl.className).not.toContain("grid-cols-[minmax(6rem,auto)_1fr]");
  }
});

it("renders an empty list's explanation and invokes its own primary action", () => {
  const create = vi.fn();
  const { container } = render(<EmptyState title="暂无自动化" description="创建自动化来总结会话或采集资料。" action={<button onClick={create}>新建自动化</button>} />);
  expect(container.querySelector('[aria-hidden="true"] svg')).not.toBeNull();
  expect(within(container).getByText("创建自动化来总结会话或采集资料。")).toBeTruthy();
  fireEvent.click(within(container).getByRole("button", { name: "新建自动化" }));
  expect(create).toHaveBeenCalledOnce();
});

it("hides a broken avatar image on error and renders again when src updates", () => {
  const { container, rerender } = render(<Avatar name="Alice" id="u_1" src="https://example.com/broken.png" />);
  const broken = container.querySelector("img");
  expect(broken).not.toBeNull();
  expect(broken?.getAttribute("src")).toBe("https://example.com/broken.png");
  fireEvent.error(broken!);
  expect(container.querySelector("img")).toBeNull();
  expect(container.textContent).toContain("AL");

  rerender(<Avatar name="Alice" id="u_1" src="https://example.com/recovered.png" />);
  const recovered = container.querySelector("img");
  expect(recovered).not.toBeNull();
  expect(recovered?.getAttribute("src")).toBe("https://example.com/recovered.png");
  expect(recovered?.style.display).not.toBe("none");
});
