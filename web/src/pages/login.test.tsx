import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { afterEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { meQuery } from "@/lib/auth";
import { errorsChinese, errorsEnglish } from "@/locales/errors";
import { chooseLocale } from "@/locales/locale-state";
import LoginPage from "./login";

vi.hoisted(() => { window.scrollTo = (() => {}) as typeof window.scrollTo; });

afterEach(() => { cleanup(); vi.restoreAllMocks(); chooseLocale(""); });

const failure = (status: number, message: string, code: string | number = status) => ({ error: { code, message }, response: new Response(null, { status }) });

function Destination() {
  const me = useQuery(meQuery);
  return <h1>{me.data?.kind ?? "未登录"}</h1>;
}

// Only HTTP results are replaced; the form, envelope decoding, cache and navigation are real.
async function openLogin() {
  vi.spyOn(client, "GET").mockResolvedValue(failure(401, "Authentication is required", "common.unauthenticated"));
  const query = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  const root = createRootRoute();
  const login = createRoute({ getParentRoute: () => root, path: "/login", component: LoginPage, validateSearch: () => ({ redirect: "/destination" }) });
  const destination = createRoute({ getParentRoute: () => root, path: "/destination", component: Destination });
  const router = createRouter({ routeTree: root.addChildren([login, destination]), history: createMemoryHistory({ initialEntries: ["/login"] }) });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  fireEvent.change(await screen.findByLabelText(/^API Key/), { target: { value: "wrong-key" } });
}

it("shows a Chinese error for a wrong key, then opens the target and clears the error after a correct key", async () => {
  vi.spyOn(client, "POST").mockImplementation((async (_path: string, options: { body: { key: string } }) => {
    if (options.body.key !== "correct-key") return failure(401, "Invalid API key.", "auth.invalid_credentials");
    return { data: { code: "ok", data: { kind: "apikey", admin: true } }, response: new Response(null) };
  }) as never);
  await openLogin();
  fireEvent.click(screen.getByRole("button", { name: "登录" }));
  expect((await screen.findByRole("alert")).textContent).toBe(errorsChinese["auth.invalid_credentials"]);
  fireEvent.change(await screen.findByLabelText(/^API Key/), { target: { value: "correct-key" } });
  await waitFor(() => expect((screen.getByRole("button", { name: "登录" }) as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(screen.getByRole("button", { name: "登录" }));
  await waitFor(() => expect(screen.queryByRole("button", { name: "登录" })).toBeNull());
  expect(screen.getByRole("heading").textContent).toBe("apikey");
  expect(screen.queryByRole("alert")).toBeNull();
});

it("distinguishes disabled key from invalid credentials and updates copy across locale switches", async () => {
  vi.spyOn(client, "POST").mockImplementation((async (_path: string, options: { body: { key: string } }) => {
    if (options.body.key === "disabled-key") return failure(401, "API key is disabled.", "auth.key_disabled");
    return failure(401, "Invalid API key.", "auth.invalid_credentials");
  }) as never);
  await openLogin();

  fireEvent.change(await screen.findByLabelText(/^API Key/), { target: { value: "disabled-key" } });
  fireEvent.click(screen.getByRole("button", { name: "登录" }));
  expect((await screen.findByRole("alert")).textContent).toBe(errorsChinese["auth.key_disabled"]);

  act(() => { chooseLocale("en"); });
  await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(errorsEnglish["auth.key_disabled"]));

  fireEvent.change(screen.getByLabelText(/^API Key/), { target: { value: "wrong-key" } });
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
  await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(errorsEnglish["auth.invalid_credentials"]));

  act(() => { chooseLocale("zh-Hans"); });
  await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(errorsChinese["auth.invalid_credentials"]));
});

it.each([
  [403, "Permission denied.", "common.permission_denied"],
  [503, "Administrator service is not configured.", "common.unavailable"],
  [0, "Failed to fetch", ""],
])("非凭据错误保留原文：%s", async (status, message, code) => {
  const post = vi.spyOn(client, "POST");
  if (status) post.mockResolvedValue(failure(status, message, code));
  else post.mockRejectedValue(new TypeError(message));
  await openLogin();
  fireEvent.click(screen.getByRole("button", { name: "登录" }));
  expect((await screen.findByRole("alert")).textContent).toBe(message);
  expect(screen.getByRole("heading").textContent).toBe("登录 morning");
});
