import { describe, expect, it } from "vitest";
import { chatLink, chatSearch, pluginMessage } from "./chat-link";

it("preserves opaque identities and the full source timestamp", () => {
  const at = "2026-10-15T12:34:56.123456789+08:00";
  const link = chatLink({ channelID: "ch_1", sessionID: "000/群", messageID: "000/原消息", at });
  expect(link.params).toEqual({ channelID: "ch_1", sessionID: "000/群" });
  expect(chatSearch(link.search)).toEqual({ message: "000/原消息", at });
});

it.each(["", "0001-01-01T00:00:00Z", "2026-10-15", "2026-10-15T12:00:00", ["2026-10-15T12:00:00Z"], 123])("does not treat %s as a known source time", (at) => {
  expect(chatSearch({ message: ["m1"], at })).toEqual({ message: undefined, at: undefined });
});

describe("plugin source links", () => {
  it("keeps each opaque source component intact", () => {
    expect(pluginMessage("morning://channels/ch_test/sessions/room%2Fone/messages/message%2Fone%3Fx")).toEqual({ channelID: "ch_test", sessionID: "room/one", messageID: "message/one?x" });
  });
  it("rejects partial references and other protocols", () => {
    for (const ref of ["https://channels/ch/sessions/s/messages/m", "morning://channels/ch/sessions/s/messages/m?admin=true", "morning://channels/ch/sessions/s/messages/m/extra", "morning://channels/ch/sessions//messages/m"]) expect(() => pluginMessage(ref)).toThrow();
  });
});
