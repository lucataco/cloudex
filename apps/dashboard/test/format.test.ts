import assert from "node:assert/strict";
import test from "node:test";
import type { Sandbox } from "@cloudex/schema";
import { ago, bytes, canForkSandbox, limitsText, nodeIsolationText, span, until, whereText } from "../src/format.ts";

const baseSandbox = (overrides: Partial<Sandbox> = {}): Sandbox =>
  ({
    id: "cx-abc123",
    name: "web",
    state: "running",
    size: "standard-2",
    idleMinutes: 30,
    createdAt: 1000,
    ...overrides,
  }) as Sandbox;

test("time and byte formatting helpers", () => {
  assert.equal(span(42), "42s");
  assert.equal(span(125), "2m");
  assert.equal(span(3720), "1h 2m");
  assert.equal(span(172800), "2d");

  assert.equal(ago(null, 100_000), "–");
  assert.equal(ago(98_000, 100_000), "just now");
  assert.equal(ago(40_000, 100_000), "1m ago");
  assert.equal(ago(160_000, 100_000), "in 1m");

  assert.equal(until(null, 100_000), "never");
  assert.equal(until(90_000, 100_000), "expired");
  assert.equal(until(160_000, 100_000), "in 1m");

  assert.equal(bytes(null), "–");
  assert.equal(bytes(512), "512 B");
  assert.equal(bytes(1536), "1.5 KB");
  assert.equal(bytes(12 * 1024 * 1024), "12 MB");
});

test("canForkSandbox permits running sandboxes, stopped node sandboxes, and stopped Cloudflare sandboxes with a save", () => {
  assert.equal(canForkSandbox(baseSandbox({ state: "running" })), true);
  assert.equal(canForkSandbox(baseSandbox({ state: "stopped", savedAt: 5000 })), true);
  assert.equal(canForkSandbox(baseSandbox({ state: "stopped", savedAt: null })), false);
  assert.equal(canForkSandbox(baseSandbox({ state: "starting" })), false);
  assert.equal(
    canForkSandbox(
      baseSandbox({
        state: "stopped",
        savedAt: null,
        placement: { provider: "node", node: { id: "nd-1", name: "box", online: true, state: "online", lastSeenAt: 1000 } },
      }),
    ),
    true,
  );
});

test("node placement, limits, and isolation text", () => {
  assert.equal(whereText(baseSandbox()), "Cloudflare");
  assert.equal(
    whereText(
      baseSandbox({
        placement: { provider: "node", node: { id: "nd-1", name: "box", online: false, state: "offline", lastSeenAt: 1000 }, cpus: 1, memoryMb: 6144 },
      }),
    ),
    "box (offline)",
  );
  assert.equal(
    whereText(
      baseSandbox({
        placement: { provider: "node", node: { id: "nd-1", name: "box", online: false, state: "revoked", lastSeenAt: 1000 } },
      }),
    ),
    "box (removed)",
  );
  assert.equal(
    limitsText(baseSandbox({ placement: { provider: "node", cpus: 1, memoryMb: 6144 } })),
    "1 CPU, 6.0 GiB",
  );
  assert.equal(
    limitsText(baseSandbox({ placement: { provider: "node", cpus: 4, memoryMb: 16384 } })),
    "4 CPUs, 16.0 GiB",
  );

  assert.equal(nodeIsolationText({ runtime: "sysbox", isolation: { firewall: "pass", unisolated: false } }), "Sysbox");
  assert.equal(nodeIsolationText({ runtime: "docker", isolation: { firewall: "pass", unisolated: false } }), "plain Docker: trusted code only");
  assert.equal(nodeIsolationText({ runtime: "docker", isolation: { firewall: "fail", unisolated: true } }), "none: testing only");
  assert.equal(nodeIsolationText({ runtime: "docker", isolation: { firewall: "fail", unisolated: false } }), "self-test failing: runs no sandboxes");
});
