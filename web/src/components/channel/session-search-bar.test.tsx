// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { SessionFindBar } from "./session-find-bar";
import { client, jsonObject, type Channel, type Message, type Schemas } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { chatText } from "@/locales/chat";

beforeEach(() => chooseLocale("en"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("normalizes Channel search results and keeps summary-only results read-only", async () => {
  const channel: Channel = { id: "ch_1", type: "discord", name: "Team chat", online: true, morningID: "morning_1" };
  const tools: Schemas["http.ChannelToolSpecResp"][] = [{
    name: "search",
    readOnly: true,
    inputSchema: jsonObject({ type: "object", properties: { query: { type: "string" } } }),
  }];
  vi.spyOn(client, "POST").mockResolvedValue({
    data: { code: "ok", data: { result: { results: [
      { id: "message_1", sessionID: "session_2", senderName: "Alice", snippet: "A message hit", time: "2026-12-01T08:52:28Z" },
      { title: "Project notes", snippet: "A summary hit" },
    ] } } },
    response: new Response(null),
  } as never);
  const onSelectHit = vi.fn<(hit: Message) => void>();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  render(
    <QueryClientProvider client={queryClient}>
      <SessionFindBar channel={channel} sessionID="session_1" tools={tools} open onSelectHit={onSelectHit} onClose={() => {}} />
    </QueryClientProvider>,
  );

  fireEvent.change(screen.getByRole("searchbox", { name: chatText.searchMessages }), { target: { value: "notes" } });
  fireEvent.click(screen.getByRole("button", { name: chatText.searchMessages }));
  expect(await screen.findByText(chatText.resultsAcrossEntireSession)).toBeTruthy();
  const results = await screen.findByRole("list");
  expect(within(results).getByText("Alice")).toBeTruthy();
  expect(within(results).getByText("A message hit")).toBeTruthy();
  expect(within(results).getByText("Project notes")).toBeTruthy();
  expect(within(results).getByText("A summary hit")).toBeTruthy();
  expect(within(results).getAllByRole("button")).toHaveLength(1);
  fireEvent.click(within(results).getByRole("button"));
  await waitFor(() => expect(onSelectHit).toHaveBeenCalledWith(expect.objectContaining({
    id: "message_1",
    sessionID: "session_2",
    senderName: "Alice",
    content: "A message hit",
    time: "2026-12-01T08:52:28Z",
    type: "text",
  })));
  expect(onSelectHit).toHaveBeenCalledTimes(1);
});

it("binds enum target to message alongside sessionID and respects limit maximum without hardcoding channel type", async () => {
  const channel: Channel = { id: "ch_dc", type: "discord", name: "Discord", online: true, morningID: "morning_1" };
  const tools: Schemas["http.ChannelToolSpecResp"][] = [{
    name: "search",
    readOnly: true,
    inputSchema: jsonObject({
      type: "object",
      properties: {
        query: { type: "string", minLength: 1, maxLength: 4096 },
        target: { type: "string", enum: ["message", "contact", "group"] },
        sessionID: { type: "string" },
        limit: { type: "integer", minimum: 1, maximum: 100 },
      },
      required: ["query"],
      additionalProperties: false,
    }),
  }];
  const post = vi.spyOn(client, "POST").mockResolvedValue({
    data: { code: "ok", data: { result: { items: [] } } },
    response: new Response(null),
  } as never);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  render(
    <QueryClientProvider client={queryClient}>
      <SessionFindBar channel={channel} sessionID="dc_room_1" tools={tools} open onSelectHit={() => {}} onClose={() => {}} />
    </QueryClientProvider>,
  );

  fireEvent.change(screen.getByRole("searchbox", { name: chatText.searchMessages }), { target: { value: "launch" } });
  fireEvent.click(screen.getByRole("button", { name: chatText.searchMessages }));

  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channels/{channelID}/call", {
    params: { path: { channelID: "ch_dc" } },
    body: {
      name: "search",
      arguments: { query: "launch", target: "message", sessionID: "dc_room_1", limit: 30 },
      stream: false,
    },
  }));
});

it("rejects search tools whose required enum target does not accept message", () => {
  const channel: Channel = { id: "ch_dir", type: "example", name: "Directory", online: true, morningID: "morning_1" };
  const tools: Schemas["http.ChannelToolSpecResp"][] = [{
    name: "search",
    readOnly: true,
    inputSchema: jsonObject({
      type: "object",
      properties: {
        query: { type: "string" },
        target: { type: "string", enum: ["contact", "group"] },
      },
      required: ["query", "target"],
      additionalProperties: false,
    }),
  }];
  const post = vi.spyOn(client, "POST").mockResolvedValue({
    data: { code: "ok", data: { result: { items: [] } } },
    response: new Response(null),
  } as never);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  render(
    <QueryClientProvider client={queryClient}>
      <SessionFindBar channel={channel} sessionID="room_1" tools={tools} open onSelectHit={() => {}} onClose={() => {}} />
    </QueryClientProvider>,
  );

  const searchbox = screen.getByRole<HTMLInputElement>("searchbox", { name: chatText.searchMessages });
  expect(searchbox.disabled).toBe(true);
  fireEvent.submit(searchbox.closest("form")!);
  expect(post).not.toHaveBeenCalled();
});

it("clamps tool search limit to schema maximum when smaller than default", async () => {
  const channel: Channel = { id: "ch_cap", type: "example", name: "Capped", online: true, morningID: "morning_1" };
  const tools: Schemas["http.ChannelToolSpecResp"][] = [{
    name: "search",
    readOnly: true,
    inputSchema: jsonObject({
      type: "object",
      properties: {
        query: { type: "string" },
        limit: { type: "integer", minimum: 1, maximum: 15 },
      },
      required: ["query"],
      additionalProperties: false,
    }),
  }];
  const post = vi.spyOn(client, "POST").mockResolvedValue({
    data: { code: "ok", data: { result: { items: [] } } },
    response: new Response(null),
  } as never);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  render(
    <QueryClientProvider client={queryClient}>
      <SessionFindBar channel={channel} sessionID="room_1" tools={tools} open onSelectHit={() => {}} onClose={() => {}} />
    </QueryClientProvider>,
  );

  fireEvent.change(screen.getByRole("searchbox", { name: chatText.searchMessages }), { target: { value: "launch" } });
  fireEvent.click(screen.getByRole("button", { name: chatText.searchMessages }));

  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/channels/{channelID}/call", {
    params: { path: { channelID: "ch_cap" } },
    body: {
      name: "search",
      arguments: { query: "launch", limit: 15 },
      stream: false,
    },
  }));
});
