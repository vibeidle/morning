// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { EventDrawer } from "@/components/events/event-drawer";
import { client } from "@/lib/api";
import { eventsText } from "@/locales/events";
import { chooseLocale } from "@/locales/locale-state";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, className }: { children?: ReactNode; className?: string }) => (
    <a href="#mock" className={className}>
      {children}
    </a>
  ),
}));

beforeEach(() => {
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("renders needsContentCheck before matched with neutral badge, hollow ring, and localized details", async () => {
  const detailPayload = {
    code: "ok",
    data: {
      eventID: "evt_1",
      evaluation: "recorded",
      sequence: 10,
      channelID: "ch_1",
      type: "message.created",
      domain: "message",
      sessionID: "grp_1",
      sessionName: "运维群",
      messageID: "msg_1",
      senderID: "u_1",
      senderName: "值班员",
      isMentionSelf: true,
      time: "2027-01-02T01:27:01+08:00",
      admittedAt: "2027-01-02T01:27:01+08:00",
      executions: [],
      webhookCalls: [],
      possibleWebhookDrops: [],
    },
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/events/log/{eventID}") {
      return { data: JSON.stringify(detailPayload), response: new Response(null) };
    }
    if (path === "/api/v1/webhooks") {
      return { data: { code: "ok", data: { items: [] } }, response: new Response(null) };
    }
    return { data: { code: "ok", data: {} }, response: new Response(null) };
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/events/log/{eventID}/diagnose") {
      return {
        data: {
          code: "ok",
          data: {
            eventID: "evt_1",
            items: [
              {
                automationID: "tsk_miss",
                name: "私聊兜底规则",
                enabled: true,
                ruleUpdatedAt: "2027-01-01T00:00:00Z",
                ruleUpdatedAfterEvent: false,
                matched: false,
                reason: "filter_mismatch",
                detail: "Session type is not cached; cannot confirm direct chat.",
              },
              {
                automationID: "tsk_check",
                name: "退款关键词分诊",
                enabled: true,
                ruleUpdatedAt: "2027-01-02T02:00:00Z",
                ruleUpdatedAfterEvent: true,
                matched: true,
                needsContentCheck: true,
                reason: "matched",
                detail:
                  "Session and trigger matched; content conditions (contains: 退款, 故障; ignorePrefixes: #) require reading the original message.",
              },
              {
                automationID: "tsk_ok",
                name: "全群日报",
                enabled: true,
                ruleUpdatedAt: "2027-01-01T00:00:00Z",
                ruleUpdatedAfterEvent: false,
                matched: true,
                reason: "matched",
              },
            ],
          },
        },
        response: new Response(null),
      };
    }
    return { data: { code: "ok", data: {} }, response: new Response(null) };
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <EventDrawer
        eventID="evt_1"
        channelsByID={new Map()}
        sessionNameOf={() => "运维群"}
        hasPrev={false}
        hasNext={false}
        onStep={vi.fn()}
        onClose={vi.fn()}
      />
    </QueryClientProvider>,
  );

  const checkBtn = await screen.findByRole("button", { name: eventsText.checkWithCurrentRules });
  fireEvent.click(checkBtn);

  await waitFor(() => expect(document.querySelector("[data-event-diagnostics]")).toBeTruthy());
  const rows = Array.from(document.querySelectorAll("[data-diag-state]"));
  expect(rows.map((el) => el.getAttribute("data-diag-state"))).toEqual(["ok", "check", "no"]);

  expect(rows[0].textContent).toContain("全群日报");
  expect(rows[0].textContent).toContain(eventsText.diagMatched);

  expect(rows[1].textContent).toContain("退款关键词分诊");
  expect(rows[1].textContent).toContain(eventsText.diagPendingContentCheck);
  expect(rows[1].textContent).not.toContain(eventsText.diagMatched);
  expect(rows[1].textContent).toContain("包含: 退款, 故障；排除: #");

  expect(rows[2].textContent).toContain("私聊兜底规则");
  expect(rows[2].textContent).toContain(eventsText.diagDirectUnresolvedDetail);
});
