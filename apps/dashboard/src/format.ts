// Pure formatting and sandbox display helpers shared across dashboard pages.
import type { Sandbox } from "@cloudex/schema";

export function ago(ms: number | null | undefined, now = Date.now()) {
  if (!ms) return "–";
  const s = Math.round((now - ms) / 1000);
  if (s < 0) return "in " + span(-s);
  if (s < 5) return "just now";
  return span(s) + " ago";
}

export function until(ms: number | null | undefined, now = Date.now()) {
  if (!ms) return "never";
  const s = Math.round((ms - now) / 1000);
  return s <= 0 ? "expired" : "in " + span(s);
}

export function span(s: number) {
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`;
  return `${Math.floor(s / 86400)}d`;
}

export function bytes(n: number | null | undefined) {
  if (n === null || n === undefined) return "–";
  if (n < 1024) return `${n} B`;
  const u = ["KB", "MB", "GB", "TB"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v < 10 ? v.toFixed(1) : Math.round(v)} ${u[i]}`;
}

export const when = (ms: number | null | undefined) => (ms ? new Date(ms).toLocaleString() : "–");

export const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));

export const onNode = (s: Sandbox) => s.placement?.provider === "node";

export function canForkSandbox(box: Pick<Sandbox, "state" | "placement" | "savedAt">): boolean {
  const node = box.placement?.provider === "node";
  return box.state === "running" || ((box.state === "stopped" || box.state === "error") && (node || Boolean(box.savedAt)));
}

// Where a sandbox runs (v0.2.2): Cloudflare, or a node by name, with whether
// it's offline or was removed. A node's name and everything about it come
// from outside the deployment's code, so all of it is shown as text only.
export function whereText(s: Sandbox): string {
  const n = s.placement?.provider === "node" ? s.placement.node : undefined;
  if (s.placement?.provider !== "node") return "Cloudflare";
  if (!n) return "a node";
  if (n.state === null || n.state === "revoked") return `${n.name} (removed)`;
  return n.online ? n.name : `${n.name} (offline)`;
}

export const ISOLATION_TEXT: Record<string, string> = {
  vm: "VM (Cloudflare)",
  sysbox: "Sysbox",
  docker: "plain Docker: trusted code only",
  none: "none: testing only",
};

// What a node's machines run under, from its own report.
export function nodeIsolationText(n: { runtime: string | null; isolation: { firewall: string; unisolated: boolean } | null }): string {
  if (!n.isolation) return "–";
  if (n.isolation.unisolated) return ISOLATION_TEXT.none!;
  if (n.isolation.firewall === "fail") return "self-test failing: runs no sandboxes";
  if (n.isolation.firewall === "unchecked") return "self-test not run yet";
  return n.runtime === "sysbox" ? ISOLATION_TEXT.sysbox! : ISOLATION_TEXT.docker!;
}

export function limitsText(s: Sandbox): string {
  const p = s.placement;
  if (!p || p.cpus === undefined || p.memoryMb === undefined) return "–";
  return `${p.cpus} CPU${p.cpus === 1 ? "" : "s"}, ${(p.memoryMb / 1024).toFixed(1)} GiB`;
}
