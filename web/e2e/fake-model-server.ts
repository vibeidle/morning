import { startFakeModel } from "./fake-model.ts";

/**
 * Entry point of the fake model container. The port is the container port that the test stack
 * publishes on the host, so the morning container reaches it through host.docker.internal.
 * Node runs this TypeScript file directly (type stripping), so the import carries the .ts extension.
 */
const port = Number(process.env.E2E_MODEL_PORT ?? 8080);
await startFakeModel(port);
console.log(`fake model listening on ${port}`);
