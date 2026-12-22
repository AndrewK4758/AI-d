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
import { layoutColumns, truncatePathStart } from "./views/columns.js";
import { renderActivityChartPNG, renderAidBrandPNG } from "./views/homeGraphics.js";
import {
  KITTY_DIACRITICS,
  buildKittyDeleteSequence,
  buildKittyUploadSequence,
  buildPlaceholderRows,
  detectKittyGraphics,
  encodeRGBAtoPNG,
} from "./views/kittyGraphics.js";
import { filterAndRank } from "./views/listFilter.js";
import { getTheme } from "./views/theme.js";
import { formatAge, formatAgo, formatLocalAt, formatRunning, formatTook } from "./views/times.js";

const nowMs = new Date(2026, 11, 22, 10, 30, 0).getTime(); // 22 Dec 2026 10:30 local
const nowNs = nowMs * 1_000_000;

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
    session_id: "ses_idle",
    parent_id: null,
    title: "Cleanup old docs",
    agent_name: "coder",
    workspace_root: "/home/ak/projects/aid",
    policy_profile: "default-strict",
    state_json: "{}",
    created_at_ns: nowNs - 3600_000_000_000,
    updated_at_ns: nowNs - 300_000_000_000,
    status: "idle",
    active_model: "auto",
  },
  {
    session_id: "ses_run",
    parent_id: null,
    title: "RefactorRouterPage",
    agent_name: "coder",
    workspace_root: "/tmp/very/deep/nested/folder/workspace/alpha",
    policy_profile: "auto-edit",
    state_json: "{}",
    created_at_ns: nowNs - 120_000_000_000,
    updated_at_ns: nowNs - 15_000_000_000,
    status: "running",
    active_run_id: "run_1",
    active_model: "local-gpu/auto",
    active_started_at_ns: nowNs - 14_000_000_000,
  },
  {
    session_id: "ses_apr",
    parent_id: null,
    title: "Edit main config",
    agent_name: "coder",
    workspace_root: "/home/ak/projects/aid",
    policy_profile: "default-strict",
    state_json: "{}",
    created_at_ns: nowNs - 60_000_000_000,
    updated_at_ns: nowNs - 5_000_000_000,
    status: "waiting_approval",
    active_model: "5080",
    pending_approvals: 1,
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
    created_at_ns: nowNs - 180_000_000_000,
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
    created_at_ns: nowNs - 60_000_000_000,
  },
];

const sampleDetail: ProxyTraceDetail = {
  trace: sampleTraces[0]!,
  raw_tool_preview: "<tool_call>{'name':'fs.read'}</tool_call>",
  repaired_tool_preview: '{"id":"call_0","name":"fs.read","arguments":{}}',
  request_preview: "{}",
  response_preview: "{}",
};

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

describe("MentalDesk formatting, filtering, and column layout utilities", () => {
  it("formats relative ages, ago labels, local timestamps, durations, and running clocks", () => {
    assert.equal(formatAge(nowMs - 20_000, nowMs), "now");
    assert.equal(formatAgo(nowMs - 20_000, nowMs), "now");
    assert.equal(formatAge(nowMs - 5 * 60_000, nowMs), "5m");
    assert.equal(formatAgo(nowMs - 5 * 60_000, nowMs), "5m ago");
    assert.equal(formatAge(nowMs - 89 * 60_000, nowMs), "89m");
    assert.equal(formatAge(nowMs - 91 * 60_000, nowMs), "2h");
    assert.equal(formatAge(nowMs - 35 * 3600_000, nowMs), "35h");
    assert.equal(formatAge(nowMs - 37 * 3600_000, nowMs), "2d");
    const nov9 = new Date(2026, 10, 9, 12, 0, 0).getTime();
    assert.equal(formatAge(nov9, nowMs), "9 Nov");
    const nov9Old = new Date(2025, 10, 9, 12, 0, 0).getTime();
    assert.equal(formatAge(nov9Old, nowMs), "9 Nov 2025");

    assert.equal(formatLocalAt(new Date(2026, 11, 22, 9, 30, 0).getTime(), nowMs), "09:30");
    assert.equal(formatLocalAt(new Date(2026, 10, 14, 9, 30, 0).getTime(), nowMs), "14 Nov 09:30");
    assert.equal(formatLocalAt(new Date(2025, 10, 14, 9, 30, 0).getTime(), nowMs), "14 Nov 2025 09:30");

    assert.equal(formatTook(45_000), "45s");
    assert.equal(formatTook(5 * 60_000), "5m");
    assert.equal(formatTook((4 * 60 + 5) * 60_000), "4h 5m");
    assert.equal(formatTook(2 * 3600_000), "2h");
    assert.equal(formatTook((2 * 24 + 4) * 3600_000), "2d 4h");

    assert.equal(formatRunning(8_000), "0:08");
    assert.equal(formatRunning(62_000), "1:02");
    assert.equal(formatRunning(3723_000), "1:02:03");
  });

  it("ranks CamelHumps ahead of substring matches and keeps original order on ties", () => {
    const items = ["other_gotodef", "GoToDefinition", "goto_def_helper", "unrelated"];
    assert.deepEqual(
      filterAndRank(items, "gtd", (s) => s),
      ["GoToDefinition"],
    );
    assert.deepEqual(
      filterAndRank(["GrammarPickerView.cs", "ViewItem.cs"], "iew", (s) => s),
      ["GrammarPickerView.cs", "ViewItem.cs"],
    );
    assert.deepEqual(
      filterAndRank(["src/a/foo.ts", "src/views/App.tsx"], "sr/ap", (s) => s),
      ["src/views/App.tsx"],
    );
  });

  it("lays out columns with 2-space gaps, start-truncated paths, and never-cut numbers", () => {
    assert.equal(truncatePathStart("/tmp/deep/nested/code/aid", 14), "…sted/code/aid");
    const rows = [
      { name: "VeryLongInstanceTitleHere", path: "/tmp/deep/nested/workspace", count: 42, age: "5m" },
    ];
    const laid = layoutColumns(
      [
        { id: "name", header: "NAME", kind: "name", minWidth: 10, value: (r) => r.name },
        { id: "path", header: "PATH", kind: "path", minWidth: 10, value: (r) => r.path },
        { id: "count", header: "RUNS", kind: "number", value: (r) => String(r.count) },
        { id: "age", header: "AGE", kind: "age", value: (r) => r.age },
      ],
      rows,
      36,
    );
    const cells = laid.formatRowCells(rows[0]!);
    const countIdx = laid.columns.findIndex((c) => c.def.id === "count");
    if (countIdx >= 0) assert.equal(cells[countIdx]!.trim(), "42");
    assert.ok(laid.columns.every((c) => c.def.id !== "name" || cells[0]!.includes("…")));
  });
});

describe("Page-View Router & MentalDesk TUI", () => {
  it("opens on Instances Home sorted by priority, filters with Ctrl+F, navigates to instance/new, and guards stop confirm dialog", async () => {
    const opened: string[] = [];
    const stopped: string[] = [];
    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        socketPath: sampleHealth.control_socket,
        onOpenSession: (id) => opened.push(id),
        onStopSession: (s) => stopped.push(s.session_id),
      }),
    );
    try {
      const f0 = inst.lastFrame() ?? "";
      assert.match(f0, /Instances/);
      assert.match(f0, /Press F1 for help/);
      assert.match(f0, /Solar Forge/);
      assert.doesNotMatch(f0, /Ctrl\+P/);

      // Priority order: waiting_approval -> running -> idle
      const iApr = f0.indexOf("Edit main config");
      const iRun = f0.indexOf("RefactorRouterPage");
      const iIdle = f0.indexOf("Cleanup old docs");
      assert.ok(iApr >= 0 && iRun > iApr && iIdle > iRun, "Expected priority ordering on Home");

      // Ctrl+F CamelHumps filter ("rrp" matches RefactorRouterPage)
      inst.stdin.write("\x06");
      await sleep(20);
      inst.stdin.write("rrp");
      await sleep(25);
      const fFilter = inst.lastFrame() ?? "";
      assert.match(fFilter, /RefactorRouterPage/);
      assert.doesNotMatch(fFilter, /Cleanup old docs/);
      assert.match(fFilter, /1 instance/);

      // Esc clears filter, arrow down selects running row, X opens ConfirmDialog
      inst.stdin.write("\x1b");
      await sleep(20);
      inst.stdin.write("j");
      await sleep(20);
      inst.stdin.write("x");
      await sleep(25);
      const fConfirm = inst.lastFrame() ?? "";
      assert.match(fConfirm, /Stop instance/);
      assert.match(fConfirm, /Ctrl\+Enter Stop/);
      assert.match(fConfirm, /Esc Cancel/);

      // Enter MUST NOT confirm dialog
      inst.stdin.write("\r");
      await sleep(25);
      assert.equal(stopped.length, 0);
      assert.match(inst.lastFrame() ?? "", /Stop instance/);

      // Ctrl+Enter (Kitty CSI-u or legacy raw) confirms stop
      inst.stdin.write("\x1b[13;5u");
      await sleep(25);
      assert.deepEqual(stopped, ["ses_run"]);

      // Enter opens selected instance
      inst.stdin.write("\r");
      await sleep(25);
      assert.equal(opened.length, 1);
      assert.match(inst.lastFrame() ?? "", /Instances ›/);
    } finally {
      inst.unmount();
    }
  });

  it("supports Ctrl+G routing, F1 context Help, Ctrl+E Command Palette, Settings live preview/revert/keep, and Messages unread badge", async () => {
    let savedPrefs: [string, string, string] | null = null;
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
        statusMessage: "Run failed: test error news",
        statusMessageSeverity: "error",
        statusMessageKind: "news",
        statusMessageSeq: 1,
        socketPath: sampleHealth.control_socket,
        onSavePreferences: (t, ic, gm) => {
          savedPrefs = [t, ic, gm];
        },
      }),
    );
    try {
      await sleep(25);
      // Unread error badge appears in status bar
      assert.match(inst.lastFrame() ?? "", /⚠ 1/);

      // F1 opens Help with Everywhere + Instances
      inst.stdin.write("\x1bOP");
      await sleep(25);
      const fHelp = inst.lastFrame() ?? "";
      assert.match(fHelp, /Everywhere/);
      assert.match(fHelp, /Instances/);
      assert.match(fHelp, /Esc Close/);
      inst.stdin.write("\x1b");
      await sleep(20);

      // Ctrl+G P routes to Proxy
      inst.stdin.write("\x07");
      await sleep(15);
      inst.stdin.write("p");
      await sleep(25);
      const fProxy = inst.lastFrame() ?? "";
      assert.match(fProxy, /claude-code/);
      assert.match(fProxy, /anth->oai/);
      assert.match(fProxy, /RAW:/);

      // Ctrl+G E routes to Evals
      inst.stdin.write("\x07");
      await sleep(15);
      inst.stdin.write("e");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /local-gpu\/qwen3/);
      inst.stdin.write("f");
      await sleep(20);
      assert.doesNotMatch(inst.lastFrame() ?? "", /cloud-fast\/gemini/);

      // Ctrl+G M opens Messages and clears unread error count
      inst.stdin.write("\x07");
      await sleep(15);
      inst.stdin.write("m");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /test error news/);
      inst.stdin.write("\x1b");
      await sleep(20);
      assert.doesNotMatch(inst.lastFrame() ?? "", /⚠ 1/);

      // Ctrl+G T opens Settings, live previews Ollie, Esc reverts to Solar Forge
      inst.stdin.write("\x07");
      await sleep(15);
      inst.stdin.write("t");
      await sleep(25);
      inst.stdin.write("j");
      await sleep(20);
      assert.match(inst.lastFrame() ?? "", /Ollie/);
      assert.match(inst.lastFrame() ?? "", /Appearance •/);
      inst.stdin.write("\x1b");
      await sleep(20);
      assert.match(inst.lastFrame() ?? "", /Solar Forge/);
      assert.equal(savedPrefs, null);

      // Re-open Settings, pick Ollie, Ctrl+Enter keeps it
      inst.stdin.write("\x07");
      await sleep(15);
      inst.stdin.write("t");
      await sleep(20);
      inst.stdin.write("j");
      await sleep(20);
      inst.stdin.write("\x1b[13;5u");
      await sleep(25);
      assert.deepEqual(savedPrefs, ["ollie", "plain", "auto"]);
      assert.match(inst.lastFrame() ?? "", /Ollie/);

      // Ctrl+E opens Command Palette and filters via CamelHumps
      inst.stdin.write("\x05");
      await sleep(20);
      inst.stdin.write("gi");
      await sleep(20);
      assert.match(inst.lastFrame() ?? "", /Go to Instances/);
      inst.stdin.write("\r");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /Edit main config/);
    } finally {
      inst.unmount();
    }
  });

  it("supports AgentWorkspace tool folding, Ctrl+R send mode, Shift+Tab profile, MentalDesk approval dialog, and unsaved draft prompt", async () => {
    const steered: Array<[string, string]> = [];
    const decisions: Array<[string, string]> = [];

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        initialRoute: { page: "agent", sessionId: "ses_run" },
        activeStatus: "running",
        activeText: "Working on it...",
        turns: [
          { id: "u1", role: "user", text: "Check repo" },
          { id: "t1", role: "tool", text: 'fs_read [read_only] {"path":"a.go"}' },
          { id: "t2", role: "tool", text: "fs_read -> ok: read 10 lines" },
          { id: "t3", role: "tool", text: 'fs_read [read_only] {"path":"b.go"}' },
          { id: "t4", role: "tool", text: "fs_read -> error: permission denied" },
        ],
        steps: [
          { title: "Scan files", status: "done" },
          { title: "Edit handler", status: "in_progress" },
        ],
        steers: [
          { steer_id: "str_1", message: "focus tests", mode: "inject", applied: false, created_at_ns: 1 },
        ],
        queuedRuns: [{ run_id: "run_q1", prompt: "run full suite", queue_position: 1 }],
        socketPath: sampleHealth.control_socket,
        onSteerRun: (msg, mode) => steered.push([msg, mode]),
      }),
    );
    try {
      const f0 = inst.lastFrame() ?? "";
      // Folded tool run + separate failed tool row
      assert.match(f0, /Read\(b\.go\) \(\+1\)/);
      assert.match(f0, /Read \(failed\)/);
      assert.match(f0, /Steps 1\/2/);
      assert.match(f0, /Esc stop/);
      assert.match(f0, /\[QUEUE\]/);

      // Ctrl+O expands individual tool calls
      inst.stdin.write("\x0f");
      await sleep(20);
      assert.match(inst.lastFrame() ?? "", /fs_read -> ok/);

      // Shift+Tab cycles autonomy profile
      inst.stdin.write("\x1b[Z");
      await sleep(20);
      assert.match(inst.lastFrame() ?? "", /auto-edit/);

      // Ctrl+R cycles QUEUE -> STEER
      inst.stdin.write("\x12");
      await sleep(20);
      assert.match(inst.lastFrame() ?? "", /\[STEER\]/);
      inst.stdin.write("keep diffs small");
      await sleep(20);
      inst.stdin.write("\r");
      await sleep(20);
      assert.deepEqual(steered, [["keep diffs small", "inject"]]);

      // Unsaved draft triggers MentalDesk confirm dialog on Ctrl+Q
      inst.stdin.write("wip prompt");
      await sleep(20);
      inst.stdin.write("\x11");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /Unsaved draft/);
      assert.match(inst.lastFrame() ?? "", /Ctrl\+Enter Discard/);
      inst.stdin.write("\x1b");
      await sleep(20);
      assert.doesNotMatch(inst.lastFrame() ?? "", /Unsaved draft/);
    } finally {
      inst.unmount();
    }

    // HITL Approval Dialog: Enter does nothing, focus starts on Deny, Ctrl+Enter allows once, S allows session
    const approval: ApprovalRequest = {
      approval_id: "apr_42",
      session_id: "ses_apr",
      tool_name: "fs_edit",
      capability_tier: "workspace_write",
      args_summary: '{"path":"main.go"}',
      diff_preview: "--- a/main.go\n+++ b/main.go\n- old\n+ new",
      sandbox_profile: "bwrap:strict:no-net",
      status: "pending",
      created_at_ns: 1000,
    };
    const inst2 = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        initialRoute: { page: "agent", sessionId: "ses_apr" },
        activeStatus: "waiting_approval",
        pendingApproval: approval,
        socketPath: sampleHealth.control_socket,
        onDecideApproval: (id, d) => decisions.push([id, d]),
      }),
    );
    try {
      const fa = inst2.lastFrame() ?? "";
      assert.match(fa, /Ctrl\+Enter Allow once/);
      assert.match(fa, /S Allow session/);
      assert.match(fa, /Esc Deny/);
      assert.doesNotMatch(fa, /\[a\] Approve/);

      // Enter must NOT approve or deny
      inst2.stdin.write("\r");
      await sleep(20);
      assert.deepEqual(decisions, []);

      // Ctrl+Enter approves once, S approves session, Esc denies
      inst2.stdin.write("\x1b[13;5u");
      inst2.stdin.write("s");
      inst2.stdin.write("\x1b");
      await sleep(20);
      assert.deepEqual(decisions, [
        ["apr_42", "approve_once"],
        ["apr_42", "approve_session"],
        ["apr_42", "deny"],
      ]);
    } finally {
      inst2.unmount();
    }
  });
});

describe("Kitty Graphics Protocol & AI-d Home visuals", () => {
  it("encodes valid PNGs for AI-d brand and activity charts and builds compliant U=1 placeholder sequences", () => {
    const pngSig = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);
    const tiny = encodeRGBAtoPNG(2, 2, new Uint8Array(16).fill(255));
    assert.deepEqual(tiny.subarray(0, 8), pngSig);
    assert.ok(tiny.includes(Buffer.from("IHDR", "ascii")));
    assert.ok(tiny.includes(Buffer.from("IDAT", "ascii")));
    assert.ok(tiny.includes(Buffer.from("IEND", "ascii")));

    const sfBrand = renderAidBrandPNG(getTheme("solar-forge"));
    const olBrand = renderAidBrandPNG(getTheme("ollie"));
    assert.deepEqual(sfBrand.subarray(0, 8), pngSig);
    assert.deepEqual(olBrand.subarray(0, 8), pngSig);
    assert.notDeepEqual(sfBrand, olBrand);

    const chartWithTraces = renderActivityChartPNG(getTheme("solar-forge"), sampleTraces, sampleSessions);
    const chartEmpty = renderActivityChartPNG(getTheme("solar-forge"), [], []);
    assert.deepEqual(chartWithTraces.subarray(0, 8), pngSig);
    assert.deepEqual(chartEmpty.subarray(0, 8), pngSig);
    assert.notDeepEqual(chartWithTraces, chartEmpty);

    const upload = buildKittyUploadSequence(41, sfBrand, 18, 3);
    assert.match(upload, /^\x1b_Ga=T,U=1,f=100,i=41,c=18,r=3,q=2/);
    assert.match(upload, /\x1b\\$/);
    assert.equal(buildKittyDeleteSequence(41), "\x1b_Ga=d,d=i,i=41,q=2;\x1b\\");

    const rows = buildPlaceholderRows(41, 4, 2);
    assert.equal(rows.length, 2);
    assert.ok(rows[0]!.startsWith("\x1b[38;2;0;0;41m"));
    assert.ok(rows[0]!.includes(`\u{10EEEE}${String.fromCodePoint(KITTY_DIACRITICS[0]!)}${String.fromCodePoint(KITTY_DIACRITICS[0]!)}`));
    assert.ok(rows[1]!.includes(`\u{10EEEE}${String.fromCodePoint(KITTY_DIACRITICS[1]!)}${String.fromCodePoint(KITTY_DIACRITICS[0]!)}`));
    assert.ok(rows[0]!.endsWith("\x1b[39m"));
  });

  it("detects Ghostty/Kitty/WezTerm and honors tmux, non-TTY, and explicit overrides", () => {
    assert.equal(
      detectKittyGraphics({ isTTY: true, env: { TERM_PROGRAM: "ghostty" } }).enabled,
      true,
    );
    assert.equal(
      detectKittyGraphics({ isTTY: true, env: { GHOSTTY_RESOURCES_DIR: "/usr/share/ghostty" } }).enabled,
      true,
    );
    assert.equal(
      detectKittyGraphics({ isTTY: true, env: { TERM_PROGRAM: "ghostty", TMUX: "/tmp/tmux-1000/default" } }).supported,
      false,
    );
    assert.equal(
      detectKittyGraphics({ isTTY: false, env: { TERM_PROGRAM: "ghostty" } }).enabled,
      false,
    );
    assert.equal(
      detectKittyGraphics({ isTTY: true, env: { TERM_PROGRAM: "ghostty" }, args: ["--no-graphics"] }).enabled,
      false,
    );
    assert.equal(
      detectKittyGraphics({ isTTY: true, env: { TERM: "xterm-256color" }, args: ["--graphics"] }).enabled,
      true,
    );
  });

  it("renders Kitty U+10EEEE placeholders on Home when enabled, clears them on modals/routes, and renders Unicode fallback when disabled", async () => {
    const instGfx = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        traces: sampleTraces,
        models: sampleModels,
        socketPath: sampleHealth.control_socket,
        initialGraphicsMode: "on",
        graphicsSupported: true,
        graphicsReason: "Ghostty detected",
      }),
    );
    try {
      await sleep(25);
      const latestUiFrame = () =>
        [...instGfx.frames].reverse().find((f) => !f.startsWith("\x1b_G")) ?? "";
      const brandUpload = instGfx.frames.find((f) =>
        f.startsWith("\x1b_Ga=T,U=1,f=100,i=41,c=18,r=3,q=2"),
      );
      const chartUpload = instGfx.frames.find((f) =>
        f.startsWith("\x1b_Ga=T,U=1,f=100,i=51,c=18,r=3,q=2"),
      );
      assert.ok(brandUpload, "Expected Kitty brand PNG upload sequence (i=41)");
      assert.ok(chartUpload, "Expected Kitty chart PNG upload sequence (i=51)");
      if (brandUpload.includes(",m=1;")) {
        assert.ok(brandUpload.includes("\x1b_Gm=0;") && brandUpload.endsWith("\x1b\\"));
      } else {
        assert.ok(brandUpload.endsWith("\x1b\\"));
      }
      if (chartUpload.includes(",m=1;")) {
        assert.ok(chartUpload.includes("\x1b_Gm=0;") && chartUpload.endsWith("\x1b\\"));
      } else {
        assert.ok(chartUpload.endsWith("\x1b\\"));
      }
      const fHome = latestUiFrame();
      assert.match(fHome, /AI-d/);
      assert.match(fHome, /Local AI Daemon/);
      assert.ok(fHome.includes("\u{10EEEE}"), "Expected Kitty U+10EEEE placeholder cells on Home");

      // Opening Help replaces Home cells cleanly (zero ghosting) and emits Kitty delete APC
      instGfx.stdin.write("\x1bOP");
      await sleep(25);
      assert.ok(!latestUiFrame().includes("\u{10EEEE}"));
      assert.ok(instGfx.frames.some((f) => f === "\x1b_Ga=d,d=i,i=41,q=2;\x1b\\"));
      instGfx.stdin.write("\x1b");
      await sleep(20);

      // Routing to Proxy removes Home placeholder cells cleanly
      instGfx.stdin.write("\x07");
      await sleep(15);
      instGfx.stdin.write("p");
      await sleep(25);
      assert.ok(!latestUiFrame().includes("\u{10EEEE}"));
    } finally {
      instGfx.unmount();
    }

    const instFb = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        traces: sampleTraces,
        models: sampleModels,
        socketPath: sampleHealth.control_socket,
        initialGraphicsMode: "off",
        graphicsSupported: false,
      }),
    );
    try {
      await sleep(25);
      const fFb = instFb.lastFrame() ?? "";
      assert.ok(!fFb.includes("\u{10EEEE}"), "Disabled graphics must emit zero U+10EEEE cells");
      assert.match(fFb, /▄▀▄/);
      assert.match(fFb, /TTFT/);
    } finally {
      instFb.unmount();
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
