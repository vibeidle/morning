import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { PlainMessage } from "./assistant-turn";
import { MessageRow } from "./conversation";

const download = vi.hoisted(() => {
  let release!: () => void;
  const ready = new Promise<void>((resolve) => { release = resolve; });
  return { ready, release };
});
vi.mock("./markdown", async (original) => {
  await download.ready;
  return original();
});

afterEach(cleanup);

it("keeps chat and assistant text while the real Markdown renderer downloads", async () => {
  const message = { id: "m1", channelID: "ch_1", sessionID: "s1", type: "text" };
  render(<>
    <MessageRow message={{ ...message, content: "chat line\nsecond line" }} />
    <PlainMessage message={{ ...message, content: "assistant line\nsecond line" }} />
  </>);
  expect(screen.getByText("chat line second line")).toBeTruthy();
  expect(screen.getByText("assistant line second line")).toBeTruthy();
  await act(async () => { download.release(); await vi.dynamicImportSettled(); });
  expect(screen.getByText("assistant line second line").textContent).toBe("assistant line\nsecond line");
});
