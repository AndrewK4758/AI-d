import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { render } from "ink-testing-library";
import React from "react";
import { EventCoalescer } from "./client/coalescer.js";
import type { HealthResponse, ProxyTrace, ProxyTraceDetail, Session } from "./client/uds-client.js";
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
    { name: "local-gpu", driver: "llamacpp", state: "closed", active_requests: 0, queued_requests: 0 },
    { name: "cloud-fast", driver: "gemini", state: "closed", active_requests: 0, queued_requests: 0 },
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

const sampleTraces: ProxyTrace[] = [
  {
    trace_id: "tr_1",
    caller_tag: "claude-code",
    mode: "proxy",
    ingress_dialect: "anthropic_messages",
    egress_dialect: "openai_chat",
    lane: "local-gpu",
    model_requested: "default-code",
    model_served: "qwen3-coder-30b",
    prefix_hash: "9f3c112233445566",
    kv_prefix_status: "hit",
    status_code: 200,
    input_tokens: 120,
    output_tokens: 45,
    cached_tokens: 100,
    ttft_ms: 182,
    tokens_per_sec: 54.7,
    cost_usd: 0,
    repairs: ["xml_tool_call"],
    redaction_count: 1,
    fallback_hops: 0,
    created_at_ns: 1766353200000000000,
  },
  {
    trace_id: "tr_2",
    caller_tag: "opencode",
    mode: "record",
    ingress_dialect: "openai_chat",
    egress_dialect: "openai_chat",
    lane: "cloud-fast",
    model_requested: "gemini-flash",
    model_served: "gemini-flash",
    prefix_hash: "aabbccddeeff0011",
    kv_prefix_status: "partial",
    status_code: 200,
    input_tokens: 50,
    output_tokens: 20,
    cached_tokens: 0,
    ttft_ms: 310,
    tokens_per_sec: 142.0,
    cost_usd: 0.01,
    repairs: [],
    redaction_count: 0,
    fallback_hops: 1,
    created_at_ns: 1766353205000000000,
  },
];

const sampleDetail: ProxyTraceDetail = {
  trace: sampleTraces[0]!,
  raw_tool_preview: "<tool_call>{'name':'fs.read'}</tool_call>",
  repaired_tool_preview: '{"id":"call_0","name":"fs.read","arguments":{}}',
  request_preview: "{}",
  response_preview: "{}",
};

describe("App Ink TUI shell and Proxy Inspector", () => {
  it("renders daemon health metrics, switches views 1/2/3, navigates traces, and triggers save/replay", async () => {
    const saved: string[] = [];
    const replayed: string[] = [];
    const selected: string[] = [];

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        traces: sampleTraces,
        selectedTraceDetail: sampleDetail,
        socketPath: sampleHealth.control_socket,
        onSelectTrace: (id) => selected.push(id),
        onSaveCassette: (id) => saved.push(id),
        onReplayTrace: (tr) => replayed.push(tr.trace_id),
      }),
    );
    try {
      const frame1 = inst.lastFrame() ?? "";
      assert.match(frame1, /aid v0\.1\.0/);
      assert.match(frame1, /PID 4242 \| DB v1/);
      assert.match(frame1, /Agent Workspace/);
      assert.match(frame1, /ses_abc123/);

      inst.stdin.write("2");
      await new Promise((r) => setTimeout(r, 25));
      const frame2 = inst.lastFrame() ?? "";
      assert.match(frame2, /Live Proxy Inspector/);
      assert.match(frame2, /127\.0\.0\.1:4000/);
      assert.match(frame2, /claude-code/);
      assert.match(frame2, /anth->oai/);
      assert.match(frame2, /xml_tool_call/);
      assert.match(frame2, /RAW:/);
      assert.match(frame2, /REPAIRED:/);

      inst.stdin.write("c");
      inst.stdin.write("r");
      inst.stdin.write("j");
      await new Promise((r) => setTimeout(r, 25));
      assert.deepEqual(saved, ["tr_1"]);
      assert.deepEqual(replayed, ["tr_1"]);
      assert.ok(selected.includes("tr_2"));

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
