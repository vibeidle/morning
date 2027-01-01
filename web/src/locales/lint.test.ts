// @vitest-environment node
import { fileURLToPath } from "node:url";
import { ESLint } from "eslint";
import { expect, it, vi } from "vitest";

vi.setConfig({ testTimeout: 30_000 });

const lint = new ESLint({ cwd: fileURLToPath(new URL("../../../", import.meta.url)), overrideConfigFile: "web/eslint.config.cjs" });
it.each([
  ["module-copy", "web/src/components/layout/app-layout.tsx", `import { pt } from "@/locales/plugins";
export const links = [{ to: "/plugins", label: pt("Title") }];`, [[2, /keep a key.*translate at render/i]], `
import { pt } from "@/locales/plugins";
const links = [{ to: "/plugins", label: "Title" as const }];
export function Sidebar() { return <a href={links[0].to}>{pt(links[0].label)}</a>; }`],
  ["stored-copy", "web/src/components/chat-library-result.tsx", `import { useQuery, useMutation } from "@tanstack/react-query";
import { useState } from "react";
import { chatText } from "@/locales/chat";
import { wt } from "@/locales/library";
export function useHistory() {
  useState(() => chatText.openedMessagesNearThatTime);
  useMutation({ mutationFn: async () => ({ notice: chatText.openedMessagesNearThatTime }) });
  return useQuery({ queryKey: ["message-target"], queryFn: async () => {
    return { time: "now", notice: chatText.openedMessagesNearThatTime };
  } });
}
export function History() {
  const [notice, setNotice] = useState("");
  return <button onClick={() => setNotice(wt("MissingReceipt"))}>{notice}</button>;
}`, [6, 7, 9, 14].map(line => [line, /keep a key.*translate at render/i]), `
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { chatText } from "@/locales/chat";
import { wt } from "@/locales/library";
export function History() {
  const [receipt, setReceipt] = useState<"MissingReceipt">();
  const { data } = useQuery({ queryKey: ["message-target"], queryFn: async () => {
    return { time: "now", notice: "openedMessagesNearThatTime" as const };
  } });
  const notice = data && chatText[data.notice];
  return <button onClick={() => { console.log(wt("MissingReceipt")); setReceipt("MissingReceipt"); }}>
    {notice ?? chatText.chatMessages}{receipt && wt(receipt)}
  </button>;
}`],
  ["lazy-copy", "web/src/pages/channel-detail.tsx", `import { useMutation } from "@tanstack/react-query";
import { parseJSONObject } from "@/lib/api";
import { liveCopy } from "@/locales/operations-copy";
import { channelsText } from "@/locales/channels";
export function ToolDialog() {
  const mutation = useMutation({ mutationFn: () => parseJSONObject("{}", () => channelsText.arguments) });
  return <button onClick={() => mutation.mutate()}>{liveCopy(() => channelsText.run)}</button>;
}`, [], `
import { useMutation } from "@tanstack/react-query";
import { parseJSONObject } from "@/lib/api";
import { liveCopy } from "@/locales/operations-copy";
import { channelsText } from "@/locales/channels";
export function ToolDialog() {
  const mutation = useMutation({ mutationFn: () => parseJSONObject("{}", () => channelsText.arguments) });
  return <button onClick={() => mutation.mutate()}>{liveCopy(() => channelsText.run)}</button>;
}`],
  ["error-kind", "web/src/pages/tools.tsx", `export function classify(error: Error, problem: { code: string; message: string }) {
  if (error.message.includes("有效")) return 1;
  if (error.message.startsWith("local-validation:")) return 2;
  if (problem.message === "not found") return 3;
  if (/invalid/.test(error.message)) return 4;
  if (error.message.match(/invalid/)) return 5;
  switch (error.message) { case "invalid": return 6; }
}`, [2, 3, 4, 5, 6, 7].map(line => [line, /stable code/i]), `
import { LocalizedError } from "@/locales/localized-error";
export function render(error: unknown) {
  if (error instanceof LocalizedError && error.code === "invalid-json") return <p>Invalid JSON</p>;
  if (error instanceof Error) { console.error(error.message); return <p>{error.message}</p>; }
}`],
] as const)("enforces the %s localization rule", async (_name, filePath, bad, expected, good) => {
  const [before] = await lint.lintText(bad, { filePath });
  expect(before.messages.map(({ line }) => line)).toEqual(expected.map(([line]) => line));
  before.messages.forEach(({ message }, index) => expect(message).toMatch(expected[index][1] as RegExp));
  const [after] = await lint.lintText(good, { filePath });
  expect(after.messages).toEqual([]);
});

it("blocks classifying errors through cross-module imported errorMessage", async () => {
  const bad = `import { errorMessage, errorMessage as readError } from "@/lib/api";
export function classify(err: unknown) {
  if (errorMessage(err) === "file exceeds 2 GiB") return "too-large";
  const message = errorMessage(err);
  if (message === "file exceeds 2 GiB") return "too-large";
  if (readError(err).includes("2 GiB")) return "too-large";
  return message;
}`;
  const [before] = await lint.lintText(bad, { filePath: "web/src/lib/file-upload.ts" });
  expect(before.messages.map(({ line, ruleId }) => [line, ruleId])).toEqual([
    [3, "morning/no-error-message-classification"],
    [4, "morning/no-error-message-classification"],
    [6, "morning/no-error-message-classification"],
  ]);

  const good = `import { errorMessage } from "@/lib/api";
export function classify(err: unknown) {
  if (err instanceof Error && "code" in err && err.code === "size") return "too-large";
  return errorMessage(err);
}`;
  const [after] = await lint.lintText(good, { filePath: "web/src/lib/file-upload.ts" });
  expect(after.messages).toEqual([]);
});

it.each([
  ["state spread through a local object and text alias", `import { useState } from "react";
import { wt } from "@/locales/library";
export function Back() {
  const [state, setState] = useState({ message: "" });
  const label = wt;
  return <button onClick={() => {
    const update = { message: label("Cancel") };
    setState({ ...state, ...update });
  }}>{state.message}</button>;
}`, [7]],
  ["state setter using a local or one of its properties", `import { useState } from "react";
import { wt } from "@/locales/library";
export function Back() {
  const [message, setMessage] = useState("");
  return <button onClick={() => {
    const update = wt("Cancel");
    setMessage(update);
    let notice = { message: wt("Cancel") };
    setMessage(notice.message);
  }}>{message}</button>;
}`, [6, 8]],
  ["state spread through a local object containing a key", `import { useState } from "react";
import { wt } from "@/locales/library";
export function Back() {
  const [state, setState] = useState<{ key?: "Cancel" }>({});
  return <button onClick={() => {
    const update = { key: "Cancel" as const };
    setState({ ...state, ...update });
  }}>{state.key && wt(state.key)}</button>;
}`, []],
  ["an inline query returning a local", `import { useQuery } from "@tanstack/react-query";
import { chatText } from "@/locales/chat";
export function useTarget() {
  return useQuery({ queryKey: ["target"], queryFn: async () => {
    const result = { notice: chatText.openedMessagesNearThatTime };
    return { ...result };
  } });
}`, [5]],
  ["a named query returning catalog copy", `import { useQuery } from "@tanstack/react-query";
import { chatText } from "@/locales/chat";
async function readTarget() { return { notice: chatText.openedMessagesNearThatTime }; }
export function useTarget() { return useQuery({ queryKey: ["target"], queryFn: readTarget }); }`, [3]],
  ["a named arrow mutation returning a local", `import { useMutation } from "@tanstack/react-query";
import { chatText } from "@/locales/chat";
const mutationFn = async () => {
  const result = { notice: chatText.openedMessagesNearThatTime };
  return result.notice;
};
export function useTarget() { return useMutation({ mutationFn }); }`, [4]],
  ["a query logging direct and local catalog copy without returning it", `import { useQuery } from "@tanstack/react-query";
import { chatText } from "@/locales/chat";
export function useTarget() {
  return useQuery({ queryKey: ["target"], queryFn: async () => {
    console.log(chatText.openedMessagesNearThatTime);
    const notice = chatText.openedMessagesNearThatTime;
    return (console.log(notice), { status: "ready" });
  } });
}`, []],
  ["a mutation returning only the logger's void result", `import { useMutation } from "@tanstack/react-query";
import { chatText } from "@/locales/chat";
export function useTarget() {
  return useMutation({ mutationFn: async () => console.log(chatText.openedMessagesNearThatTime) });
}`, []],
  ["locals written to a module binding and object property", `import { chatText } from "@/locales/chat";
let stored = "";
const store = { notice: "" };
export function remember() {
  const notice = chatText.openedMessagesNearThatTime;
  stored = notice;
  let result = { notice: chatText.openedMessagesNearThatTime };
  store.notice = result.notice;
}
export function readNotice() { return stored || store.notice; }`, [5, 7]],
  ["an identically named local that does not reach the setter", `import { useState } from "react";
import { wt } from "@/locales/library";
export function Back() {
  const [key, setKey] = useState<"Cancel">();
  const update = wt("Cancel");
  return <button onClick={() => {
    const update = "Cancel";
    setKey(update);
  }}>{key ? wt(key) : update}</button>;
}`, []],
] as const)("checks stored catalog copy: %s", async (_name, code, lines) => {
  const [result] = await lint.lintText(code, { filePath: "web/src/components/chat-library-result.tsx" });
  expect(result.messages.map(({ line, ruleId }) => [line, ruleId])).toEqual(
    lines.map(line => [line, "morning/no-stored-catalog-copy"]),
  );
});

it.each([
  ["parseJSONObject", `import { useMutation } from "@tanstack/react-query";
import { parseJSONObject } from "@/lib/api";
import { channelsText } from "@/locales/channels";
export function useCall() {
  return useMutation({ mutationFn: async (input: string) => parseJSONObject(input, () => channelsText.arguments) });
}`],
  ["liveCopy", `import { useMutation } from "@tanstack/react-query";
import { toast } from "sonner";
import { formatMessage } from "@/locales/format-message";
import { filesText } from "@/locales/files";
import { liveCopy } from "@/locales/operations-copy";
export function useUpload() {
  return useMutation({ mutationFn: async (count: number) => {
    toast.success(liveCopy(() => formatMessage(filesText.uploadedCount, { count })));
  } });
}`],
])("allows a lazy lookup in %s", async (_name, code) => {
  const [result] = await lint.lintText(code, { filePath: "web/src/lib/file-upload.ts" });
  expect(result.messages).toEqual([]);
});

it("catches module-scope locale helpers by string return type under TS 6+", async () => {
  const bad = `import { eventDisplayLabel } from "@/locales/events";
export const defaultLabel = eventDisplayLabel("message.created");`;
  const [before] = await lint.lintText(bad, { filePath: "web/src/pages/tools.tsx" });
  expect(before.messages.map(({ line, ruleId }) => [line, ruleId])).toEqual([
    [2, "morning/no-module-catalog-copy"],
  ]);

  const good = `import { eventDisplayLabel } from "@/locales/events";
export function renderLabel() { return eventDisplayLabel("message.created"); }`;
  const [after] = await lint.lintText(good, { filePath: "web/src/pages/tools.tsx" });
  expect(after.messages).toEqual([]);
});
