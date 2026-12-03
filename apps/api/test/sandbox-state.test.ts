import assert from "node:assert/strict";
import test from "node:test";
import {
  SAVE_LIFETIME_MS,
  activeLinkPorts,
  applyRevokeLinks,
  clip,
  estimateHourlyCostUSD,
  grantLink,
  guestArgv,
  isSandboxIdle,
  linkGen,
  message,
  readOutput,
  resumeBackupReason,
  timedOut,
  unsavedStop,
  wrongState,
} from "../src/sandbox-state.ts";

test("preview link state tracks grants, per-port revocation, and full epoch revocation", () => {
  const empty = { epoch: 0, ports: {} };
  assert.equal(linkGen(empty, 3000), undefined);

  const g1 = grantLink(empty, 3000, 1000);
  const g2 = grantLink(g1.links, 8080, 2000);
  assert.deepEqual(activeLinkPorts(g2.links), [
    { port: 3000, createdAt: 1000 },
    { port: 8080, createdAt: 2000 },
  ]);
  // Re-granting keeps the original createdAt.
  assert.equal(grantLink(g2.links, 3000, 5000).createdAt, 1000);

  // Per-port revoke bumps that port's gen and drops it from active links.
  const r1 = applyRevokeLinks(g2.links, 3000);
  assert.deepEqual(r1.revoked, [3000]);
  assert.equal(r1.all, false);
  assert.equal(linkGen(r1.links, 3000), "0.1");
  assert.equal(linkGen(r1.links, 8080), undefined);
  assert.deepEqual(activeLinkPorts(r1.links), [{ port: 8080, createdAt: 2000 }]);

  // Revoke-all bumps epoch and clears all active ports.
  const rAll = applyRevokeLinks(r1.links);
  assert.deepEqual(rAll.revoked, [8080]);
  assert.equal(rAll.all, true);
  assert.equal(linkGen(rAll.links, 8080), "1.0");
  assert.equal(linkGen(rAll.links, 3000), "1.1");
  assert.deepEqual(activeLinkPorts(rAll.links), []);
});

test("resumeBackupReason chooses backup only when asked, expired, or unsaved after a prior save", () => {
  const now = 1_000_000_000_000;
  assert.equal(resumeBackupReason({ fromBackup: true, hasSnapshot: true, hasFromSave: false, savedAt: now, now }), "as asked");
  assert.equal(
    resumeBackupReason({ fromBackup: false, hasSnapshot: true, hasFromSave: false, savedAt: now - SAVE_LIFETIME_MS - 1, now }),
    "its save had expired",
  );
  assert.equal(
    resumeBackupReason({ fromBackup: false, hasSnapshot: true, hasFromSave: false, savedAt: now - 1000, now }),
    null,
  );
  assert.equal(
    resumeBackupReason({ fromBackup: false, hasSnapshot: false, hasFromSave: false, savedAt: now - 1000, now }),
    "it stopped before it could save",
  );
  assert.equal(
    resumeBackupReason({ fromBackup: false, hasSnapshot: false, hasFromSave: true, savedAt: now - 1000, now }),
    null,
  );
});

test("isSandboxIdle checks running state, positive idleMinutes, zero execs, and elapsed time", () => {
  const running = { state: "running" as const, idleMinutes: 30 };
  assert.equal(isSandboxIdle(running, 0, 1000, 1000 + 30 * 60_000 + 1), true);
  assert.equal(isSandboxIdle(running, 1, 1000, 1000 + 60 * 60_000), false);
  assert.equal(isSandboxIdle({ state: "running", idleMinutes: 0 }, 0, 1000, 1000 + 999 * 60_000), false);
  assert.equal(isSandboxIdle({ state: "stopped", idleMinutes: 30 }, 0, 1000, 1000 + 60 * 60_000), false);
});

test("readOutput caps stdout/stderr at limit and cancels lingering background streams after grace", async () => {
  const enc = new TextEncoder();
  const stdout = new ReadableStream({
    start(ctl) {
      ctl.enqueue(enc.encode("abcdef"));
      ctl.enqueue(enc.encode("ghijkl"));
      ctl.close();
    },
  });
  // Background process holds stderr open even after exitCode resolves.
  const stderr = new ReadableStream({
    start(ctl) {
      ctl.enqueue(enc.encode("warn"));
    },
  });
  const res = await readOutput({ stdout, stderr, exitCode: Promise.resolve(0) }, 25, 8);
  assert.equal(res.exitCode, 0);
  assert.match(res.stdout, /^abcdefgh\n\[cloudex: output cut at 1 MiB of 12 bytes\]$/);
  assert.equal(res.stderr, "warn");
});

test("misc sandbox helpers format errors, argv, timeouts, clipping, and costs", () => {
  assert.equal(message(new Error("[409] busy")), "busy");
  assert.match(wrongState({ id: "cx-1", name: "web", state: "starting" }), /web is starting/);
  assert.match(wrongState({ id: "cx-1", name: null, state: "error" }), /cx-1 didn't start/);
  assert.match(unsavedStop({ savedAt: 100 }, "exited"), /last save or backup/);
  assert.match(unsavedStop({ savedAt: null }, "exited"), /before its first save/);

  assert.deepEqual(guestArgv(["id"], true), ["id"]);
  assert.equal(guestArgv(["id"], false)[0], "setpriv");

  assert.equal(timedOut(124, 1000, 10, 11_000), true);
  assert.equal(timedOut(124, 1000, 10, 5_000), false);
  assert.equal(timedOut(1, 1000, 10, 15_000), false);

  const buf = new TextEncoder().encode("0123456789").buffer;
  assert.match(clip(buf, 5), /^01234\n\[cloudex: output cut/);

  // standard-4 at 20% CPU matches PLAN.md §3.2 (~$0.171/h)
  const s4 = estimateHourlyCostUSD("standard-4", 0.2);
  assert.ok(Math.abs(s4 - 0.17064) < 0.001, `got ${s4}`);
});
