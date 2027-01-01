"use client";

import {
  Activity,
  ArrowLeftRight,
  Bell,
  Building2,
  CheckSquare,
  ChevronDown,
  ChevronRight,
  ChevronsUpDown,
  Code2,
  FileCheck2,
  FileText,
  FlaskConical,
  Landmark,
  LayoutDashboard,
  Menu,
  Moon,
  Scale,
  Search,
  Settings,
  Sun,
  X,
} from "lucide-react";
import Link from "next/link";
import { usePathname, useRouter } from "next/navigation";
import { useEffect, useMemo, useState } from "react";
import { BrandMark, Modal } from "@/components/ui";
import { SystemStatus } from "@/components/SystemStatus";
import { formatDateTimeUTC } from "@/lib/format";
import { useDemoStore } from "@/lib/store";
import { useTheme } from "@/lib/theme";

interface NavItem {
  label: string;
  href: string;
  icon: React.ReactNode;
  badgeKey?: "exceptions" | "evidence" | "failedEvents";
}

const NAV_GROUPS: { label: string; items: NavItem[] }[] = [
  {
    label: "Workspace",
    items: [
      {
        label: "Overview",
        href: "/console",
        icon: <LayoutDashboard size={15} />,
      },
    ],
  },
  {
    label: "Lifecycle",
    items: [
      {
        label: "Agreements",
        href: "/console/agreements",
        icon: <FileText size={15} />,
      },
      {
        label: "Obligations",
        href: "/console/obligations",
        icon: <CheckSquare size={15} />,
      },
      {
        label: "Transactions",
        href: "/console/transactions",
        icon: <ArrowLeftRight size={15} />,
      },
      {
        label: "Execution Events",
        href: "/console/events",
        icon: <Activity size={15} />,
        badgeKey: "failedEvents",
      },
      {
        label: "Evidence",
        href: "/console/evidence",
        icon: <FileCheck2 size={15} />,
        badgeKey: "evidence",
      },
      {
        label: "Reconciliation",
        href: "/console/reconciliation",
        icon: <Scale size={15} />,
        badgeKey: "exceptions",
      },
      {
        label: "Settlement",
        href: "/console/settlement",
        icon: <Landmark size={15} />,
      },
    ],
  },
  {
    label: "Platform",
    items: [
      {
        label: "Counterparties",
        href: "/console/counterparties",
        icon: <Building2 size={15} />,
      },
      {
        label: "Integrations / API",
        href: "/console/integrations",
        icon: <Code2 size={15} />,
      },
      {
        label: "Settings",
        href: "/console/settings",
        icon: <Settings size={15} />,
      },
    ],
  },
];

const SEGMENT_LABELS: Record<string, string> = {
  console: "Overview",
  agreements: "Agreements",
  obligations: "Obligations",
  transactions: "Transactions",
  events: "Execution Events",
  evidence: "Evidence",
  reconciliation: "Reconciliation",
  settlement: "Settlement",
  counterparties: "Counterparties",
  integrations: "Integrations / API",
  settings: "Settings",
};

export function AppShell({ children }: { children: React.ReactNode }) {
  const pathname = usePathname();
  const router = useRouter();
  const { theme, toggleTheme } = useTheme();
  const {
    data,
    activeWorkspaceId,
    setActiveWorkspaceId,
    markNotificationRead,
    markAllNotificationsRead,
    pushToast,
  } = useDemoStore();

  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [searchOpen, setSearchOpen] = useState(false);
  const [searchQuery, setSearchQuery] = useState("");
  const [notifOpen, setNotifOpen] = useState(false);
  const [profileOpen, setProfileOpen] = useState(false);

  const unreadCount = data.notifications.filter((n) => !n.read).length;

  const navCounts = useMemo(() => {
    const exceptions = data.reconciliationCases.filter(
      (c) => c.status === "open" || c.status === "investigating",
    ).length;
    const evidence = data.evidence.filter(
      (e) =>
        e.verificationStatus === "submitted" ||
        e.verificationStatus === "under_review",
    ).length;
    const failedEvents = data.events.filter(
      (e) =>
        e.processingStatus === "failed" || e.processingStatus === "retrying",
    ).length;
    return { exceptions, evidence, failedEvents };
  }, [data.reconciliationCases, data.evidence, data.events]);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setSearchOpen((prev) => !prev);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  const breadcrumbs = useMemo(() => {
    const parts = pathname.split("/").filter(Boolean);
    const items: { label: string; href: string }[] = [];
    let acc = "";
    parts.forEach((part, idx) => {
      acc += `/${part}`;
      const label =
        SEGMENT_LABELS[part] ?? (idx >= 2 ? part.toUpperCase() : part);
      items.push({ label, href: acc });
    });
    return items;
  }, [pathname]);

  const searchResults = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    const hits: { group: string; title: string; meta: string; href: string }[] =
      [];
    const match = (text: string) => !q || text.toLowerCase().includes(q);

    data.agreements.forEach((a) => {
      if (match(`${a.reference} ${a.title}`)) {
        hits.push({
          group: "Agreements",
          title: `${a.reference} — ${a.title}`,
          meta: `v${a.currentVersion} · ${a.status}`,
          href: `/console/agreements/${a.id}`,
        });
      }
    });
    data.transactions.forEach((t) => {
      if (match(`${t.reference} ${t.title}`)) {
        hits.push({
          group: "Transactions",
          title: `${t.reference} — ${t.title}`,
          meta: `${t.currentStage} · ${t.status.replaceAll("_", " ")}`,
          href: `/console/transactions/${t.id}`,
        });
      }
    });
    data.obligations.forEach((o) => {
      if (match(`${o.reference} ${o.title}`)) {
        hits.push({
          group: "Obligations",
          title: `${o.reference} — ${o.title}`,
          meta: o.status.replaceAll("_", " "),
          href: `/console/obligations/${o.id}`,
        });
      }
    });
    data.counterparties.forEach((c) => {
      if (match(`${c.reference} ${c.name}`)) {
        hits.push({
          group: "Counterparties",
          title: `${c.name} (${c.reference})`,
          meta: `${c.type} · ${c.country}`,
          href: `/console/counterparties/${c.id}`,
        });
      }
    });
    return hits.slice(0, 10);
  }, [data, searchQuery]);

  const activeWorkspace =
    data.workspaces.find((w) => w.id === activeWorkspaceId) ??
    data.workspaces[0];

  const isNavActive = (href: string) => {
    if (href === "/console") return pathname === "/console";
    return pathname === href || pathname.startsWith(`${href}/`);
  };

  return (
    <div className="app-shell">
      <div
        className={`sidebar-backdrop${sidebarOpen ? " open" : ""}`}
        onClick={() => setSidebarOpen(false)}
      />

      <aside
        className={`sidebar${sidebarOpen ? " open" : ""}`}
        aria-label="Primary navigation"
      >
        <div className="sidebar-brand">
          <Link href="/" onClick={() => setSidebarOpen(false)}>
            <BrandMark />
          </Link>
          <button
            type="button"
            className="icon-btn mobile-menu-btn"
            style={{ border: "none" }}
            aria-label="Close navigation"
            onClick={() => setSidebarOpen(false)}
          >
            <X size={16} />
          </button>
        </div>

        <div className="sidebar-workspace">
          <label htmlFor="workspace-switcher" className="sr-only">
            Active workspace
          </label>
          <div className="workspace-select-wrap">
            <select
              id="workspace-switcher"
              className="workspace-select"
              value={activeWorkspace.id}
              onChange={(e) => {
                setActiveWorkspaceId(e.target.value);
                const next = data.workspaces.find(
                  (w) => w.id === e.target.value,
                );
                pushToast({
                  title: "Workspace switched (demo)",
                  description: next ? `Viewing ${next.name}.` : undefined,
                  tone: "info",
                });
              }}
            >
              {data.workspaces.map((ws) => (
                <option key={ws.id} value={ws.id}>
                  {ws.name}
                </option>
              ))}
            </select>
            <ChevronsUpDown size={13} className="workspace-chevron" />
          </div>
        </div>

        <nav className="sidebar-nav">
          {NAV_GROUPS.map((group) => (
            <div className="nav-group" key={group.label}>
              <div className="nav-group-label">{group.label}</div>
              {group.items.map((item) => {
                const count = item.badgeKey ? navCounts[item.badgeKey] : 0;
                const active = isNavActive(item.href);
                return (
                  <Link
                    key={item.href}
                    href={item.href}
                    className={`nav-link${active ? " active" : ""}`}
                    onClick={() => setSidebarOpen(false)}
                  >
                    <span className="nav-link-inner">
                      {item.icon}
                      <span>{item.label}</span>
                    </span>
                    {count > 0 && (
                      <span
                        className={`nav-count${
                          item.badgeKey === "exceptions" ||
                          item.badgeKey === "failedEvents"
                            ? " alert"
                            : ""
                        }`}
                      >
                        {count}
                      </span>
                    )}
                  </Link>
                );
              })}
            </div>
          ))}
        </nav>

        <div className="sidebar-footer">
          <div className="demo-callout">
            <strong>
              <FlaskConical size={12} /> Demo Workspace
            </strong>
            Interactive prototype using fictional commercial records. Backend
            workflows are not yet live.
          </div>
          <Link href="/" className="btn btn-sm" style={{ width: "100%" }}>
            Product overview
          </Link>
        </div>
      </aside>

      <div className="app-main">
        <header className="topbar">
          <div className="topbar-left">
            <button
              type="button"
              className="mobile-menu-btn"
              aria-label="Open navigation"
              onClick={() => setSidebarOpen(true)}
            >
              <Menu size={17} />
            </button>
            <nav className="breadcrumbs" aria-label="Breadcrumb">
              {breadcrumbs.map((crumb, idx) => (
                <span
                  key={crumb.href}
                  style={{
                    display: "inline-flex",
                    alignItems: "center",
                    gap: 6,
                  }}
                >
                  {idx > 0 && <ChevronRight size={13} />}
                  {idx === breadcrumbs.length - 1 ? (
                    <span className="crumb-current">{crumb.label}</span>
                  ) : (
                    <Link href={crumb.href}>{crumb.label}</Link>
                  )}
                </span>
              ))}
            </nav>
          </div>

          <div className="topbar-right">
            <SystemStatus />
            <button
              type="button"
              className="search-trigger"
              onClick={() => setSearchOpen(true)}
              aria-label="Open global search"
            >
              <span className="search-trigger-left">
                <Search size={13} />
                <span className="search-text">Search records...</span>
              </span>
              <span className="kbd">⌘K</span>
            </button>

            <span
              className="demo-pill"
              title="All data shown is fictional demo state"
            >
              Demo Mode
            </span>

            <button
              type="button"
              className="icon-btn"
              onClick={toggleTheme}
              aria-label={`Switch to ${theme === "light" ? "dark" : "light"} theme`}
              title={`Switch to ${theme === "light" ? "dark" : "light"} theme`}
            >
              {theme === "light" ? <Moon size={16} /> : <Sun size={16} />}
            </button>

            <div className="popover-anchor">
              <button
                type="button"
                className="icon-btn"
                aria-label="Notifications"
                onClick={() => {
                  setNotifOpen((prev) => !prev);
                  setProfileOpen(false);
                }}
              >
                <Bell size={16} />
                {unreadCount > 0 && <span className="icon-btn-dot" />}
              </button>
              {notifOpen && (
                <div
                  className="popover"
                  role="region"
                  aria-label="Notifications"
                >
                  <div className="card-header" style={{ padding: "10px 14px" }}>
                    <span style={{ fontSize: 12.5, fontWeight: 600 }}>
                      Notifications ({unreadCount} unread)
                    </span>
                    <button
                      type="button"
                      className="btn btn-sm btn-ghost"
                      onClick={markAllNotificationsRead}
                    >
                      Mark all read
                    </button>
                  </div>
                  <div style={{ maxHeight: 320, overflowY: "auto" }}>
                    {data.notifications.map((n) => (
                      <button
                        key={n.id}
                        type="button"
                        className="menu-item"
                        style={{
                          flexDirection: "column",
                          alignItems: "flex-start",
                          gap: 3,
                          borderBottom: "1px solid var(--border)",
                          opacity: n.read ? 0.65 : 1,
                        }}
                        onClick={() => {
                          markNotificationRead(n.id);
                          setNotifOpen(false);
                          router.push(n.href);
                        }}
                      >
                        <span style={{ fontWeight: 600, fontSize: 12.5 }}>
                          {n.title}
                        </span>
                        <span
                          style={{
                            fontSize: 12,
                            color: "var(--text-secondary)",
                          }}
                        >
                          {n.description}
                        </span>
                        <span
                          className="mono"
                          style={{ fontSize: 10.5, color: "var(--text-muted)" }}
                        >
                          {formatDateTimeUTC(n.timestamp)}
                        </span>
                      </button>
                    ))}
                  </div>
                </div>
              )}
            </div>

            <div className="popover-anchor">
              <button
                type="button"
                className="avatar-btn"
                aria-label="User profile menu"
                onClick={() => {
                  setProfileOpen((prev) => !prev);
                  setNotifOpen(false);
                }}
              >
                <span className="avatar-circle">ER</span>
                <span className="avatar-name">Elena Rostova</span>
                <ChevronDown size={13} color="var(--text-muted)" />
              </button>
              {profileOpen && (
                <div className="popover compact">
                  <div
                    style={{
                      padding: "10px 12px",
                      borderBottom: "1px solid var(--border)",
                    }}
                  >
                    <div style={{ fontWeight: 600, fontSize: 12.5 }}>
                      Elena Rostova
                    </div>
                    <div style={{ fontSize: 11.5, color: "var(--text-muted)" }}>
                      elena.rostova@meridian.example
                    </div>
                    <div
                      style={{
                        marginTop: 4,
                        fontSize: 10.5,
                        color: "var(--accent-ink)",
                        fontFamily: "var(--font-mono)",
                      }}
                    >
                      DEMO PERSONA · {activeWorkspace.role}
                    </div>
                  </div>
                  <Link
                    href="/console/settings"
                    className="menu-item"
                    onClick={() => setProfileOpen(false)}
                  >
                    <Settings size={14} /> Workspace settings
                  </Link>
                  <Link
                    href="/console/integrations"
                    className="menu-item"
                    onClick={() => setProfileOpen(false)}
                  >
                    <Code2 size={14} /> API catalog
                  </Link>
                  <Link
                    href="/"
                    className="menu-item"
                    onClick={() => setProfileOpen(false)}
                  >
                    Exit to landing page
                  </Link>
                </div>
              )}
            </div>
          </div>
        </header>

        <main className="page-content">{children}</main>
      </div>

      <Modal
        open={searchOpen}
        title="Search workspace"
        subtitle="Jump across agreements, transactions, obligations, and counterparties (demo data)."
        onClose={() => setSearchOpen(false)}
      >
        <div className="input-with-icon" style={{ width: "100%" }}>
          <Search size={14} />
          <input
            autoFocus
            type="search"
            className="input"
            style={{ width: "100%" }}
            placeholder="Search by reference, title, or organization..."
            value={searchQuery}
            onChange={(e) => setSearchQuery(e.target.value)}
          />
        </div>
        <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
          {searchResults.length === 0 ? (
            <p
              style={{
                fontSize: 13,
                color: "var(--text-muted)",
                padding: "12px 0",
              }}
            >
              No matching records found.
            </p>
          ) : (
            searchResults.map((hit) => (
              <button
                key={`${hit.group}-${hit.href}`}
                type="button"
                className="menu-item"
                style={{
                  border: "1px solid var(--border)",
                  borderRadius: "var(--radius-md)",
                  justifyContent: "space-between",
                }}
                onClick={() => {
                  setSearchOpen(false);
                  setSearchQuery("");
                  router.push(hit.href);
                }}
              >
                <span style={{ minWidth: 0 }}>
                  <span
                    style={{ display: "block", fontWeight: 500, fontSize: 13 }}
                  >
                    {hit.title}
                  </span>
                  <span style={{ fontSize: 11.5, color: "var(--text-muted)" }}>
                    {hit.group} · {hit.meta}
                  </span>
                </span>
                <ChevronRight size={14} color="var(--text-muted)" />
              </button>
            ))
          )}
        </div>
      </Modal>
    </div>
  );
}
