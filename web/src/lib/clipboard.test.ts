import { createElement } from "react";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Dialog, DialogContent, DialogHeader } from "@/components/ui/dialog";
import { copyTextToClipboard } from "./clipboard";

describe("copyTextToClipboard", () => {
  const originalClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  const originalExecCommand = Object.getOwnPropertyDescriptor(document, "execCommand");

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    if (originalClipboard) {
      Object.defineProperty(navigator, "clipboard", originalClipboard);
    } else {
      Reflect.deleteProperty(navigator, "clipboard");
    }
    if (originalExecCommand) {
      Object.defineProperty(document, "execCommand", originalExecCommand);
    } else {
      Reflect.deleteProperty(document, "execCommand");
    }
    document.body.innerHTML = "";
  });

  it("uses navigator.clipboard.writeText when available", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

    await copyTextToClipboard("hello secure context");

    expect(writeText).toHaveBeenCalledTimes(1);
    expect(writeText).toHaveBeenCalledWith("hello secure context");
    expect(document.querySelectorAll("textarea")).toHaveLength(0);
  });

  it("falls back to a temporary textarea and execCommand in non-secure contexts and cleans up", async () => {
    Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
    let capturedValue = "";
    let textareaCountDuringCopy = 0;
    const execCommand = vi.fn((command: string) => {
      if (command === "copy") {
        const areas = document.querySelectorAll("textarea");
        textareaCountDuringCopy = areas.length;
        capturedValue = areas[0]?.value ?? "";
        return true;
      }
      return false;
    });
    Object.defineProperty(document, "execCommand", { value: execCommand, configurable: true });

    await copyTextToClipboard("http://192.168.1.50:5031/workspace?nodeID=n1");

    expect(execCommand).toHaveBeenCalledWith("copy");
    expect(textareaCountDuringCopy).toBe(1);
    expect(capturedValue).toBe("http://192.168.1.50:5031/workspace?nodeID=n1");
    expect(document.querySelectorAll("textarea")).toHaveLength(0);
  });

  it("falls back when navigator.clipboard.writeText rejects and removes the textarea on failure", async () => {
    const writeText = vi.fn().mockRejectedValue(new DOMException("Denied", "NotAllowedError"));
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    const execCommand = vi.fn().mockReturnValue(false);
    Object.defineProperty(document, "execCommand", { value: execCommand, configurable: true });

    await expect(copyTextToClipboard("secret")).rejects.toThrow("Clipboard write failed.");
    expect(writeText).toHaveBeenCalledWith("secret");
    expect(execCommand).toHaveBeenCalledWith("copy");
    expect(document.querySelectorAll("textarea")).toHaveLength(0);
  });

  it("mounts the fallback textarea inside an open Radix Dialog focus trap, keeps selection, and restores focus", async () => {
    const user = userEvent.setup();
    Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
    let activeDuringCopy: Element | null = null;
    let mountedInsideDialog = false;
    let selectedText = "";
    let textareaValue = "";
    const execCommand = vi.fn((command: string) => {
      if (command !== "copy") return false;
      activeDuringCopy = document.activeElement;
      const dialog = screen.getByRole("dialog");
      mountedInsideDialog = activeDuringCopy instanceof HTMLTextAreaElement && dialog.contains(activeDuringCopy);
      if (activeDuringCopy instanceof HTMLTextAreaElement) {
        textareaValue = activeDuringCopy.value;
        selectedText = activeDuringCopy.value.slice(
          activeDuringCopy.selectionStart ?? 0,
          activeDuringCopy.selectionEnd ?? 0,
        );
      }
      return true;
    });
    Object.defineProperty(document, "execCommand", { value: execCommand, configurable: true });

    let copyPromise: Promise<void> | undefined;
    render(
      createElement(
        Dialog,
        { open: true },
        createElement(
          DialogContent,
          null,
          createElement(DialogHeader, { title: "About this value" }),
          createElement(
            "button",
            {
              type: "button",
              onClick: () => {
                copyPromise = copyTextToClipboard("row-id-42");
              },
            },
            "Copy row ID",
          ),
        ),
      ),
    );

    const copyButton = screen.getByRole("button", { name: "Copy row ID" });
    await user.click(copyButton);
    await copyPromise;

    expect(execCommand).toHaveBeenCalledWith("copy");
    expect(activeDuringCopy).toBeInstanceOf(HTMLTextAreaElement);
    expect(mountedInsideDialog).toBe(true);
    expect(textareaValue).toBe("row-id-42");
    expect(selectedText).toBe("row-id-42");
    expect(document.querySelectorAll("textarea")).toHaveLength(0);
    expect(document.activeElement).toBe(copyButton);
  });
});
