import assert from "node:assert/strict";
import test from "node:test";
import { AgentLog } from "../src/agentlog.ts";

test("Claude turn renders prompt, bash command with truncated output, exit code and cost", () => {
  const log = new AgentLog("claude");
  log.push({ type: "prompt", turn: 1, at: 1000, text: "run tests" });
  log.push({
    type: "event",
    turn: 1,
    at: 2000,
    event: {
      type: "assistant",
      message: {
        content: [
          { type: "text", text: "Running the suite." },
          { type: "tool_use", id: "t1", name: "Bash", input: { command: "npm test" } },
          { type: "tool_use", id: "t2", name: "Read", input: { file_path: "src/index.ts" } },
          { type: "tool_use", id: "t3", name: "TodoWrite", input: {} },
        ],
      },
    },
  });
  log.push({
    type: "event",
    turn: 1,
    at: 3000,
    event: {
      type: "user",
      message: {
        content: [
          {
            type: "tool_result",
            tool_use_id: "t1",
            content: "Exit code 1\nline 1\nline 2\nline 3\nline 4\nline 5",
          },
        ],
      },
    },
  });
  log.push({
    type: "event",
    turn: 1,
    at: 4000,
    event: { type: "result", total_cost_usd: 0.123 },
  });
  log.push({ type: "end", turn: 1, at: 6000, exitCode: 0 });

  assert.deepEqual(log.lines, [
    { kind: "prompt", text: "run tests" },
    { kind: "text", text: "Running the suite." },
    { kind: "cmd", text: "npm test" },
    { kind: "tool", text: "Read src/index.ts" },
    { kind: "out", text: "… 2 more lines" },
    { kind: "out", text: "line 3\nline 4\nline 5" },
    { kind: "error", text: "exit 1" },
    { kind: "end", text: "turn 1 done in 5s, $0.12" },
  ]);
});

test("Codex turn unwraps bash -lc wrapper and summarizes file changes and errors", () => {
  const log = new AgentLog("codex");
  log.push({ type: "prompt", turn: 1, at: 0, text: "fix bug" });
  log.push({
    type: "event",
    turn: 1,
    at: 1000,
    event: {
      type: "item.started",
      item: { type: "command_execution", command: "/bin/bash -lc 'echo '\\''hi'\\'''" },
    },
  });
  log.push({
    type: "event",
    turn: 1,
    at: 2000,
    event: {
      type: "item.completed",
      item: { type: "command_execution", aggregated_output: "hi\n", exit_code: 0 },
    },
  });
  log.push({
    type: "event",
    turn: 1,
    at: 3000,
    event: {
      type: "item.completed",
      item: {
        type: "file_change",
        changes: [
          { kind: "update", path: "app.ts" },
          { kind: "add", path: "new.ts" },
        ],
      },
    },
  });
  log.push({ type: "end", turn: 1, at: 3000, interrupted: true });

  assert.deepEqual(log.lines, [
    { kind: "prompt", text: "fix bug" },
    { kind: "cmd", text: "echo 'hi'" },
    { kind: "out", text: "hi" },
    { kind: "tool", text: "Edit app.ts" },
    { kind: "tool", text: "Add new.ts" },
    { kind: "end", text: "turn 1 interrupted in 3s" },
  ]);
});

test("OpenCode turn accumulates step costs and renders shell failures", () => {
  const log = new AgentLog("opencode");
  log.push({ type: "prompt", turn: 1, at: 1000, text: "check" });
  log.push({
    type: "event",
    turn: 1,
    at: 2000,
    event: {
      type: "tool_use",
      part: {
        tool: "bash",
        state: {
          input: { command: "false" },
          output: "boom\n",
          metadata: { metadata: { exit: 2 } },
        },
      },
    },
  });
  log.push({ type: "event", turn: 1, at: 3000, event: { type: "step_finish", part: { cost: 0.01 } } });
  log.push({ type: "event", turn: 1, at: 4000, event: { type: "step_finish", part: { cost: 0.02 } } });
  log.push({ type: "end", turn: 1, at: 5000, exitCode: 0 });

  assert.deepEqual(log.lines, [
    { kind: "prompt", text: "check" },
    { kind: "cmd", text: "false" },
    { kind: "out", text: "boom" },
    { kind: "error", text: "exit 2" },
    { kind: "end", text: "turn 1 done in 4s, $0.03" },
  ]);
});
