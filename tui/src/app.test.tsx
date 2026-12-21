import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { render } from "ink-testing-library";
import React from "react";
import { EventCoalescer } from "./client/coalescer.js";
import type {
  ApprovalRequest,
  EvalRunDetail,
  HealthResponse,
  ProxyModelInfo,
  ProxyTrace,
  ProxyTraceDetail,
  Session,
} from "./client/uds-client.js";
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

const sampleModels: ProxyModelInfo[] = [
  { id: "auto", loaded: true, contextWindow: 163840, tools: true },
  { id: "5080", loaded: false, contextWindow: 131072, vision: true },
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
  it("renders daemon health metrics, switches views via Tab/Esc+1/2/3, navigates traces, and triggers save/replay", async () => {
    const saved: string[] = [];
    const replayed: string[] = [];
    const selected: string[] = [];

    const runCalls: Array<[string, string]> = [];
    const evalDetail: EvalRunDetail = {
      eval_run_id: "eval_99",
      suite_name: "tool-repair-v1",
      mode: "replay",
      models: ["local-gpu/qwen3", "cloud-fast/gemini"],
      created_at_ns: 1000,
      summary_rows: [
        {
          model: "local-gpu/qwen3",
          mode: "live",
          passed: 3,
          total: 4,
          tool_accuracy: 0.75,
          schema_validity: 1.0,
          p50_ttft_ms: 195,
          avg_tok_per_sec: 53.4,
          total_cost_usd: 0,
        },
        {
          model: "cloud-fast/gemini",
          mode: "live",
          passed: 4,
          total: 4,
          tool_accuracy: 1.0,
          schema_validity: 1.0,
          p50_ttft_ms: 310,
          avg_tok_per_sec: 142.0,
          total_cost_usd: 0.04,
        },
      ],
      results: [
        {
          cassette_sha256: "abc",
          cassette_name: "xml-tool-repair.jsonl",
          model: "local-gpu/qwen3",
          passed: false,
          scores: [{ type: "tool_call_match", passed: false, score: 0, reason: "arg mismatch" }],
          diff: "tool_call_match: arg mismatch",
        },
      ],
    };

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        traces: sampleTraces,
        selectedTraceDetail: sampleDetail,
        activeEvalDetail: evalDetail,
        socketPath: sampleHealth.control_socket,
        onSelectTrace: (id) => selected.push(id),
        onSaveCassette: (id) => saved.push(id),
        onReplayTrace: (tr) => replayed.push(tr.trace_id),
        onRunEval: (s, m) => runCalls.push([s, m]),
      }),
    );
    try {
      const frame1 = inst.lastFrame() ?? "";
      assert.match(frame1, /aid v0\.1\.0/);
      assert.match(frame1, /PID 4242 \| DB v1/);
      assert.match(frame1, /Agent Workspace/);
      assert.match(frame1, /ses_abc123/);
      assert.match(frame1, /http:\/\/127\.0\.0\.1:4000/);

      // Switch to Proxy via Tab directly from Agent tab.
      inst.stdin.write("\t");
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

      // Jump to Eval via 3 (Proxy tab is nav mode).
      inst.stdin.write("3");
      await new Promise((r) => setTimeout(r, 20));
      const frame3 = inst.lastFrame() ?? "";
      assert.match(frame3, /Eval & Cassette Runner/);
      assert.match(frame3, /local-gpu\/qwen3/);
      assert.match(frame3, /cloud-fast\/gemini/);

      inst.stdin.write("f");
      await new Promise((r) => setTimeout(r, 20));
      const filtered = inst.lastFrame() ?? "";
      assert.match(filtered, /FILTER: FAILING/);
      assert.doesNotMatch(filtered, /cloud-fast\/gemini/);

      inst.stdin.write("\r");
      inst.stdin.write("R");
      await new Promise((r) => setTimeout(r, 20));
      assert.match(inst.lastFrame() ?? "", /arg mismatch/);
      assert.deepEqual(runCalls, [["tool-repair-v1", "replay"]]);

      // Jump back to Agent, blur with Esc, and verify direct 2 key works in nav mode.
      inst.stdin.write("1");
      await new Promise((r) => setTimeout(r, 20));
      inst.stdin.write("\x1b");
      await new Promise((r) => setTimeout(r, 20));
      assert.match(inst.lastFrame() ?? "", /Nav mode/);
      inst.stdin.write("2");
      await new Promise((r) => setTimeout(r, 20));
      assert.match(inst.lastFrame() ?? "", /Live Proxy Inspector/);
    } finally {
      inst.unmount();
    }
  });

  it("supports always-ready composer typing, slash autocomplete, model picker, thinking toggle, and HITL approvals", async () => {
    const submitted: string[] = [];
    const decisions: Array<[string, string]> = [];
    const pickedModels: string[] = [];
    const approval: ApprovalRequest = {
      approval_id: "apr_42",
      session_id: "ses_abc123",
      tool_name: "fs_edit",
      capability_tier: "workspace_write",
      args_summary: '{"path":"main.go"}',
      diff_preview: "--- a/main.go\n+++ b/main.go\n- old\n+ new",
      sandbox_profile: "bwrap:strict:no-net",
      status: "pending",
      created_at_ns: 1000,
    };

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        activeThinking: "checking imports first",
        activeText: "Ready to edit.",
        activeStatus: "waiting_approval",
        pendingApproval: approval,
        budgetSummary: "cost: $0.42 (day $1.10)",
        compactedCount: 2,
        socketPath: sampleHealth.control_socket,
        onSubmitPrompt: (p) => submitted.push(p),
        onSelectModel: (m) => pickedModels.push(m),
        onDecideApproval: (id, d) => decisions.push([id, d]),
      }),
    );
    try {
      const f0 = inst.lastFrame() ?? "";
      assert.match(f0, /compacted: 2/);
      assert.match(f0, /cost: \$0\.42/);
      assert.match(f0, /\[▸\] Thinking/);
      assert.doesNotMatch(f0, /checking imports first/);
      assert.match(f0, /APPROVAL REQUIRED \[workspace_write\]/);
      assert.match(f0, /bwrap:strict:no-net/);
      assert.match(f0, /Tool: fs_edit/);
      assert.match(f0, /\+ new/);

      // Ctrl+T toggles thinking block.
      inst.stdin.write("\x14");
      await new Promise((r) => setTimeout(r, 20));
      assert.match(inst.lastFrame() ?? "", /checking imports first/);

      // HITL decisions work immediately while approval card is shown.
      inst.stdin.write("a");
      inst.stdin.write("s");
      inst.stdin.write("d");
      await new Promise((r) => setTimeout(r, 20));
      assert.deepEqual(decisions, [
        ["apr_42", "approve_once"],
        ["apr_42", "approve_session"],
        ["apr_42", "deny"],
      ]);
    } finally {
      inst.unmount();
    }

    // Separate render without approval to verify always-ready direct typing, slash autocomplete, and Ctrl+M.
    const inst2 = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        socketPath: sampleHealth.control_socket,
        onSubmitPrompt: (p) => submitted.push(p),
        onSelectModel: (m) => pickedModels.push(m),
      }),
    );
    try {
      // Type directly without pressing 'p' first — "2" and "q" must not switch tabs or quit.
      inst2.stdin.write("hello 2q");
      await new Promise((r) => setTimeout(r, 20));
      assert.match(inst2.lastFrame() ?? "", /❯ hello 2q▏/);
      inst2.stdin.write("\r");
      await new Promise((r) => setTimeout(r, 25));
      assert.deepEqual(submitted, ["hello 2q"]);
      assert.match(inst2.lastFrame() ?? "", /Agent Workspace/);

      // Slash autocomplete for /mo -> Tab -> /model .
      inst2.stdin.write("/mo");
      await new Promise((r) => setTimeout(r, 20));
      assert.match(inst2.lastFrame() ?? "", /\/model/);
      inst2.stdin.write("\t");
      await new Promise((r) => setTimeout(r, 20));
      assert.match(inst2.lastFrame() ?? "", /❯ \/model ▏/);
      inst2.stdin.write("\x15"); // Ctrl+U clears line
      await new Promise((r) => setTimeout(r, 20));

      // Open Model Picker via /models slash command and select "5080".
      inst2.stdin.write("/models");
      await new Promise((r) => setTimeout(r, 20));
      inst2.stdin.write("\r");
      await new Promise((r) => setTimeout(r, 25));
      assert.match(inst2.lastFrame() ?? "", /Select Model/);
      assert.match(inst2.lastFrame() ?? "", /160K/);
      inst2.stdin.write("j");
      inst2.stdin.write("j");
      await new Promise((r) => setTimeout(r, 20));
      inst2.stdin.write("\r");
      await new Promise((r) => setTimeout(r, 25));
      assert.deepEqual(pickedModels, ["5080"]);
    } finally {
      inst2.unmount();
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
