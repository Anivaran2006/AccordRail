"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { Badge, type BadgeTone } from "@/components/ui";

type ApiConnectivity = "reachable" | "unreachable";
type DatabaseReadiness = "ready" | "not_ready" | "unknown";

interface SystemStatusResponse {
  api: ApiConnectivity;
  database: DatabaseReadiness;
}

const POLL_INTERVAL_MS = 15_000;

function apiTone(api: ApiConnectivity): BadgeTone {
  return api === "reachable" ? "ok" : "err";
}

function databaseTone(database: DatabaseReadiness): BadgeTone {
  if (database === "ready") return "ok";
  if (database === "not_ready") return "err";
  return "neutral";
}

export function SystemStatus() {
  const [status, setStatus] = useState<SystemStatusResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const inFlight = useRef(false);

  const refresh = useCallback(async () => {
    if (inFlight.current) return;
    inFlight.current = true;

    try {
      const response = await fetch("/api/system-status", {
        cache: "no-store",
      });
      if (!response.ok) throw new Error("Status endpoint unavailable");

      const body: unknown = await response.json();
      if (
        typeof body !== "object" ||
        body === null ||
        !("api" in body) ||
        !("database" in body)
      ) {
        throw new Error("Invalid status response");
      }

      const candidate = body as Partial<SystemStatusResponse>;
      if (
        (candidate.api !== "reachable" && candidate.api !== "unreachable") ||
        (candidate.database !== "ready" &&
          candidate.database !== "not_ready" &&
          candidate.database !== "unknown")
      ) {
        throw new Error("Invalid status response");
      }

      setStatus(candidate as SystemStatusResponse);
    } catch {
      setStatus({ api: "unreachable", database: "unknown" });
    } finally {
      inFlight.current = false;
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    const initialRefresh = window.setTimeout(() => {
      void refresh();
    }, 0);
    const interval = window.setInterval(() => {
      void refresh();
    }, POLL_INTERVAL_MS);

    return () => {
      window.clearTimeout(initialRefresh);
      window.clearInterval(interval);
    };
  }, [refresh]);

  if (loading) {
    return (
      <div className="system-status" role="status" aria-live="polite">
        <Badge tone="neutral" dot>
          Checking API
        </Badge>
        <Badge tone="neutral" dot>
          Checking database
        </Badge>
      </div>
    );
  }

  const apiLabel =
    status?.api === "reachable" ? "API reachable" : "API unreachable";
  const databaseLabel =
    status?.database === "ready"
      ? "Database ready"
      : status?.database === "not_ready"
        ? "Database not ready"
        : "Database unknown";

  return (
    <div
      className="system-status"
      role="status"
      aria-live="polite"
      aria-label={`${apiLabel}. ${databaseLabel}.`}
    >
      <Badge tone={status ? apiTone(status.api) : "neutral"} dot>
        {apiLabel}
      </Badge>
      <Badge tone={status ? databaseTone(status.database) : "neutral"} dot>
        {databaseLabel}
      </Badge>
    </div>
  );
}
