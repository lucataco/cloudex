// Pure state-machine, link-revocation, output-clipping and usage helpers
// extracted from sandbox.ts so they can be unit-tested directly without the
// Durable Object runtime.
import type { Sandbox as SandboxRecord, SandboxSize } from "@cloudex/schema";
import type { Proc } from "./compute";

// Exits 0 once the entrypoint is ready in this start of the machine, and 3
// while it holds for a restore (CLOUDEX_HOLD). The start's id is the one the
// entrypoint writes to /run/cloudex-boot (v0.2.2), or the kernel's boot_id
// for an image from before: under Docker, boot_id is the host's and the same
// after every restart (N9). go/internal/node/runtime.go's ReadyCheck is the same.
export const BOOT_CHECK =
  "b=$(cat /run/cloudex-boot 2>/dev/null) || b=$(cat /proc/sys/kernel/random/boot_id); " +
  '[ "$(cat /run/cloudex-ready 2>/dev/null)" = "$b" ] && exit 0; ' +
  '[ "$(cat /run/cloudex-held 2>/dev/null)" = "$b" ] && exit 3; exit 1';

// A save expires 30 days after it was made or last restored; past this, resume
// restores the backup instead of trying the save.
export const SAVE_LIFETIME_MS = 29 * 24 * 3600_000;
export const GUEST_USER = "1000:1000"; // the image's cloudex user
export const AS_GUEST = ["setpriv", "--reuid=1000", "--regid=1000", "--init-groups", "--inh-caps=-all", "--"];
export const guestArgv = (argv: string[], root = false) => (root ? argv : [...AS_GUEST, ...argv]);
export const GUEST_HOME = "/home/cloudex";

export const TMUX_SOCKET = "cloudex-dash";
export const TMUX_SESSION = /^[A-Za-z0-9_-]{1,40}$/;
export const tmuxArgv = (session: string) => [
  "tmux", "-L", TMUX_SOCKET, "-f", "/dev/null", "start-server",
  ";", "set", "-g", "prefix", "None",
  ";", "set", "-g", "status", "off",
  ";", "set", "-g", "mouse", "on",
  ";", "set", "-g", "history-limit", "50000",
  ";", "set", "-g", "default-terminal", "screen-256color",
  ";", "set", "-sg", "escape-time", "10",
  ";", "set", "-g", "set-clipboard", "on",
  ";", "set", "-gw", "aggressive-resize", "on",
  ";", "new-session", "-A", "-s", session,
];

export const OUTPUT_LIMIT = 1 << 20;
export const EXIT_GRACE_MS = 500;
export const SSH_KEY = /^(ssh-ed25519|ecdsa-sha2-nistp(256|384|521)|ssh-rsa) [A-Za-z0-9+/]+={0,3}( [^\n]*)?$/;
export const NO_SUCH_SANDBOX = "no such sandbox";

// Preview links handed out: a version for all of them, which revoking them all
// bumps, and one per port, bumped by revoking that port's link. at is when the
// port's current link was first handed out, null once revoked.
export type Links = { epoch: number; ports: Record<string, { gen: number; at: number | null }> };

export const forkStays = (name: string, where: string) =>
  `a fork of ${name} stays ${where}, where its disk is; to start a copy elsewhere, save it (cloudex save ${name} <save>), then cloudex new --from <save> [--on <node>]`;

export const message = (e: unknown) => (e instanceof Error ? e.message : String(e)).replace(/^\[\d{3}\] /, "");

export function wrongState(r: Pick<SandboxRecord, "id" | "name" | "state">): string {
  const name = r.name ?? r.id;
  if (r.state === "starting" || r.state === "stopping") return `${name} is ${r.state}; try again in a moment`;
  if (r.state === "error") return `${name} didn't start; resume it to try again, or delete it`;
  return `${name} is ${r.state}; resume it first`;
}

export const unsavedStop = (r: Pick<SandboxRecord, "savedAt">, how: string) =>
  r.savedAt
    ? `${how} before it could save; resume starts from its last save or backup`
    : `${how} before its first save; resume starts it over, without its changes`;

export function clip(buf: ArrayBuffer, limit = OUTPUT_LIMIT): string {
  const text = new TextDecoder().decode(buf.byteLength > limit ? buf.slice(0, limit) : buf);
  return buf.byteLength > limit ? `${text}\n[cloudex: output cut at 1 MiB of ${buf.byteLength} bytes]` : text;
}

// Reads a process's stdout and stderr until it exits, then for EXIT_GRACE_MS
// more, keeping the first OUTPUT_LIMIT bytes of each.
export async function readOutput(p: Proc, graceMs = EXIT_GRACE_MS, limit = OUTPUT_LIMIT) {
  let stop!: () => void;
  const stopped = new Promise<void>((resolve) => (stop = resolve));
  const read = async (stream: ReadableStream | null) => {
    const kept: Uint8Array[] = [];
    let size = 0;
    let total = 0;
    if (stream) {
      const reader = stream.getReader();
      void stopped.then(() => reader.cancel().catch(() => {}));
      try {
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          const chunk = value instanceof Uint8Array ? value : new Uint8Array(value as ArrayBuffer);
          total += chunk.byteLength;
          if (size < limit) {
            const part = chunk.subarray(0, limit - size);
            kept.push(part);
            size += part.byteLength;
          }
        }
      } catch {
        // cancelled after the grace period
      }
    }
    const text = new TextDecoder().decode(await new Blob(kept).arrayBuffer());
    return total > limit ? `${text}\n[cloudex: output cut at 1 MiB of ${total} bytes]` : text;
  };
  const output = Promise.all([read(p.stdout), read(p.stderr)]);
  let timer: ReturnType<typeof setTimeout> | null = null;
  try {
    const exitCode = await p.exitCode;
    timer = setTimeout(stop, graceMs);
    const [stdout, stderr] = await output;
    return { exitCode, stdout, stderr };
  } finally {
    if (timer) clearTimeout(timer);
    stop();
  }
}

// Whether a command ended because exec's timeout stopped it: GNU timeout exits
// 124, or 137 when it had to kill.
export const timedOut = (code: number, t0: number, timeoutSec: number, now = Date.now()) =>
  (code === 124 || code === 137) && now - t0 >= timeoutSec * 1000 - 1000;

// Preview link generation salt (undefined until first revocation for backward compatibility).
export function linkGen(links: Links, port: number): string | undefined {
  const gen = links.ports[port]?.gen ?? 0;
  return links.epoch || gen ? `${links.epoch}.${gen}` : undefined;
}

export function grantLink(links: Links, port: number, now = Date.now()): { links: Links; createdAt: number } {
  const ports = { ...links.ports };
  const prev = ports[port] ?? { gen: 0, at: null };
  const createdAt = prev.at ?? now;
  ports[port] = { gen: prev.gen, at: createdAt };
  return { links: { epoch: links.epoch, ports }, createdAt };
}

export function applyRevokeLinks(links: Links, port?: number): { links: Links; revoked: number[]; all: boolean } {
  const ports: Links["ports"] = {};
  for (const [k, v] of Object.entries(links.ports)) ports[k] = { ...v };
  if (port === undefined) {
    const revoked = Object.entries(ports)
      .filter(([, e]) => e.at !== null)
      .map(([p]) => Number(p))
      .sort((a, b) => a - b);
    for (const e of Object.values(ports)) e.at = null;
    return { links: { epoch: links.epoch + 1, ports }, revoked, all: true };
  }
  const prev = ports[port] ?? { gen: 0, at: null };
  ports[port] = { gen: prev.gen + 1, at: null };
  return { links: { epoch: links.epoch, ports }, revoked: [port], all: false };
}

export function activeLinkPorts(links: Links): { port: number; createdAt: number }[] {
  return Object.entries(links.ports)
    .filter(([, e]) => e.at !== null)
    .map(([p, e]) => ({ port: Number(p), createdAt: e.at! }))
    .sort((a, b) => a.port - b.port);
}

// Decides whether a Cloudflare resume should prefer a backup and explains why.
export function resumeBackupReason(args: {
  fromBackup: boolean;
  hasSnapshot: boolean;
  hasFromSave: boolean;
  savedAt: number | null;
  saveTouchedAt?: number;
  now?: number;
}): string | null {
  const now = args.now ?? Date.now();
  const touched = args.saveTouchedAt ?? args.savedAt ?? 0;
  const expired = args.hasSnapshot && now - touched > SAVE_LIFETIME_MS;
  const homeOnlyInBackup = !args.hasSnapshot && !args.hasFromSave && args.savedAt !== null;
  if (args.fromBackup) return "as asked";
  if (expired) return "its save had expired";
  if (homeOnlyInBackup) return "it stopped before it could save";
  return null;
}

export function isSandboxIdle(
  r: Pick<SandboxRecord, "state" | "idleMinutes"> | undefined,
  execs: number,
  lastActivity: number,
  now = Date.now(),
): boolean {
  const idleMs = (r?.idleMinutes ?? 0) * 60_000;
  return r?.state === "running" && idleMs > 0 && execs === 0 && now - lastActivity > idleMs;
}

// Cloudflare Containers list rates (per hour): memory $0.009/GiB-h,
// disk $0.000252/GB-h ($0.00000007/GB-s), active CPU $0.072/vCPU-h.
export const SIZE_SPECS: Record<SandboxSize, { vcpu: number; memGib: number; diskGb: number }> = {
  "standard-1": { vcpu: 0.5, memGib: 4, diskGb: 8 },
  "standard-2": { vcpu: 1, memGib: 6, diskGb: 12 },
  "standard-3": { vcpu: 2, memGib: 8, diskGb: 16 },
  "standard-4": { vcpu: 4, memGib: 12, diskGb: 20 },
};

export function estimateHourlyCostUSD(size: SandboxSize, cpuDuty = 0.2): number {
  const s = SIZE_SPECS[size];
  return s.memGib * 0.009 + s.diskGb * 0.000252 + s.vcpu * 0.072 * cpuDuty;
}
