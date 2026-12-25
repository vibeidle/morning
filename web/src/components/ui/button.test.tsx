// @vitest-environment jsdom
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Button } from "./button";

describe("Button", () => {
  it("renders an asChild link with its destination and title", () => {
    render(
      <Button asChild variant="ghost" size="sm" className="extra" title="查看全部运行">
        <a href="/runs">查看全部</a>
      </Button>,
    );
    const link = screen.getByRole("link", { name: "查看全部" });
    expect(link.getAttribute("href")).toBe("/runs");
    expect(link.getAttribute("title")).toBe("查看全部运行");
  });

  it("disables the button while loading", () => {
    const view = render(<Button>保存</Button>);
    const button = screen.getByRole("button", { name: "保存" });
    view.rerender(<Button loading>保存</Button>);
    expect(button).toHaveProperty("disabled", true);
  });
});
