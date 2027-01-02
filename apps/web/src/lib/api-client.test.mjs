import assert from "node:assert/strict";
import test from "node:test";
import {
  ApiError,
  createApiClient,
  getApiMode,
  isLiveApiMode,
  isValidRequestId,
  resolveApiBaseUrl,
} from "./api-client.ts";

function jsonResponse(status, body, headers = {}) {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      "Content-Type": "application/json; charset=utf-8",
      ...headers,
    },
  });
}

test("getApiMode and isLiveApiMode distinguish demo vs live mode", () => {
  assert.equal(getApiMode({}), "demo");
  assert.equal(isLiveApiMode({}), false);
  assert.equal(getApiMode({ NEXT_PUBLIC_API_BASE_URL: "   " }), "demo");
  assert.equal(
    getApiMode({ NEXT_PUBLIC_API_BASE_URL: "https://api.example.com" }),
    "live",
  );
  assert.equal(
    isLiveApiMode({ NEXT_PUBLIC_API_BASE_URL: "https://api.example.com" }),
    true,
  );
});

test("resolveApiBaseUrl accepts valid http/https origins and strips trailing slash", () => {
  assert.equal(
    resolveApiBaseUrl("https://api.accordrail.example/"),
    "https://api.accordrail.example",
  );
  assert.equal(
    resolveApiBaseUrl("http://localhost:8080"),
    "http://localhost:8080",
  );
  assert.equal(
    resolveApiBaseUrl(undefined, { currentHostname: "localhost" }),
    "http://localhost:8080",
  );
});

test("resolveApiBaseUrl rejects invalid schemes, credentials, paths, and hosted fallback", () => {
  for (const invalid of [
    "javascript:alert(1)",
    "data:text/plain,hi",
    "ftp://api.example.com",
    "https://user:secret@api.example.com",
    "https://api.example.com/v1",
    "https://api.example.com?token=1",
    "https://api.example.com#frag",
    "not-a-url",
  ]) {
    assert.throws(
      () => resolveApiBaseUrl(invalid),
      (err) => err instanceof ApiError && err.code === "invalid_base_url",
      `expected rejection for ${invalid}`,
    );
  }

  assert.throws(
    () => resolveApiBaseUrl("", { currentHostname: "app.accordrail.example" }),
    (err) => err instanceof ApiError && err.code === "invalid_base_url",
  );
});

test("isValidRequestId mirrors backend validation rules", () => {
  assert.equal(isValidRequestId("req-404_abc.1:2"), true);
  assert.equal(isValidRequestId(""), false);
  assert.equal(isValidRequestId("bad id with spaces"), false);
  assert.equal(isValidRequestId("a".repeat(129)), false);
});

test("parses canonical PR #97 error envelope and propagates request_id", async () => {
  const client = createApiClient({
    baseUrl: "http://api.test",
    fetchImpl: async (_url, init) => {
      assert.equal(init?.credentials, "same-origin");
      assert.equal(
        new Headers(init?.headers).get("X-Request-ID"),
        "req-404-abc",
      );
      return jsonResponse(
        404,
        {
          error: {
            code: "not_found",
            message: "resource not found",
            request_id: "req-404-abc",
          },
        },
        { "X-Request-ID": "req-404-abc" },
      );
    },
  });

  await assert.rejects(
    () => client.request("/missing", { requestId: "req-404-abc" }),
    (err) => {
      assert.ok(err instanceof ApiError);
      assert.equal(err.status, 404);
      assert.equal(err.code, "not_found");
      assert.equal(err.message, "resource not found");
      assert.equal(err.requestId, "req-404-abc");
      return true;
    },
  );
});

test("handles HTML and empty error responses safely without leaking raw markup", async () => {
  const htmlClient = createApiClient({
    baseUrl: "http://api.test",
    fetchImpl: async () =>
      new Response("<html><body><h1>502 Secret Stack</h1></body></html>", {
        status: 502,
        headers: {
          "Content-Type": "text/html",
          "X-Request-ID": "req-502-hdr",
        },
      }),
  });

  await assert.rejects(
    () => htmlClient.request("/boom"),
    (err) => {
      assert.ok(err instanceof ApiError);
      assert.equal(err.status, 502);
      assert.equal(err.code, "http_error");
      assert.equal(err.requestId, "req-502-hdr");
      assert.ok(!err.message.includes("Secret Stack"));
      return true;
    },
  );

  const emptyClient = createApiClient({
    baseUrl: "http://api.test",
    fetchImpl: async () => new Response("", { status: 500 }),
  });

  await assert.rejects(
    () => emptyClient.request("/empty"),
    (err) =>
      err instanceof ApiError &&
      err.status === 500 &&
      err.code === "http_error",
  );
});

test("timeout and caller AbortSignal reject with typed ApiError and clean up", async () => {
  const slowClient = createApiClient({
    baseUrl: "http://api.test",
    timeoutMs: 30,
    fetchImpl: (_url, init) =>
      new Promise((_resolve, reject) => {
        init?.signal?.addEventListener(
          "abort",
          () => reject(new DOMException("Aborted", "AbortError")),
          { once: true },
        );
      }),
  });

  await assert.rejects(
    () => slowClient.getHealth(),
    (err) =>
      err instanceof ApiError &&
      err.code === "timeout" &&
      err.isTimeout === true &&
      err.isAborted === false,
  );

  const caller = new AbortController();
  const abortClient = createApiClient({
    baseUrl: "http://api.test",
    timeoutMs: 5_000,
    fetchImpl: (_url, init) =>
      new Promise((_resolve, reject) => {
        init?.signal?.addEventListener(
          "abort",
          () => reject(new DOMException("Aborted", "AbortError")),
          { once: true },
        );
      }),
  });

  const promise = abortClient.getReadiness({ signal: caller.signal });
  caller.abort();

  await assert.rejects(
    () => promise,
    (err) =>
      err instanceof ApiError &&
      err.code === "aborted" &&
      err.isAborted === true &&
      err.isTimeout === false,
  );
});

test("getHealth and getReadiness handle 200 success and 503 not_ready", async () => {
  const client = createApiClient({
    baseUrl: "http://api.test",
    fetchImpl: async (url) => {
      const target = String(url);
      if (target.endsWith("/healthz"))
        return jsonResponse(200, { status: "ok" });
      if (target.endsWith("/readyz")) {
        return jsonResponse(200, { status: "ready" });
      }
      return jsonResponse(404, {});
    },
  });

  assert.deepEqual(await client.getHealth(), { status: "ok" });
  assert.deepEqual(await client.getReadiness(), { status: "ready" });

  const notReadyClient = createApiClient({
    baseUrl: "http://api.test",
    fetchImpl: async () =>
      jsonResponse(
        503,
        { status: "not_ready" },
        { "X-Request-ID": "req-ready-503" },
      ),
  });

  await assert.rejects(
    () => notReadyClient.getReadiness(),
    (err) =>
      err instanceof ApiError &&
      err.status === 503 &&
      err.code === "not_ready" &&
      err.requestId === "req-ready-503",
  );
});

test("rejects invalid JSON on 200 responses and invalid requestId header", async () => {
  const badJsonClient = createApiClient({
    baseUrl: "http://api.test",
    fetchImpl: async () => new Response("not-json", { status: 200 }),
  });

  await assert.rejects(
    () => badJsonClient.getHealth(),
    (err) => err instanceof ApiError && err.code === "invalid_json",
  );

  await assert.rejects(
    () => badJsonClient.getHealth({ requestId: "bad id!" }),
    (err) => err instanceof ApiError && err.code === "invalid_request_id",
  );
});

test("rejects non-relative paths to prevent SSRF or origin override", async () => {
  const client = createApiClient({
    baseUrl: "http://api.test",
    fetchImpl: async () => {
      throw new Error("fetch should not be called");
    },
  });

  await assert.rejects(
    () => client.request("https://evil.example/steal"),
    (err) => err instanceof ApiError && err.code === "invalid_path",
  );
  await assert.rejects(
    () => client.request("//evil.example/steal"),
    (err) => err instanceof ApiError && err.code === "invalid_path",
  );
});
