import { beforeEach, describe, expect, it } from "vitest";
import { chooseLocale } from "@/locales/locale-state";
import { eventsText } from "@/locales/events";
import { automationDotsOf, automationDotState, webhookDotsOf } from "./event-visual";

describe("event-visual (Wave 3 F3 / M7)", () => {
  beforeEach(() => chooseLocale("zh-Hans"));

  it("maps not_admitted, rejected, and run_failed to red (bad) and retrying/deferred to blue (run)", () => {
    for (const status of ["failed", "run_failed", "not_admitted", "rejected", "interrupted"]) {
      const mapped = automationDotState(status);
      expect(mapped.state, status).toBe("bad");
      expect(mapped.detail, status).toBe(eventsText.dotBad);
    }

    const retrying = automationDotState("retrying");
    expect(retrying.state).toBe("run");
    expect(retrying.detail).toBe(eventsText.dotRetrying);

    const deferred = automationDotState("deferred");
    expect(deferred.state).toBe("run");
    expect(deferred.detail).toBe(eventsText.dotDeferred);

    const coalesced = automationDotState("coalesced");
    expect(coalesced.state).toBe("merged");
    expect(coalesced.detail).toBe(eventsText.dotMerged);

    const dots = automationDotsOf({
      automations: [
        { automationID: "a1", name: "R1", status: "not_admitted", reason: "source_unreadable" },
        { automationID: "a2", name: "R2", status: "rejected", reason: "source_permission" },
        { automationID: "a3", name: "R3", status: "run_failed", reason: "retry_exhausted" },
        { automationID: "a4", name: "R4", status: "retrying" },
        { automationID: "a5", name: "R5", status: "deferred" },
      ],
    });
    expect(dots.map((d) => d.state)).toEqual(["bad", "bad", "bad", "run", "run"]);
  });

  it("renders webhook status=failed with statusCode=200 (body read timeout) as red (bad), never green", () => {
    const dots = webhookDotsOf({
      webhooks: [
        { webhookID: "wh_1", name: "Slow Body Hook", status: "failed", statusCode: 200 },
        { webhookID: "wh_2", name: "OK Hook", status: "succeeded", statusCode: 200 },
        { webhookID: "wh_3", name: "Conn Timeout", status: "failed", statusCode: 0 },
      ],
    });
    expect(dots[0].state).toBe("bad");
    expect(dots[0].detail).toContain("200");
    expect(dots[1].state).toBe("ok");
    expect(dots[2].state).toBe("warn");
  });
});
