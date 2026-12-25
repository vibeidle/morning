/**
 * Container addresses for the E2E stack. scripts/web-e2e.sh starts the tested morning and the test
 * tools as two Compose projects and passes these origins in through the environment; the specs never
 * fall back to a fixed loopback port, so nothing depends on the host loopback or a host browser.
 */
function required(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is not set; start the stack with scripts/web-e2e.sh`);
  return value;
}

/** morning origin as the browser and the runner reach it: the host published port. */
export const BASE_URL = required("E2E_BASE_URL");
/** Fake model origin as the morning container reaches it: the host published port. */
export const MODEL_URL = required("E2E_MODEL_URL");
/** testsource control plane; it shares the runner's network namespace, so loopback is that namespace. */
export const TEST_SOURCE_URL = required("E2E_SOURCE_URL");
export const TEST_SOURCE_EVENTS_URL = `${TEST_SOURCE_URL}/events`;

// Synthetic credential for an isolated temporary instance only; the container uses the same value.
export const ADMIN_KEY = required("E2E_ADMIN_KEY");

/** Host-backed directory isolated by run and database variant. */
export const ARTIFACT_DIR = required("E2E_ARTIFACT_DIR");
