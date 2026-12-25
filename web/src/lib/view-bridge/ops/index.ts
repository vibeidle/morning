import { pt } from "@/locales/plugins";
import { isIgnoredPluginConsoleError, type BridgeOpHandler } from "../types";
import { filesOp } from "./files";
import { abortOp, httpOp } from "./http";
import { uiOp } from "./ui";

export { resolveErrorPolicy } from "./http";

const eventsOp: BridgeOpHandler = () => ({});

const lifecycleOp: BridgeOpHandler = (data, ctx) => {
  const action = typeof data.action === "string" ? data.action : "";
  if (action === "ready") return ctx.markReady();
  if (action === "error") {
    const text = String(data.text ?? "").slice(0, 4096);
    if (!isIgnoredPluginConsoleError(text)) ctx.failStartup(text);
    return {};
  }
  if (action === "console") {
    const text = String(data.text ?? "").slice(0, 4096);
    if (!isIgnoredPluginConsoleError(text)) ctx.appendConsoleLog(text);
    return {};
  }
  throw new Error(pt("UnsupportedOpError"));
};

/** OP_HANDLERS maps the 6 canonical MorningViewBridgeOp primitives to their handlers. */
export const OP_HANDLERS: Record<MorningViewBridgeOp, BridgeOpHandler> = {
  http: httpOp,
  abort: abortOp,
  files: filesOp,
  ui: uiOp,
  events: eventsOp,
  lifecycle: lifecycleOp,
};
