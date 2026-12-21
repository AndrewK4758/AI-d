import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { render } from "ink-testing-library";
import React from "react";
import { EventCoalescer } from "./client/coalescer.js";
import type { HealthResponse, Session } from "./client/uds-client.js";
import { App } from "./views/App.js";

const sampleHealth: HealthResponse = {
  status: "ok",
  version: "0.1.0",
  pid: 4242,
  uptime_ms: 120,
  db_schema_version: 1,
  proxy_listen: "127.0.0.1:4000",
  control_socket: "/tmp/aid-test/daemon.sock",
  lanes: [
    { name: "local-gpu", driver: "llamacpp", state: "unconfigured", active_requests: 0, queued_requests: 0 },
    { name: "cloud-fast", driver: "gemini", state: "unconfigured", active_requests: 0, queued_requests: 0 },
  ],
};

const sampleSessions: Session[] = [
  {
    session_id: "ses_abc123",
    parent_id: null,
    title: "Foundation Check",
    agent_name: "coder",
    workspace_root: "/home/ak/projects/aid",
    policy_profile: "default-strict",
    state_json: "{}",
    created_at_ns: 1000,
    updated_at_ns: 1000,
  },
];

describe("App Ink TUI shell", () => {
  it("renders daemon health metrics and switches between views 1/2/3", async () => {
    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        socketPath: sampleHealth.control_socket,
      }),
    );
    try {
      const frame1 = inst.lastFrame() ?? "";
      assert.match(frame1, /aid v0\.1\.0/);
      assert.match(frame1, /PID 4242 \| DB v1/);
      assert.match(frame1, /Agent Workspace/);
      assert.match(frame1, /ses_abc123/);

      inst.stdin.write("2");
      await new Promise((r) => setTimeout(r, 20));
      const frame2 = inst.lastFrame() ?? "";
      assert.match(frame2, /Live Proxy Inspector/);
      assert.match(frame2, /127\.0\.0\.1:4000/);
      assert.match(frame2, /local-gpu \(llamacpp\)/);

      inst.stdin.write("3");
      await new Promise((r) => setTimeout(r, 20));
      const frame3 = inst.lastFrame() ?? "";
      assert.match(frame3, /Eval & Cassette Runner/);
    } finally {
      inst.unmount();
    }
  });
});

describe("EventCoalescer", () => {
  it("batches events into a single 33ms tick and flushes cleanly", () => {
    const batches: number[][] = [];
    let scheduledFn: (() => void) | null = null;
    let scheduledMs = 0;

    const coalescer = new EventCoalescer<number>({
      intervalMs: 33,
      onBatch: (b) => batches.push(b),
      setTimer: (fn, ms) => {
        scheduledFn = fn;
        scheduledMs = ms;
        return 1;
      },
      clearTimer: () => {
        scheduledFn = null;
      },
    });

    coalescer.push(1);
    coalescer.push(2);
    coalescer.push(3);
    assert.equal(scheduledMs, 33);
    assert.equal(batches.length, 0);
    assert.equal(coalescer.pending(), 3);

    assert.ok(scheduledFn);
    (scheduledFn as () => void)();
    assert.deepEqual(batches, [[1, 2, 3]]);
    assert.equal(coalescer.pending(), 0);

    coalescer.push(4);
    coalescer.flush();
    assert.deepEqual(batches, [[1, 2, 3], [4]]);
    coalescer.dispose();
  });
});
