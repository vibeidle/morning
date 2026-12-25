/**
 * Copies plain text to the clipboard, using the async Clipboard API when
 * available and falling back to a temporary off-screen textarea with
 * document.execCommand("copy") for non-secure (e.g. LAN HTTP) contexts.
 */
export async function copyTextToClipboard(text: string): Promise<void> {
  if (typeof navigator !== "undefined" && navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
    try {
      await navigator.clipboard.writeText(text);
      return;
    } catch {
      if (typeof document === "undefined" || typeof document.execCommand !== "function") {
        throw new Error("Clipboard write failed.");
      }
    }
  }
  if (typeof document === "undefined" || typeof document.execCommand !== "function") {
    throw new Error("Clipboard is unavailable.");
  }
  const previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  const dialogContainer =
    previousFocus?.closest<HTMLElement>('[role="dialog"], [role="alertdialog"]')
    ?? document.querySelector<HTMLElement>('[role="dialog"][data-state="open"], [role="alertdialog"][data-state="open"]');
  const container = dialogContainer ?? document.body;
  const area = document.createElement("textarea");
  area.value = text;
  area.setAttribute("readonly", "");
  area.style.position = "fixed";
  area.style.opacity = "0";
  area.style.pointerEvents = "none";
  container.appendChild(area);
  area.focus({ preventScroll: true });
  area.select();
  try {
    if (!document.execCommand("copy")) {
      throw new Error("Clipboard write failed.");
    }
  } finally {
    area.remove();
    if (previousFocus && previousFocus.isConnected) {
      previousFocus.focus({ preventScroll: true });
    }
  }
}
