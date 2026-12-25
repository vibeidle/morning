"""Load the shared Library fixture into a fresh disposable server."""

import http.client
import json
import os
from pathlib import Path
import re
import subprocess
import time
from urllib.parse import urlsplit
import uuid


def request_id():
    value = bytearray(uuid.uuid4().bytes)
    value[:6] = (time.time_ns() // 1_000_000).to_bytes(6, "big")
    value[6] = (value[6] & 0x0F) | 0x70
    return str(uuid.UUID(bytes=bytes(value)))


def seed(home, origin, key):
    pattern = r"/morning-[^/]+(?:/[^/]+)*"
    if not (re.fullmatch("/tmp" + pattern, home) and
            re.fullmatch(re.escape(str(Path("/tmp").resolve())) + pattern, str(Path(home).resolve()))):
        raise ValueError("MORNING_HOME must be under /tmp/morning-")
    if not re.fullmatch(r"http://127\.0\.0\.1:[1-9][0-9]{0,4}", origin) or urlsplit(origin).port in (5031, 8080):
        raise ValueError("expected a disposable loopback SHELL_BASE_URL")
    if not key.strip():
        raise ValueError("missing E2E_ADMIN_KEY")
    socket = Path(home) / "run/daemon.sock"
    if socket.resolve() != Path(home).resolve() / "run/daemon.sock":
        raise ValueError("unexpected control socket location")
    if socket.exists():
        address = subprocess.check_output(["curl", "-q", "--noproxy", "*", "-fsS", "--max-time", "5", "--unix-socket", str(socket), "-H", "X-Morning-CLI-Protocol: 1", "http://localhost/v1/browser-address"])
        owned_origin = json.loads(address)["data"]["url"].rstrip("/")
    else:
        ready = json.loads((Path(home) / "native-ready.json").read_text())
        owned_origin = ready["origin"].rstrip("/")
    if owned_origin != origin:
        raise ValueError("SHELL_BASE_URL does not belong to MORNING_HOME")

    def write(route, method="POST", **body):
        conn = http.client.HTTPConnection("127.0.0.1", urlsplit(origin).port, timeout=10)
        try:
            conn.request(method, "/api/v1/workspace/" + route,
                         json.dumps({**body, "requestID": request_id()}).encode(),
                         {"Authorization": "Bearer " + key, "Content-Type": "application/json"})
            response = conn.getresponse()
            result = json.load(response)
            if not 200 <= response.status < 300 or result["data"]["status"] != "committed":
                raise ValueError(f"{route}: {response.status} {result}")
            return result["data"]["items"]
        finally:
            conn.close()

    fixture = json.loads(Path(__file__).with_name("plain-library.json").read_text())
    table, = write("tables", **fixture["table"])
    document = fixture["document"]
    conn = http.client.HTTPConnection("127.0.0.1", urlsplit(origin).port, timeout=10)
    try:
        conn.request("PUT", "/api/v1/workspace/files", json.dumps({**document, "ifNoneMatch": "*", "requestID": request_id()}).encode(),
                     {"Authorization": "Bearer " + key, "Content-Type": "application/json"})
        response = conn.getresponse()
        result = json.load(response)
        if not 200 <= response.status < 300 or result["data"]["status"] != "committed":
            raise ValueError(f"files: {response.status} {result}")
        doc = result["data"]["items"][0]
    finally:
        conn.close()
    rows = fixture["rows"]
    first = {**rows[0], "附件": doc["nodeID"]}
    dependency = first.pop("依赖")
    endpoint = f"tables/{table['nodeID']}/rows"
    inserted = write(endpoint, rows=[first, *rows[1:]])
    source = inserted[0]
    target = inserted[next(i for i, row in enumerate(rows) if row["设备"] == dependency)]
    write(endpoint, method="PATCH", updates=[{"row": source["rowID"], "set": {"依赖": target["rowID"]}}])
    print(f"{fixture['table']['path']}: {len(inserted)} rows")


if __name__ == "__main__":
    seed(*(os.environ.get(name, "") for name in ("MORNING_HOME", "SHELL_BASE_URL", "E2E_ADMIN_KEY")))
