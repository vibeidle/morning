import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { SettingsModalContext } from "@/components/settings/settings-context";
import { QuickOpen } from "@/components/workspace/quick-open";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";

const ok = (data: unknown, headers?: HeadersInit) => ({ data: { code: "ok", data }, response: new Response(null, { headers }) }) as never;

beforeEach(() => chooseLocale("en"));
afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

it("runs 3 independent federated search streams with progressive rendering and non-blocking keyboard navigation", async () => {
  const user = userEvent.setup();
  let releaseMessages!: () => void;
  const slowMessages = new Promise<void>(resolve => { releaseMessages = resolve; });
  const navigateTo = vi.fn();
  const close = vi.fn();
  const messageSearchCalls: string[] = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/nodes") {
      return ok([{ path: "/Roadmap.md", name: "Roadmap", kind: "document" }]);
    }
    if (path === "/api/v1/directory") {
      return ok({
        items: [{
          identityURI: "morning://channels/ch_1/contacts/u_alice",
          channelID: "ch_1",
          channelType: "example",
          kind: "contact",
          sourceID: "u_alice",
          name: "Alice Road",
          notePreview: "Release lead",
          refCount: 2,
          tier: 0,
        }],
        pagination: { has_more_after: false },
      });
    }
    if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
      const target = { id: "m_42", channelID: "ch_1", sessionID: "ses_1", senderName: "Alice Road", content: "Roadmap review at 3pm", time: "2026-12-08T10:00:00Z", type: "text", isSelf: false };
      return ok({ target, items: [target] });
    }
    throw new Error(`Unexpected GET ${path}`);
  });

  vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
    if (path === "/api/v1/messages/search") {
      const keyword = (options as { body: { keyword: string } }).body.keyword;
      messageSearchCalls.push(keyword);
      await slowMessages;
      return ok({
        coverage: { searched: ["ch_1"], skipped: [] },
        groups: [{
          channelID: "ch_1",
          mode: "backup",
          matchSemantics: "literal_substring",
          pagination: { has_more_after: false },
          items: [{
            id: "m_42",
            channelID: "ch_1",
            sessionID: "ses_1",
            senderID: "u_alice",
            senderName: "Alice Road",
            content: "Roadmap review at 3pm",
            time: "2026-12-08T10:00:00Z",
            type: "text",
          }],
        }],
      });
    }
    throw new Error(`Unexpected POST ${path}`);
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const settingsController = { state: { open: false }, openSettings: vi.fn(), closeSettings: vi.fn(), setSection: vi.fn() } as never;

  function Harness() {
    const [open, setOpen] = useState(true);
    return (
      <SettingsModalContext.Provider value={settingsController}>
        <EvidencePeekProvider>
          <button type="button" onClick={() => setOpen(true)}>Reopen</button>
          {open && (
            <QuickOpen
              close={() => { close(); setOpen(false); }}
              restoreFocus={() => {}}
              openNode={() => {}}
              openSearch={() => {}}
              navigateTo={navigateTo}
            />
          )}
        </EvidencePeekProvider>
      </SettingsModalContext.Provider>
    );
  }

  render(
    <QueryClientProvider client={cache}>
      <Harness />
    </QueryClientProvider>,
  );

  const dialog = screen.getByRole("dialog", { name: shellText("ShellQuickOpenTitle") });
  await user.type(within(dialog).getByRole("combobox"), "road");

  expect(await within(dialog).findByRole("option", { name: /Roadmap/ })).toBeTruthy();
  expect(await within(dialog).findByRole("option", { name: /Alice Road/ })).toBeTruthy();
  expect(dialog.querySelector("[data-quick-open-messages-spinner]")).toBeTruthy();

  await user.keyboard("{ArrowDown}");
  expect(within(dialog).getByRole("option", { name: /Alice Road/, selected: true })).toBeTruthy();

  releaseMessages();
  await waitFor(() => expect(messageSearchCalls).toEqual(["road"]));
  const messageOption = await within(dialog).findByRole("option", { name: /Roadmap review at 3pm/ });
  expect(messageOption.textContent).toContain(shellText("QuickOpenBackupTag"));

  await user.keyboard("{Enter}");
  expect(navigateTo).toHaveBeenCalledWith("/entities?uri=morning%3A%2F%2Fchannels%2Fch_1%2Fcontacts%2Fu_alice");

  await user.click(screen.getByRole("button", { name: "Reopen" }));
  const reopened = await screen.findByRole("dialog", { name: shellText("ShellQuickOpenTitle") });
  await user.type(within(reopened).getByRole("combobox"), "road");
  await user.click(await within(reopened).findByRole("option", { name: /Roadmap review at 3pm/ }));
  const peek = await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") });
  expect(await within(peek).findByText("Roadmap review at 3pm")).toBeTruthy();
});

it("keeps keyboard selection locked on entry.key when async messages arrive above it and prefers backend item.uri", async () => {
  const user = userEvent.setup();
  let releaseMessages!: () => void;
  const slowMessages = new Promise<void>(resolve => { releaseMessages = resolve; });
  const openSearch = vi.fn();
  const requestedMessagePaths: string[] = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
    if (path === "/api/v1/workspace/nodes") return ok([{ path: "/Spec.md", name: "Spec", kind: "document" }]);
    if (path === "/api/v1/directory") return ok({ items: [], pagination: { has_more_after: false } });
    if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
      const params = (options as { params?: { path?: { channelID: string; sessionID: string; messageID: string } } }).params?.path;
      requestedMessagePaths.push(`${params?.channelID}/${params?.sessionID}/${params?.messageID}`);
      const target = { id: "m_canonical", channelID: "ch_canon", sessionID: "ses_canon", senderName: "Bob", content: "Canonical URI hit", time: "2026-12-08T10:00:00Z", type: "text", isSelf: false };
      return ok({ target, items: [target] });
    }
    throw new Error(`Unexpected GET ${path}`);
  });

  vi.spyOn(client, "POST").mockImplementation(async (path: string) => {
    if (path === "/api/v1/messages/search") {
      await slowMessages;
      return ok({
        coverage: { searched: ["ch_1"], skipped: [] },
        groups: [{
          channelID: "ch_1",
          mode: "live",
          matchSemantics: "literal_substring",
          pagination: { has_more_after: false },
          items: [{
            id: "m_raw",
            channelID: "ch_1",
            sessionID: "ses_1",
            senderName: "Bob",
            content: "Spec message arrived late",
            time: "2026-12-08T10:00:00Z",
            type: "text",
            uri: "morning://channels/ch_canon/sessions/ses_canon/messages/m_canonical",
          }],
        }],
      });
    }
    throw new Error(`Unexpected POST ${path}`);
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const settingsController = { state: { open: false }, openSettings: vi.fn(), closeSettings: vi.fn(), setSection: vi.fn() } as never;

  function Harness() {
    const [open, setOpen] = useState(true);
    return (
      <SettingsModalContext.Provider value={settingsController}>
        <EvidencePeekProvider>
          <button type="button" onClick={() => setOpen(true)}>Reopen</button>
          {open && (
            <QuickOpen
              close={() => setOpen(false)}
              restoreFocus={() => {}}
              openNode={() => {}}
              openSearch={openSearch}
            />
          )}
        </EvidencePeekProvider>
      </SettingsModalContext.Provider>
    );
  }

  render(
    <QueryClientProvider client={cache}>
      <Harness />
    </QueryClientProvider>,
  );

  const dialog = screen.getByRole("dialog", { name: shellText("ShellQuickOpenTitle") });
  await user.type(within(dialog).getByRole("combobox"), "spec");
  expect(await within(dialog).findByRole("option", { name: /Spec/ })).toBeTruthy();

  await user.keyboard("{ArrowDown}");
  const fulltextLabel = within(dialog).getByRole("option", { selected: true }).textContent ?? "";
  expect(fulltextLabel).toContain("spec");

  releaseMessages();
  expect(await within(dialog).findByRole("option", { name: /Spec message arrived late/ })).toBeTruthy();
  expect(within(dialog).getByRole("option", { selected: true }).textContent).toBe(fulltextLabel);

  await user.keyboard("{Enter}");
  expect(openSearch).toHaveBeenCalledWith("spec");

  await user.click(screen.getByRole("button", { name: "Reopen" }));
  const reopened = await screen.findByRole("dialog", { name: shellText("ShellQuickOpenTitle") });
  await user.type(within(reopened).getByRole("combobox"), "spec");
  await user.click(await within(reopened).findByRole("option", { name: /Spec message arrived late/ }));
  const peek = await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") });
  expect(await within(peek).findByText("Canonical URI hit")).toBeTruthy();
  expect(requestedMessagePaths).toContain("ch_canon/ses_canon/m_canonical");
});

it("exposes settings jump commands aligned with the 8 settings categories", async () => {
  const user = userEvent.setup();
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/nodes") return ok([]);
    if (path === "/api/v1/directory") return ok({ items: [], pagination: { has_more_after: false } });
    return ok({ items: [] });
  });
  vi.spyOn(client, "POST").mockResolvedValue(ok({ coverage: { searched: [], skipped: [] }, groups: [] }));

  const openSettings = vi.fn();
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <SettingsModalContext.Provider value={{ state: { open: false, section: "general" }, openSettings }}>
        <EvidencePeekProvider>
          <QuickOpen close={() => {}} restoreFocus={() => {}} openNode={() => {}} openSearch={() => {}} />
        </EvidencePeekProvider>
      </SettingsModalContext.Provider>
    </QueryClientProvider>,
  );

  const dialog = screen.getByRole("dialog", { name: shellText("ShellQuickOpenTitle") });
  const input = within(dialog).getByRole("combobox");

  await user.type(input, "network");
  const networkOption = await within(dialog).findByRole("option", { name: /Settings · Network/ });
  expect(within(dialog).queryByRole("option", { name: /Security & storage/ })).toBeNull();
  await user.click(networkOption);
  expect(openSettings).toHaveBeenCalledWith("network");

  await user.clear(input);
  await user.type(input, "storage");
  await user.click(await within(dialog).findByRole("option", { name: /Settings · Storage/ }));
  expect(openSettings).toHaveBeenCalledWith("storage");

  await user.clear(input);
  await user.type(input, "about");
  await user.click(await within(dialog).findByRole("option", { name: /Settings · About/ }));
  expect(openSettings).toHaveBeenCalledWith("about");
});
