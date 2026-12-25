export default () => {
  const ref = morning.context.invocation?.messageRef;
  if (!ref) return { ignored: true, reason: "No source message" };
  const message = morning.call("message.read", { channelID: ref.channelID, sessionID: ref.sessionID, messageID: ref.messageID });
  const content = message.content || "";
  if (!content.startsWith("/todo add ")) return { ignored: true };
  const text = content.slice("/todo add ".length).trim();
  if (!text) return { ignored: true };
  const source = "morning://channels/" + encodeURIComponent(ref.channelID) + "/sessions/" + encodeURIComponent(ref.sessionID) + "/messages/" + encodeURIComponent(ref.messageID);
  const table = "/Plugins/local-todo/items.data";
  const receipt = morning.call("table.batch", {
    requestID: morning.context.requestID,
    items: [
      { kind: "delete", table, filter: { field: "Source message", op: "eq", value: source }, maxRows: 1, expectedCount: 0 },
      { kind: "insert", table, rows: [{ Task: text, Status: "open", "Source message": source }] }
    ]
  });
  if (receipt.error?.code === "count_mismatch") return { ignored: true, reason: "already added" };
  return receipt;
};
