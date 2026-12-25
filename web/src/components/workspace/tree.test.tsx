import { useState } from "react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { JSONTree } from "./tree";
import { shellText, wt } from "@/locales/workspace";
import { client } from "@/lib/api";
import { LibraryTree } from "./library-tree";
afterEach(() => { cleanup(); localStorage.clear(); });

it("keeps the Library tree expansion after a page reload", async () => {
  localStorage.clear();
  vi.spyOn(client, "GET").mockImplementation(async (_path: string, options?: unknown) => {
    const path = (options as { params?: { query?: { path?: string } } })?.params?.query?.path;
    const data = path === "/" ? [{ id: "projects", path: "/Projects", kind: "directory" }] : [{ id: "customers", path: "/Projects/Customers.data", kind: "table" }];
    return { data: { code: "ok", data }, response: new Response() } as never;
  });
  const mount = () => render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <LibraryTree onOpen={() => {}} />
    </QueryClientProvider>,
  );
  const first = mount();
  fireEvent.click(await screen.findByRole("button", { name: `${shellText("Expand")} Projects` }));
  expect(await screen.findByRole("treeitem", { name: "Customers" })).toBeTruthy();
  first.unmount();
  mount();
  expect(await screen.findByRole("treeitem", { name: "Customers" })).toBeTruthy();
});

it("renames object members explicitly and retains empty and prototype-named JSON keys", () => {
  function Example() {
    const [value, setValue] = useState<unknown>({
      old: "kept",
      constructor: 4,
    });
    return (
      <>
        <JSONTree value={value} onChange={setValue} />
        <output>{JSON.stringify(value)}</output>
      </>
    );
  }
  render(<Example />);
  fireEvent.click(screen.getByRole("button", { name: `${wt("Rename")} /old` }));
  fireEvent.change(
    screen.getByRole("textbox", { name: `${wt("Rename")} ${wt("Value")}` }),
    { target: { value: "constructor" } },
  );
  expect(screen.getByRole("alert").textContent).toBe(wt("DuplicateKey"));
  expect(
    (screen.getByRole("button", { name: wt("Confirm") }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  fireEvent.change(
    screen.getByRole("textbox", { name: `${wt("Rename")} ${wt("Value")}` }),
    { target: { value: "__proto__" } },
  );
  fireEvent.click(screen.getByRole("button", { name: wt("Confirm") }));
  expect(JSON.parse(screen.getByRole("status").textContent!)).toEqual(
    JSON.parse('{"__proto__":"kept","constructor":4}'),
  );
  fireEvent.change(
    screen.getByRole("textbox", { name: `${wt("Value")} ${wt("Key")}` }),
    { target: { value: "" } },
  );
  fireEvent.click(screen.getByRole("button", { name: wt("AddMember") }));
  expect(
    Object.hasOwn(JSON.parse(screen.getByRole("status").textContent!), ""),
  ).toBe(true);
  fireEvent.click(
    screen.getByRole("button", { name: `${wt("Remove")} /constructor` }),
  );
  expect(
    Object.hasOwn(
      JSON.parse(screen.getByRole("status").textContent!),
      "constructor",
    ),
  ).toBe(false);
  expect(Object.getPrototypeOf({})).toBe(Object.prototype);
});
