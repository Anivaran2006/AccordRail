# Operational API

[OpenAPI 3.1](openapi.yaml) · [Handlers](../../internal/platform/httpapi/server.go) · [Tests](../../internal/platform/httpapi/server_test.go)

Use `GET /healthz` to check that HTTP responds. Use `GET /readyz` to decide whether to send traffic. The process can be healthy while its dependency is unavailable. The ping gets a two-second context deadline.

Both probes return `Content-Type: application/json; charset=utf-8` and `X-Content-Type-Options: nosniff`. A supplied `X-Request-ID` of 1–128 ASCII letters, digits, hyphens, underscores, periods or colons is echoed even on a 503. Missing or invalid IDs are ignored without generating replacements. Use these IDs only for diagnostics.

## Planned commercial API

Commercial routes are not implemented. Following [the API architecture](../architecture/system-overview.md#11-api-architecture), future resources should use a version prefix such as `/api/v1`, a consistent error envelope with a stable code and readable message, pagination and filtering for collections, and idempotency keys for retryable writes. Agree on exact fields and retry behavior before adding those operations. Probes retain their unversioned paths and status bodies.

## Keeping the contract current

Update the contract and handler tests with each route change. Check success and failure responses, status codes, headers and examples. From the repository root with Go and openapi-spec-validator installed, run

```sh
go test ./internal/platform/httpapi
python -m openapi_spec_validator docs/api/openapi.yaml
```
