// @vitest-environment jsdom
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "./menu";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function stubReducedMotion(reduce: boolean) {
  window.matchMedia = ((query: string) => ({
    matches: reduce && query.includes("prefers-reduced-motion"),
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
}

describe("TabsTrigger", () => {
  it.each([false, true])("applies pure CSS active styling and switches cleanly (reducedMotion=%s)", async (reducedMotion) => {
    stubReducedMotion(reducedMotion);
    const user = userEvent.setup();
    const { container } = render(
      <Tabs defaultValue="first">
        <TabsList aria-label="Sections">
          <TabsTrigger value="first">First</TabsTrigger>
          <TabsTrigger value="second">Second</TabsTrigger>
        </TabsList>
        <TabsContent value="first">First panel</TabsContent>
        <TabsContent value="second">Second panel</TabsContent>
      </Tabs>,
    );

    const first = screen.getByRole("tab", { name: "First" });
    const second = screen.getByRole("tab", { name: "Second" });
    expect(first.getAttribute("data-state")).toBe("active");
    expect(second.getAttribute("data-state")).toBe("inactive");
    expect(first.className).toContain("data-[state=active]:bg-card");
    expect(first.className).toContain("data-[state=active]:text-foreground");
    expect(first.className).toContain("data-[state=active]:shadow-xs");
    expect(container.querySelectorAll('[role="tablist"] > span')).toHaveLength(0);

    await user.click(second);
    expect(first.getAttribute("data-state")).toBe("inactive");
    expect(second.getAttribute("data-state")).toBe("active");
    expect(screen.getByText("Second panel")).toBeTruthy();
    expect(container.querySelectorAll('[role="tablist"] > span')).toHaveLength(0);

    await user.keyboard("{ArrowLeft}");
    expect(first.getAttribute("data-state")).toBe("active");
    expect(second.getAttribute("data-state")).toBe("inactive");
    expect(screen.getByText("First panel")).toBeTruthy();
  });
});
