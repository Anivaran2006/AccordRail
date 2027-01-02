type ModeBannerProps = {
  mode: "demo" | "live";
  apiOrigin?: string;
  liveError?: string;
};

export function ModeBanner({ mode, apiOrigin, liveError }: ModeBannerProps) {
  const safeOrigin = (() => {
    if (!apiOrigin) return null;

    try {
      const url = new URL(apiOrigin);

      if (url.protocol !== "http:" && url.protocol !== "https:") {
        return null;
      }

      return url.origin;
    } catch {
      return null;
    }
  })();

  if (mode === "demo") {
    return (
      <div className="notice-banner" role="status">
        <strong>Demo Workspace</strong>
        <span>
          You are viewing simulated client-side data. Changes reset on refresh,
          and no live backend is called.
        </span>
      </div>
    );
  }

  if (liveError) {
    return (
      <div className="notice-banner warn" role="alert">
        <strong>Live API Unreachable</strong>
        <span>{liveError} Demo data has not been substituted.</span>
      </div>
    );
  }

  return (
    <div className="notice-banner" role="status">
      <strong>Live API Mode</strong>
      <span>
        Connected to the live API
        {safeOrigin ? ` at ${safeOrigin}` : ""}.
      </span>
    </div>
  );
}
