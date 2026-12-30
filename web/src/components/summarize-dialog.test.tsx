import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { channelsText } from "@/locales/channels";
import { chooseLocale } from "@/locales/locale-state";
import { SummarizeDialog } from "./summarize-dialog";

const navigateMock = vi.fn();
const toastSuccessMock = vi.fn();
const toastErrorMock = vi.fn();
const postMock = vi.fn();

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => navigateMock,
}));

vi.mock("sonner", () => ({
  toast: {
    success: (...args: unknown[]) => toastSuccessMock(...args),
    error: (...args: unknown[]) => toastErrorMock(...args),
  },
}));

vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return {
    ...actual,
    client: {
      ...actual.client,
      POST: (...args: unknown[]) => postMock(...args),
    },
  };
});

function renderDialog(props: Partial<Parameters<typeof SummarizeDialog>[0]> = {}) {
  const queryClient = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  const onOpenChange = vi.fn();
  render(
    <QueryClientProvider client={queryClient}>
      <SummarizeDialog
        open
        onOpenChange={onOpenChange}
        channelID="ch_vip"
        sessionID="vip_group@group"
        targetName="VIP Group"
        {...props}
      />
    </QueryClientProvider>,
  );
  return { onOpenChange };
}

afterEach(() => {
  vi.clearAllMocks();
  void chooseLocale("");
});

describe("SummarizeDialog", () => {
  it("submits POST /api/v1/analyze/summarize with default 7d window, current locale language, and focus, then exposes Run link in toast", async () => {
    void chooseLocale("en");
    postMock.mockResolvedValue({
      response: new Response(null, { status: 200 }),
      data: {
        code: "ok",
        data: {
          id: "run_sum_01",
          originKind: "api",
          status: "queued",
        },
      },
    });
    const { onOpenChange } = renderDialog();

    expect(screen.getByRole("radio", { name: channelsText.analyzeRange7d }).getAttribute("aria-checked")).toBe("true");
    fireEvent.change(screen.getByPlaceholderText(channelsText.analyzeFocusPlaceholder), {
      target: { value: "Focus on pricing objections" },
    });
    fireEvent.click(screen.getByRole("button", { name: channelsText.analyzeStartButton }));

    await waitFor(() => {
      expect(postMock).toHaveBeenCalledTimes(1);
    });
    const [path, options] = postMock.mock.calls[0] as [string, { body: Record<string, string> }];
    expect(path).toBe("/api/v1/analyze/summarize");
    expect(options.body.channelID).toBe("ch_vip");
    expect(options.body.sessionID).toBe("vip_group@group");
    expect(options.body.language).toBe("en");
    expect(options.body.focus).toBe("Focus on pricing objections");
    const spanMs = Date.parse(options.body.end) - Date.parse(options.body.start);
    expect(spanMs).toBeGreaterThanOrEqual(6.9 * 24 * 3600_000);
    expect(spanMs).toBeLessThanOrEqual(7.1 * 24 * 3600_000);

    await waitFor(() => {
      expect(onOpenChange).toHaveBeenCalledWith(false);
    });
    expect(toastSuccessMock).toHaveBeenCalledTimes(1);
    const toastOpts = toastSuccessMock.mock.calls[0][1] as { action: { onClick: () => void } };
    toastOpts.action.onClick();
    expect(navigateMock).toHaveBeenCalledWith({ to: "/runs/$runID", params: { runID: "run_sum_01" } });
  });

  it("sends zh-Hans language when the app locale is switched to Chinese", async () => {
    void chooseLocale("zh-Hans");
    postMock.mockResolvedValue({
      response: new Response(null, { status: 200 }),
      data: {
        code: "ok",
        data: {
          id: "run_sum_zh",
          originKind: "api",
          status: "queued",
        },
      },
    });
    renderDialog();

    fireEvent.click(screen.getByRole("button", { name: channelsText.analyzeStartButton }));

    await waitFor(() => {
      expect(postMock).toHaveBeenCalledTimes(1);
    });
    const [, options] = postMock.mock.calls[0] as [string, { body: Record<string, string> }];
    expect(options.body.language).toBe("zh-Hans");
  });

  it("validates custom range ordering before submitting", () => {
    renderDialog();
    fireEvent.click(screen.getByRole("radio", { name: channelsText.analyzeRangeCustom }));
    fireEvent.change(screen.getByLabelText(channelsText.analyzeStartLabel), { target: { value: "2026-12-08T12:00" } });
    fireEvent.change(screen.getByLabelText(channelsText.analyzeEndLabel), { target: { value: "2026-12-07T12:00" } });
    fireEvent.click(screen.getByRole("button", { name: channelsText.analyzeStartButton }));

    expect(screen.getByRole("alert").textContent).toContain(channelsText.analyzeInvalidRange);
    expect(postMock).not.toHaveBeenCalled();
  });
});
