import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { randomBytes } from "node:crypto";

const origin = process.env.SHELL_BASE_URL;
const key = process.env.E2E_ADMIN_KEY;
const spec = process.argv[2];
assert.ok(origin && key);
const requestID = () => {
  const random = randomBytes(16);
  random.writeUIntBE(Date.now(), 0, 6);
  random[6] = (random[6] & 15) | 112;
  random[8] = (random[8] & 63) | 128;
  return random.toString("hex").replace(/^(........)(....)(....)(....)(.*)$/, "$1-$2-$3-$4-$5");
};
async function write(path, method, data, expected = "committed") {
  const response = await fetch(new URL(`/api/v1/${path}`, origin), {
    method,
    headers: { Authorization: `Bearer ${key}`, "Content-Type": typeof data === "string" ? "text/plain" : "application/json" },
    body: typeof data === "string" ? data : JSON.stringify(data),
  });
  const result = await response.json();
  assert.equal(response.ok, true, `${method} ${path}: ${JSON.stringify(result)}`);
  if (expected) assert.equal(result.data.status, expected, `${method} ${path}: ${JSON.stringify(result)}`);
  return result.data;
}
if (["assistant.spec.ts", "shell.spec.ts"].includes(spec)) {
  const patch = ["/data", "/topic"].map(path => `*** Add Directory: ${path}`).join("\n");
  await write("workspace/files/apply-patch", "POST", `*** Begin Patch\n*** Request ID: ${requestID()}\n${patch}\n*** End Patch\n`);
}
if (spec === "navigation-history.spec.ts") {
  await write("workspace/files/apply-patch", "POST", `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: /Projects\n*** End Patch\n`);
}
if (spec === "library-sidebar.spec.ts") {
  await write("workspace/files/apply-patch", "POST", `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: /Projects\n*** End Patch\n`);
  for (const name of ["Customers", "Tasks"]) {
    await write("workspace/tables", "POST", {
      requestID: requestID(), path: `/Projects/${name}.data`, name,
      fields: [{ name: "Name", kind: "text", primary: true }],
    });
  }
  const handbook = await readFile(new URL("../testdata/design-handbook.md", import.meta.url), "utf8");
  await write("workspace/files", "PUT", {
    requestID: requestID(), path: "/Projects/Design handbook.md", content: handbook, ifNoneMatch: "*",
  });
  await write("morning", "PUT", { name: "Studio Mac" }, null);
}
