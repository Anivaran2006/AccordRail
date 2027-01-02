export type ApiMode = "demo" | "live";

export type FetchImplementation = (
  input: string | URL | Request,
  init?: RequestInit,
) => Promise<Response>;

export interface HealthResponse {
  status: "ok";
}

export interface ReadinessResponse {
  status: "ready";
}

export interface ApiErrorEnvelope {
  error: {
    code: string;
    message: string;
    request_id?: string;
  };
}

export interface ApiErrorOptions {
  status: number;
  code: string;
  message: string;
  requestId?: string;
  isTimeout?: boolean;
  isAborted?: boolean;
}

export interface ResolveApiBaseUrlOptions {
  currentHostname?: string;
  fallbackToLocalhost?: boolean;
}

export interface ApiClientOptions {
  baseUrl?: string;
  timeoutMs?: number;
  fetchImpl?: FetchImplementation;
  currentHostname?: string;
}

export interface ApiRequestInit extends Omit<RequestInit, "credentials"> {
  timeoutMs?: number;
  requestId?: string;
}

const DEFAULT_TIMEOUT_MS = 5_000;
const LOCALHOST_API_URL = "http://localhost:8080";
const REQUEST_ID_MAX_LENGTH = 128;

/**
 * Matches the backend `isValidRequestID` rule in `internal/platform/httpapi/server.go`.
 */
export function isValidRequestId(id: string): boolean {
  if (id.length === 0 || id.length > REQUEST_ID_MAX_LENGTH) {
    return false;
  }
  for (let i = 0; i < id.length; i++) {
    const c = id.charCodeAt(i);
    const isAlphaNum =
      (c >= 48 && c <= 57) || (c >= 65 && c <= 90) || (c >= 97 && c <= 122);
    if (!isAlphaNum && c !== 45 && c !== 95 && c !== 46 && c !== 58) {
      return false;
    }
  }
  return true;
}

/**
 * Structured error matching the backend PR #97 JSON envelope:
 * `{"error": {"code": string, "message": string, "request_id"?: string}}`.
 */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly requestId?: string;
  readonly isTimeout: boolean;
  readonly isAborted: boolean;

  constructor(options: ApiErrorOptions) {
    super(options.message);
    this.name = "ApiError";
    this.status = options.status;
    this.code = options.code;
    this.requestId = options.requestId;
    this.isTimeout = options.isTimeout ?? false;
    this.isAborted = options.isAborted ?? false;
    Object.setPrototypeOf(this, ApiError.prototype);
  }
}

function isLocalHostname(hostname: string): boolean {
  const normalized = hostname.trim().toLowerCase();
  return (
    normalized === "localhost" ||
    normalized === "127.0.0.1" ||
    normalized === "::1" ||
    normalized === "[::1]"
  );
}

/**
 * Distinguishes explicit Live API mode (when `NEXT_PUBLIC_API_BASE_URL` is configured)
 * from Demo mode so UI views never silently swap live failures for mock fixtures.
 */
export function getApiMode(
  env: Record<string, string | undefined> = process.env,
): ApiMode {
  const configured = env.NEXT_PUBLIC_API_BASE_URL?.trim();
  return configured ? "live" : "demo";
}

export function isLiveApiMode(
  env: Record<string, string | undefined> = process.env,
): boolean {
  return getApiMode(env) === "live";
}

/**
 * Validates and normalizes the API origin (`http:` or `https:` origin only).
 * Rejects embedded credentials, non-HTTP(S) schemes, paths, queries, and hashes.
 * Refuses falling back to `http://localhost:8080` on non-localhost browser origins.
 */
export function resolveApiBaseUrl(
  rawBaseUrl: string | undefined = process.env.NEXT_PUBLIC_API_BASE_URL,
  options: ResolveApiBaseUrlOptions = {},
): string {
  const trimmed = rawBaseUrl?.trim() ?? "";

  if (!trimmed) {
    const hostname =
      options.currentHostname ??
      (typeof window !== "undefined" ? window.location.hostname : undefined);

    if (hostname !== undefined && !isLocalHostname(hostname)) {
      throw new ApiError({
        status: 0,
        code: "invalid_base_url",
        message:
          "NEXT_PUBLIC_API_BASE_URL is required when running on a non-localhost origin",
      });
    }

    if (options.fallbackToLocalhost === false) {
      throw new ApiError({
        status: 0,
        code: "invalid_base_url",
        message: "API base URL is not configured",
      });
    }

    return LOCALHOST_API_URL;
  }

  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    throw new ApiError({
      status: 0,
      code: "invalid_base_url",
      message: "API base URL must be a valid http or https origin",
    });
  }

  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
    throw new ApiError({
      status: 0,
      code: "invalid_base_url",
      message: "API base URL must use http or https",
    });
  }

  if (parsed.username !== "" || parsed.password !== "") {
    throw new ApiError({
      status: 0,
      code: "invalid_base_url",
      message: "API base URL must not contain credentials",
    });
  }

  if (parsed.search !== "" || parsed.hash !== "" || parsed.pathname !== "/") {
    throw new ApiError({
      status: 0,
      code: "invalid_base_url",
      message: "API base URL must be an origin without path, query, or hash",
    });
  }

  return parsed.origin;
}

function getHeaderRequestId(response: Response): string | undefined {
  const raw = response.headers?.get("x-request-id");
  return raw && isValidRequestId(raw) ? raw : undefined;
}

function isErrorEnvelope(value: unknown): value is ApiErrorEnvelope {
  if (typeof value !== "object" || value === null || !("error" in value)) {
    return false;
  }
  const inner = (value as { error?: unknown }).error;
  if (typeof inner !== "object" || inner === null) {
    return false;
  }
  const candidate = inner as Record<string, unknown>;
  return (
    typeof candidate.code === "string" &&
    candidate.code.length > 0 &&
    typeof candidate.message === "string" &&
    candidate.message.length > 0 &&
    (candidate.request_id === undefined ||
      typeof candidate.request_id === "string")
  );
}

function fallbackErrorMessage(status: number): string {
  if (status === 400) return "The request was invalid";
  if (status === 401) return "Authentication is required";
  if (status === 403) return "You do not have permission for this action";
  if (status === 404) return "The requested resource was not found";
  if (status === 405) return "The request method is not allowed";
  if (status === 429) return "Too many requests; please try again later";
  if (status === 503) return "The API service is temporarily unavailable";
  if (status >= 500) return "The API service encountered an internal error";
  return `API request failed with status ${status}`;
}

/**
 * Safely parses a non-2xx HTTP response into an `ApiError` without leaking raw HTML
 * or throwing uncaught `SyntaxError` on empty or malformed bodies.
 */
export async function parseApiErrorResponse(
  response: Response,
  fallback?: { code?: string; message?: string },
): Promise<ApiError> {
  const headerRequestId = getHeaderRequestId(response);
  let text = "";
  try {
    text = await response.text();
  } catch {
    return new ApiError({
      status: response.status,
      code: fallback?.code ?? "http_error",
      message: fallback?.message ?? fallbackErrorMessage(response.status),
      requestId: headerRequestId,
    });
  }

  if (text.trim().length > 0) {
    try {
      const parsed: unknown = JSON.parse(text);
      if (isErrorEnvelope(parsed)) {
        const envelopeReqId = parsed.error.request_id;
        const requestId =
          envelopeReqId && isValidRequestId(envelopeReqId)
            ? envelopeReqId
            : headerRequestId;
        return new ApiError({
          status: response.status,
          code: parsed.error.code,
          message: parsed.error.message,
          requestId,
        });
      }
      if (
        typeof parsed === "object" &&
        parsed !== null &&
        "status" in parsed &&
        parsed.status === "not_ready" &&
        response.status === 503
      ) {
        return new ApiError({
          status: 503,
          code: "not_ready",
          message: "API dependencies are not ready",
          requestId: headerRequestId,
        });
      }
    } catch {
      // Non-JSON or HTML error body: intentionally fall through to safe fallback text.
    }
  }

  return new ApiError({
    status: response.status,
    code: fallback?.code ?? "http_error",
    message: fallback?.message ?? fallbackErrorMessage(response.status),
    requestId: headerRequestId,
  });
}

function normalizeRelativePath(path: string): string {
  if (!path.startsWith("/") || path.startsWith("//")) {
    throw new ApiError({
      status: 0,
      code: "invalid_path",
      message: "API request path must be a single-slash relative path",
    });
  }
  return path;
}

export interface ApiClient {
  readonly baseUrl: string;
  request<T>(path: string, init?: ApiRequestInit): Promise<T>;
  getHealth(
    init?: Omit<ApiRequestInit, "method" | "body">,
  ): Promise<HealthResponse>;
  getReadiness(
    init?: Omit<ApiRequestInit, "method" | "body">,
  ): Promise<ReadinessResponse>;
}

/**
 * Creates a typed HTTP client with strict origin validation, bounded timeouts,
 * caller `AbortSignal` support, and canonical PR #97 error envelope parsing.
 */
export function createApiClient(options: ApiClientOptions = {}): ApiClient {
  const baseUrl = resolveApiBaseUrl(options.baseUrl, {
    currentHostname: options.currentHostname,
  });
  const defaultTimeoutMs = options.timeoutMs ?? DEFAULT_TIMEOUT_MS;
  const fetchImpl: FetchImplementation = options.fetchImpl ?? globalThis.fetch;

  if (!Number.isFinite(defaultTimeoutMs) || defaultTimeoutMs <= 0) {
    throw new ApiError({
      status: 0,
      code: "invalid_timeout",
      message: "API client timeoutMs must be a positive finite number",
    });
  }

  async function request<T>(
    path: string,
    init: ApiRequestInit = {},
  ): Promise<T> {
    const safePath = normalizeRelativePath(path);
    const {
      timeoutMs = defaultTimeoutMs,
      requestId,
      signal,
      headers,
      ...rest
    } = init;

    if (!Number.isFinite(timeoutMs) || timeoutMs <= 0) {
      throw new ApiError({
        status: 0,
        code: "invalid_timeout",
        message: "API request timeoutMs must be a positive finite number",
      });
    }

    const requestHeaders = new Headers(headers);
    if (!requestHeaders.has("Accept")) {
      requestHeaders.set("Accept", "application/json");
    }
    if (requestId !== undefined) {
      if (!isValidRequestId(requestId)) {
        throw new ApiError({
          status: 0,
          code: "invalid_request_id",
          message: "X-Request-ID contains unsupported characters or length",
        });
      }
      requestHeaders.set("X-Request-ID", requestId);
    }

    if (signal?.aborted) {
      throw new ApiError({
        status: 0,
        code: "aborted",
        message: "API request was aborted",
        isAborted: true,
        requestId,
      });
    }

    const controller = new AbortController();
    let timedOut = false;
    let abortedByCaller = false;

    const onCallerAbort = () => {
      abortedByCaller = true;
      controller.abort(signal?.reason);
    };
    signal?.addEventListener("abort", onCallerAbort, { once: true });

    const timer = setTimeout(() => {
      timedOut = true;
      controller.abort(new DOMException("Request timed out", "TimeoutError"));
    }, timeoutMs);

    try {
      const response = await fetchImpl(`${baseUrl}${safePath}`, {
        ...rest,
        headers: requestHeaders,
        credentials: "same-origin",
        signal: controller.signal,
      });

      if (!response.ok) {
        throw await parseApiErrorResponse(response);
      }

      const headerRequestId = getHeaderRequestId(response) ?? requestId;
      let rawText = "";
      try {
        rawText = await response.text();
      } catch (err) {
        if (timedOut) {
          throw new ApiError({
            status: 0,
            code: "timeout",
            message: `API request timed out after ${timeoutMs}ms`,
            isTimeout: true,
            requestId: headerRequestId,
          });
        }
        if (abortedByCaller) {
          throw new ApiError({
            status: 0,
            code: "aborted",
            message: "API request was aborted",
            isAborted: true,
            requestId: headerRequestId,
          });
        }
        throw new ApiError({
          status: response.status,
          code: "network_error",
          message:
            err instanceof Error && err.message
              ? "Failed to read API response"
              : "Failed to read API response",
          requestId: headerRequestId,
        });
      }

      if (rawText.trim().length === 0) {
        throw new ApiError({
          status: response.status,
          code: "invalid_json",
          message: "API returned an empty response body",
          requestId: headerRequestId,
        });
      }

      try {
        return JSON.parse(rawText) as T;
      } catch {
        throw new ApiError({
          status: response.status,
          code: "invalid_json",
          message: "API returned invalid JSON",
          requestId: headerRequestId,
        });
      }
    } catch (error) {
      if (error instanceof ApiError) {
        throw error;
      }
      if (timedOut) {
        throw new ApiError({
          status: 0,
          code: "timeout",
          message: `API request timed out after ${timeoutMs}ms`,
          isTimeout: true,
          requestId,
        });
      }
      if (abortedByCaller) {
        throw new ApiError({
          status: 0,
          code: "aborted",
          message: "API request was aborted",
          isAborted: true,
          requestId,
        });
      }
      throw new ApiError({
        status: 0,
        code: "network_error",
        message: "Unable to reach the API service",
        requestId,
      });
    } finally {
      clearTimeout(timer);
      signal?.removeEventListener("abort", onCallerAbort);
    }
  }

  async function getHealth(
    init: Omit<ApiRequestInit, "method" | "body"> = {},
  ): Promise<HealthResponse> {
    const body = await request<unknown>("/healthz", {
      ...init,
      method: "GET",
      cache: init.cache ?? "no-store",
    });
    if (
      typeof body !== "object" ||
      body === null ||
      !("status" in body) ||
      body.status !== "ok"
    ) {
      throw new ApiError({
        status: 200,
        code: "invalid_response",
        message: "Health endpoint returned an unexpected payload",
        requestId: init.requestId,
      });
    }
    return { status: "ok" };
  }

  async function getReadiness(
    init: Omit<ApiRequestInit, "method" | "body"> = {},
  ): Promise<ReadinessResponse> {
    const body = await request<unknown>("/readyz", {
      ...init,
      method: "GET",
      cache: init.cache ?? "no-store",
    });
    if (
      typeof body !== "object" ||
      body === null ||
      !("status" in body) ||
      body.status !== "ready"
    ) {
      throw new ApiError({
        status: 200,
        code: "invalid_response",
        message: "Readiness endpoint returned an unexpected payload",
        requestId: init.requestId,
      });
    }
    return { status: "ready" };
  }

  return { baseUrl, request, getHealth, getReadiness };
}
