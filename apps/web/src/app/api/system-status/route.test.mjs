import assert from "node:assert/strict";
import test from "node:test";
import { checkSystemStatus, resolveApiBaseUrl } from "./route.ts";

function jsonResponse(status, body) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

test("both endpoints healthy", async () => {
  const fetchMock = async (input) => {
    const url = String(input);
    if (url.endsWith("/healthz")) return jsonResponse(200, { status: "ok" });
    if (url.endsWith("/readyz")) return jsonResponse(200, { status: "ready" });
    return jsonResponse(404, {});
  };

  assert.deepEqual(await checkSystemStatus(fetchMock, "http://api"), {
    api: "reachable",
    database: "ready",
  });
});

test("API unreachable", async () => {
  const fetchMock = async () => {
    throw new Error("connection refused");
  };

  assert.deepEqual(await checkSystemStatus(fetchMock, "http://api"), {
    api: "unreachable",
    database: "unknown",
  });
});

test("database not ready", async () => {
  const fetchMock = async (input) => {
    const url = String(input);
    if (url.endsWith("/healthz")) return jsonResponse(200, { status: "ok" });
    if (url.endsWith("/readyz")) {
      return jsonResponse(503, { status: "not_ready" });
    }
    return jsonResponse(404, {});
  };

  assert.deepEqual(await checkSystemStatus(fetchMock, "http://api"), {
    api: "reachable",
    database: "not_ready",
  });
});

test("API reachable but database readiness check fails", async () => {
  const fetchMock = async (input) => {
    const url = String(input);
    if (url.endsWith("/healthz")) return jsonResponse(200, { status: "ok" });
    return jsonResponse(500, { status: "error" });
  };

  assert.deepEqual(await checkSystemStatus(fetchMock, "http://api"), {
    api: "reachable",
    database: "unknown",
  });
});

test("timeout maps database readiness to unknown", async () => {
  const fetchMock = async (input, init) => {
    const url = String(input);
    if (url.endsWith("/healthz")) return jsonResponse(200, { status: "ok" });

    await new Promise((_, reject) => {
      init?.signal?.addEventListener(
        "abort",
        () => reject(new DOMException("Aborted", "AbortError")),
        { once: true },
      );
    });
  };

  assert.deepEqual(await checkSystemStatus(fetchMock, "http://api"), {
    api: "reachable",
    database: "unknown",
  });
});

test("malformed readiness response maps database to unknown", async () => {
  const fetchMock = async (input) => {
    const url = String(input);
    if (url.endsWith("/healthz")) return jsonResponse(200, { status: "ok" });
    return new Response("not-json", {
      status: 200,
      headers: { "Content-Type": "text/plain" },
    });
  };

  assert.deepEqual(await checkSystemStatus(fetchMock, "http://api"), {
    api: "reachable",
    database: "unknown",
  });
});

test("response body parsing timeout maps database readiness to unknown", async () => {
  let readinessSignal;
  let abortTriggered = false;
  const fetchMock = async (input, init) => {
    const url = String(input);
    if (url.endsWith("/healthz")) return jsonResponse(200, { status: "ok" });
    readinessSignal = init.signal;
    return {
      ok: true,
      status: 200,
      json: () =>
        new Promise((_, reject) => {
          if (readinessSignal.aborted) {
            abortTriggered = true;
            reject(new DOMException("Aborted", "AbortError"));
            return;
          }
          readinessSignal.addEventListener(
            "abort",
            () => {
              abortTriggered = true;
              reject(new DOMException("Aborted", "AbortError"));
            },
            { once: true },
          );
        }),
    };
  };

  const startedAt = Date.now();
  const result = await checkSystemStatus(fetchMock, "http://api");
  const elapsedMs = Date.now() - startedAt;

  assert.deepEqual(result, {
    api: "reachable",
    database: "unknown",
  });
  assert.equal(readinessSignal?.aborted, true);
  assert.equal(abortTriggered, true);
  assert.ok(
    elapsedMs >= 1_800,
    `expected timeout to take at least 1.8 seconds, took ${elapsedMs}ms`,
  );
  assert.ok(
    elapsedMs <= 2_500,
    `expected timeout to finish within 2.5 seconds, took ${elapsedMs}ms`,
  );
});

test("malformed health response maps API to unreachable", async () => {
  const fetchMock = async (input) => {
    const url = String(input);
    if (url.endsWith("/healthz")) {
      return jsonResponse(200, { status: "unexpected" });
    }
    return jsonResponse(200, { status: "ready" });
  };

  assert.deepEqual(await checkSystemStatus(fetchMock, "http://api"), {
    api: "unreachable",
    database: "unknown",
  });
});

test("backend HTTP status mapping", async () => {
  const fetchMock = async (input) => {
    const url = String(input);
    if (url.endsWith("/healthz")) return jsonResponse(503, { status: "down" });
    return jsonResponse(503, { status: "not_ready" });
  };

  assert.deepEqual(await checkSystemStatus(fetchMock, "http://api"), {
    api: "unreachable",
    database: "unknown",
  });
});

test("API base URL resolution uses server and public fallbacks", () => {
  assert.equal(
    resolveApiBaseUrl(),
    process.env.API_BASE_URL ??
      process.env.NEXT_PUBLIC_API_BASE_URL ??
      "http://localhost:8080",
  );
});
