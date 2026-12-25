import { createMorningClient, type MorningClient } from "../../../../internal/base/pluginview/morning-client";

/** Singleton frozen MorningClient facade exposed as window.morningKit.client, sharing canonical logic with morning-client.ts. */
export const kitClient: MorningClient = Object.freeze(createMorningClient());
