import assert from "node:assert/strict";
import test from "node:test";
import { match } from "../src/match.ts";

test("match extracts decoded params and ignores trailing slashes", () => {
  assert.deepEqual(match("/s/:ref/agents/:id", "/s/my%20box/agents/ag-123/"), { ref: "my box", id: "ag-123" });
  assert.deepEqual(match("/s/:ref", "/s/web"), { ref: "web" });
  assert.equal(match("/s/:ref", "/s/web/terminal"), null);
});

test("match handles trailing wildcard segments", () => {
  assert.deepEqual(match("/s/:ref/:tab/*", "/s/web/terminal"), { ref: "web", tab: "terminal" });
  assert.deepEqual(match("/s/:ref/:tab/*", "/s/web/files/home/cloudex"), { ref: "web", tab: "files" });
  assert.equal(match("/s/:ref/:tab/*", "/s/web"), null);
});
