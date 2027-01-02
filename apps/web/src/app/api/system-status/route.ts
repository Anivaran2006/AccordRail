export const dynamic = "force-dynamic";

export type ApiConnectivity = "reachable" | "unreachable";
export type DatabaseReadiness = "ready" | "not_ready" | "unknown";

export interface SystemStatusResponse {
  api: ApiConnectivity;
  database: DatabaseReadiness;
}

type FetchImplementation = (
  input: string | URL | Request,
  init?: RequestInit,
) => Promise<Response>;

const REQUEST_TIMEOUT_MS = 2_000;

export function resolveApiBaseUrl(): string {
  const baseUrl =
    process.env.API_BASE_URL ??
    process.env.NEXT_PUBLIC_API_BASE_URL ??
    "http://localhost:8080";
  return baseUrl.replace(/\/+$/, "");
}

async function probe(
  fetchImpl: FetchImplementation,
  url: string,
): Promise<
  { ok: true; status: number; body: unknown } | { ok: false; status?: number }
> {
  const controller = new AbortController();
  let timeout: ReturnType<typeof setTimeout> | undefined;

  const timeoutResult = new Promise<{ ok: false }>((resolve) => {
    timeout = setTimeout(() => {
      controller.abort();
      resolve({ ok: false });
    }, REQUEST_TIMEOUT_MS);
  });

  const operation = (async (): Promise<
    { ok: true; status: number; body: unknown } | { ok: false; status?: number }
  > => {
    try {
      const response = await fetchImpl(url, {
        method: "GET",
        cache: "no-store",
        signal: controller.signal,
        headers: { Accept: "application/json" },
      });

      if (!response.ok) {
        return { ok: false, status: response.status };
      }

      try {
        const body = await response.json();
        return { ok: true, status: response.status, body };
      } catch {
        return { ok: false, status: response.status };
      }
    } catch {
      return { ok: false };
    }
  })();

  try {
    return await Promise.race([operation, timeoutResult]);
  } finally {
    if (timeout !== undefined) {
      clearTimeout(timeout);
    }
  }
}

export async function checkSystemStatus(
  fetchImpl: FetchImplementation = globalThis.fetch,
  baseUrl: string = resolveApiBaseUrl(),
): Promise<SystemStatusResponse> {
  const health = await probe(fetchImpl, `${baseUrl}/healthz`);

  const healthBody =
    health.ok &&
    typeof health.body === "object" &&
    health.body !== null &&
    "status" in health.body
      ? health.body.status
      : undefined;
  const api =
    health.ok && health.status === 200 && healthBody === "ok"
      ? "reachable"
      : "unreachable";

  if (api === "unreachable") {
    return { api, database: "unknown" };
  }

  const readiness = await probe(fetchImpl, `${baseUrl}/readyz`);

  if (readiness.ok && readiness.status === 200) {
    const readinessBody =
      typeof readiness.body === "object" &&
      readiness.body !== null &&
      "status" in readiness.body
        ? readiness.body.status
        : undefined;
    return {
      api,
      database: readinessBody === "ready" ? "ready" : "unknown",
    };
  }

  if (readiness.status === 503) {
    return { api, database: "not_ready" };
  }

  return { api, database: "unknown" };
}

export async function GET(): Promise<Response> {
  const status = await checkSystemStatus();

  return Response.json(status, {
    headers: {
      "Cache-Control": "no-store, no-cache, must-revalidate",
    },
  });
}
