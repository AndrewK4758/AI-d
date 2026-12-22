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
import { BRAND_COLS, BRAND_ROWS, renderAidBrandPNG } from "./views/homeGraphics.js";
import {
  KITTY_DIACRITICS,
  buildKittyDeleteSequence,
  buildKittyUploadSequence,
  buildPlaceholderRows,
  detectKittyGraphics,
  encodeRGBAtoPNG,
} from "./views/kittyGraphics.js";
import { filterAndRank } from "./views/listFilter.js";
import { isMouseSequence, parseMouseEvents, stripMouseSequences } from "./views/mouse.js";
import { getTheme } from "./views/theme.js";
import { formatAge, formatAgo, formatLocalAt, formatRunning, formatTook } from "./views/times.js";

const nowMs = new Date(2026, 11, 22, 10, 30, 0).getTime();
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
    last_prompt: "Update timeout setting",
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

describe("MentalDesk utilities & SGR 1006 mouse parsing", () => {
  it("formats relative ages, ago labels, local timestamps, durations, and running clocks", () => {
    assert.equal(formatAge(nowMs - 20_000, nowMs), "now");
    assert.equal(formatAgo(nowMs - 20_000, nowMs), "now");
    assert.equal(formatAge(nowMs - 5 * 60_000, nowMs), "5m");
    assert.equal(formatAgo(nowMs - 5 * 60_000, nowMs), "5m ago");
    assert.equal(formatAge(nowMs - 91 * 60_000, nowMs), "2h");
    assert.equal(formatLocalAt(new Date(2026, 11, 22, 9, 30, 0).getTime(), nowMs), "09:30");
    assert.equal(formatTook((4 * 60 + 5) * 60_000), "4h 5m");
    assert.equal(formatRunning(62_000), "1:02");
  });

  it("ranks CamelHumps ahead of substring matches and formats responsive columns", () => {
    assert.deepEqual(
      filterAndRank(["other_gotodef", "GoToDefinition", "unrelated"], "gtd", (s) => s),
      ["GoToDefinition"],
    );
    assert.equal(truncatePathStart("/tmp/deep/nested/code/aid", 14), "…sted/code/aid");
    const laid = layoutColumns(
      [
        { id: "name", header: "NAME", kind: "name", minWidth: 10, value: (r: { name: string; count: number }) => r.name },
        { id: "count", header: "RUNS", kind: "number", value: (r: { name: string; count: number }) => String(r.count) },
      ],
      [{ name: "VeryLongInstanceTitleHere", count: 42 }],
      24,
    );
    const cells = laid.formatRowCells({ name: "VeryLongInstanceTitleHere", count: 42 });
    const countIdx = laid.columns.findIndex((c) => c.def.id === "count");
    if (countIdx >= 0) assert.equal(cells[countIdx]!.trim(), "42");
  });

  it("parses and strips SGR 1006 mouse sequences cleanly", () => {
    assert.equal(isMouseSequence("\x1b[<0;22;1M"), true);
    assert.equal(isMouseSequence("[<64;10;5M"), true);
    assert.equal(isMouseSequence("hello"), false);
    assert.equal(stripMouseSequences("ab\x1b[<0;2;3Mcd"), "abcd");
    const evs = parseMouseEvents("\x1b[<0;22;1M\x1b[<0;22;1m\x1b[<64;10;5M\x1b[<65;10;5M");
    assert.equal(evs.length, 4);
    assert.deepEqual(evs[0], { kind: "press", button: "left", col: 22, row: 1, shift: false, alt: false, ctrl: false });
    assert.equal(evs[1]?.kind, "release");
    assert.equal(evs[2]?.kind, "wheel_up");
    assert.equal(evs[3]?.kind, "wheel_down");
  });
});

describe("Antigravity keybinds, mouse actions, responsive layout & AI-d Home", () => {
  it("supports Home priority sort, pin (p), Digest Dock (Space) + inline 1/2 approval, / search with s:needs, and s stop", async () => {
    const decided: Array<[string, string, string | undefined]> = [];
    const stopped: string[] = [];
    const approval: ApprovalRequest = {
      approval_id: "apr_1",
      session_id: "ses_apr",
      tool_name: "fs_edit",
      capability_tier: "workspace_write",
      args_summary: "timeout=30",
      sandbox_profile: "bwrap:strict:no-net",
      status: "pending",
      created_at_ns: nowNs,
    };

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        traces: sampleTraces,
        models: sampleModels,
        pendingApprovals: [approval],
        socketPath: sampleHealth.control_socket,
        onDecideApproval: (id, dec, sid) => decided.push([id, dec, sid]),
        onStopSession: (s) => stopped.push(s.session_id),
      }),
    );
    try {
      const f0 = inst.lastFrame() ?? "";
      assert.match(f0, /AI-d/);
      assert.match(f0, /Press F1 for help/);
      const iApr = f0.indexOf("Edit main config");
      const iRun = f0.indexOf("RefactorRouterPage");
      const iIdle = f0.indexOf("Cleanup old docs");
      assert.ok(iApr >= 0 && iRun > iApr && iIdle > iRun);

      // Space opens Digest Dock and 1 approves inline
      inst.stdin.write(" ");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /1 Allow once/);
      inst.stdin.write("1");
      await sleep(20);
      assert.deepEqual(decided, [["apr_1", "approve_once", "ses_apr"]]);

      // Close dock, pin bottom row with p, check s stops running row
      inst.stdin.write(" ");
      await sleep(20);
      inst.stdin.write("j");
      await sleep(20);
      inst.stdin.write("s");
      await sleep(20);
      assert.deepEqual(stopped, ["ses_run"]);

      inst.stdin.write("j");
      await sleep(20);
      inst.stdin.write("p");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /pin·idle/);

      // / search with Antigravity s:needs prefix
      inst.stdin.write("/");
      await sleep(20);
      inst.stdin.write("s:needs");
      await sleep(25);
      const ff = inst.lastFrame() ?? "";
      assert.match(ff, /Edit main config/);
      assert.doesNotMatch(ff, /Cleanup old docs/);
      inst.stdin.write("\x1b");
      await sleep(20);

      // Left/Right arrows switch Home -> Proxy -> Evals
      inst.stdin.write("\x1b[C");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /claude-code/);
      inst.stdin.write("\x1b[C");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /Evals/);
    } finally {
      inst.unmount();
    }
  });

  it("supports Antigravity prompt keys (Shift+Enter/Ctrl+J newline, Ctrl+A/E, Alt+M, Ctrl+D, ? help, Ctrl+C x2) and mouse safety", async () => {
    const submitted: string[] = [];
    const steered: Array<[string, string]> = [];
    const decisions: Array<[string, string]> = [];
    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        initialRoute: { page: "agent", sessionId: "ses_run" },
        activeStatus: "running",
        turns: [
          { id: "u1", role: "user", text: "Check repo" },
          { id: "t1", role: "tool", text: 'fs_read [read_only] {"path":"a.go"}' },
          { id: "t2", role: "tool", text: "fs_read -> ok: ok" },
          { id: "t3", role: "tool", text: 'fs_read [read_only] {"path":"b.go"}' },
          { id: "t4", role: "tool", text: "fs_read -> error: denied" },
        ],
        socketPath: sampleHealth.control_socket,
        onSubmitPrompt: (p) => submitted.push(p),
        onSteerRun: (m, mode) => steered.push([m, mode]),
      }),
    );
    try {
      const f0 = inst.lastFrame() ?? "";
      assert.match(f0, /Read\(b\.go\) \(\+1\)/);
      assert.match(f0, /Read \(failed\)/);
      assert.match(f0, /\[QUEUE\]/);

      // ? on empty prompt opens Help
      inst.stdin.write("?");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /Antigravity Shortcuts & Mouse/);
      inst.stdin.write("\x1b");
      await sleep(20);

      // Ctrl+J inserts newline (NOT submit), Ctrl+A + Ctrl+E stay inside composer (Ctrl+E NOT stolen!)
      inst.stdin.write("line1");
      await sleep(15);
      inst.stdin.write("\x0a"); // Ctrl+J newline
      await sleep(15);
      inst.stdin.write("line2");
      await sleep(15);
      // Mouse sequence while typing MUST NOT leak into draft!
      inst.stdin.write("\x1b[<0;15;10M");
      await sleep(15);
      inst.stdin.write("\x01"); // Ctrl+A start of line2
      inst.stdin.write("\x05"); // Ctrl+E end of line2
      await sleep(20);
      const fm = inst.lastFrame() ?? "";
      assert.match(fm, /line1/);
      assert.match(fm, /line2/);
      assert.doesNotMatch(fm, /\[<0;15;10M/);
      assert.doesNotMatch(fm, /Commands/); // Ctrl+E did not open palette

      inst.stdin.write("\r");
      await sleep(25);
      assert.deepEqual(submitted, ["line1\nline2"]);

      // Alt+M flips QUEUE -> STEER
      inst.stdin.write("\x1bm");
      await sleep(20);
      assert.match(inst.lastFrame() ?? "", /\[STEER\]/);
      inst.stdin.write("focus tests");
      await sleep(20);
      inst.stdin.write("\r");
      await sleep(20);
      assert.deepEqual(steered, [["focus tests", "inject"]]);

      // Alt+[ steps back to Home; Alt+P opens Command Palette
      inst.stdin.write("\x1b[91;3u");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /Edit main config/);
      inst.stdin.write("\x1bp");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /Commands/);
      inst.stdin.write("\x1b");
      await sleep(20);

      // First Ctrl+C warns before detaching
      inst.stdin.write("\x03");
      await sleep(25);
      assert.match(inst.lastFrame() ?? "", /Press Ctrl\+C again to detach/);
    } finally {
      inst.unmount();
    }

    // Tool approvals: y / 1 allow once, s allow session, n / 2 deny, Enter ignored
    const apr: ApprovalRequest = {
      approval_id: "apr_42",
      session_id: "ses_apr",
      tool_name: "fs_edit",
      capability_tier: "workspace_write",
      args_summary: '{"path":"main.go"}',
      sandbox_profile: "bwrap:strict:no-net",
      status: "pending",
      created_at_ns: nowNs,
    };
    const instApr = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        initialRoute: { page: "agent", sessionId: "ses_apr" },
        pendingApproval: apr,
        socketPath: sampleHealth.control_socket,
        onDecideApproval: (id, d) => decisions.push([id, d]),
      }),
    );
    try {
      instApr.stdin.write("\r");
      await sleep(15);
      assert.deepEqual(decisions, []);
      instApr.stdin.write("y");
      instApr.stdin.write("s");
      instApr.stdin.write("n");
      await sleep(20);
      assert.deepEqual(decisions, [
        ["apr_42", "approve_once"],
        ["apr_42", "approve_session"],
        ["apr_42", "deny"],
      ]);
    } finally {
      instApr.unmount();
    }
  });

  it("handles mouse clicks on top nav tabs and Home row selection/open, plus single AI-d brand Kitty upload only", async () => {
    const opened: string[] = [];
    let savedPrefs: [string, string, string] | null = null;
    const pngSig = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);
    const tiny = encodeRGBAtoPNG(2, 2, new Uint8Array(16).fill(255));
    assert.deepEqual(tiny.subarray(0, 8), pngSig);
    const brand = renderAidBrandPNG(getTheme("solar-forge"));
    assert.deepEqual(brand.subarray(0, 8), pngSig);
    const upload = buildKittyUploadSequence(41, brand, BRAND_COLS, BRAND_ROWS);
    assert.match(upload, /^\x1b_Ga=T,U=1,f=100,i=41,c=16,r=3,q=2/);
    assert.equal(buildKittyDeleteSequence(41), "\x1b_Ga=d,d=i,i=41,q=2;\x1b\\");
    assert.ok(buildPlaceholderRows(41, 2, 2)[0]!.includes(`\u{10EEEE}${String.fromCodePoint(KITTY_DIACRITICS[0]!)}${String.fromCodePoint(KITTY_DIACRITICS[0]!)}`));

    assert.equal(detectKittyGraphics({ isTTY: true, env: { TERM_PROGRAM: "ghostty" } }).enabled, true);
    assert.equal(detectKittyGraphics({ isTTY: true, env: { TERM_PROGRAM: "ghostty", TMUX: "/tmp/t" } }).supported, false);

    const evalDetail: EvalRunDetail = {
      eval_run_id: "eval_1",
      suite_name: "tool-repair-v1",
      mode: "replay",
      models: ["auto"],
      created_at_ns: nowNs,
      summary_rows: [],
      results: [],
    };

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        traces: sampleTraces,
        selectedTraceDetail: sampleDetail,
        activeEvalDetail: evalDetail,
        models: sampleModels,
        socketPath: sampleHealth.control_socket,
        initialGraphicsMode: "on",
        graphicsSupported: true,
        graphicsReason: "Ghostty detected",
        statusMessage: "Run failed: test news",
        statusMessageSeverity: "error",
        statusMessageKind: "news",
        statusMessageSeq: 1,
        onOpenSession: (id) => opened.push(id),
        onSavePreferences: (t, ic, gm) => {
          savedPrefs = [t, ic, gm];
        },
      }),
    );
    try {
      await sleep(25);
      const latestUiFrame = () => [...inst.frames].reverse().find((f) => !f.startsWith("\x1b_G")) ?? "";
      // ONLY single brand upload (i=41); NO chart upload (i=51)
      assert.ok(inst.frames.some((f) => f.startsWith("\x1b_Ga=T,U=1,f=100,i=41,c=16,r=3,q=2")));
      assert.ok(!inst.frames.some((f) => f.includes("i=51")));
      assert.ok(latestUiFrame().includes("\u{10EEEE}"));

      // Click Proxy on top nav bar (row 1, col 22)
      inst.stdin.write("\x1b[<0;22;1M");
      await sleep(25);
      assert.match(latestUiFrame(), /claude-code/);

      // Click Instances on top nav bar (row 1, col 12)
      inst.stdin.write("\x1b[<0;12;1M");
      await sleep(25);
      assert.match(latestUiFrame(), /Edit main config/);

      // Double-click row 10 (data row 1 = ses_run) on Home
      inst.stdin.write("\x1b[<0;14;10M");
      await sleep(20);
      inst.stdin.write("\x1b[<0;14;10M");
      await sleep(25);
      assert.deepEqual(opened, ["ses_run"]);

      // /config Settings live preview + revert + keep
      inst.stdin.write("/config");
      await sleep(20);
      inst.stdin.write("\r");
      await sleep(25);
      inst.stdin.write("j");
      await sleep(20);
      assert.match(latestUiFrame(), /Appearance •/);
      inst.stdin.write("\x1b");
      await sleep(20);
      assert.match(latestUiFrame(), /Solar Forge/);
      assert.equal(savedPrefs, null);

      inst.stdin.write("/config");
      await sleep(20);
      inst.stdin.write("\r");
      await sleep(20);
      inst.stdin.write("j");
      await sleep(20);
      inst.stdin.write("\x1b[13;5u");
      await sleep(25);
      assert.deepEqual(savedPrefs, ["ollie", "plain", "on"]);
    } finally {
      inst.unmount();
    }
  });

  it("renders cleanly in narrow (44-col) and centered wide (180-col) terminal sizes", async () => {
    const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");
    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        initialRoute: { page: "agent", sessionId: "ses_run" },
        socketPath: sampleHealth.control_socket,
      }),
    );
    try {
      const tty = inst.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 44, configurable: true });
      Object.defineProperty(tty, "rows", { value: 20, configurable: true });
      tty.emit("resize");
      await sleep(25);
      const narrowFrame = inst.lastFrame() ?? "";
      assert.match(narrowFrame, /AI-d/);
      assert.match(narrowFrame, /F1 help/);

      Object.defineProperty(tty, "columns", { value: 180, configurable: true });
      Object.defineProperty(tty, "rows", { value: 40, configurable: true });
      tty.emit("resize");
      await sleep(25);
      const wideFrame = inst.lastFrame() ?? "";
      assert.match(wideFrame, /Press F1 for help/);
      const queryTopLine = stripAnsi(wideFrame)
        .split("\n")
        .find((line) => line.includes("╭") && line.includes("╮"));
      assert.ok(queryTopLine, "expected rounded query box top border in wide frame");
      const leadingSpaces = queryTopLine.indexOf("╭");
      assert.ok(
        leadingSpaces >= 29 && leadingSpaces <= 31,
        `expected query box centered with ~30 leading spaces at 180 cols, got ${leadingSpaces}`,
      );
    } finally {
      inst.unmount();
    }
  });
});

describe("EventCoalescer", () => {
  it("batches events into a single 33ms tick and flushes cleanly", () => {
    const batches: number[][] = [];
    let scheduledFn: (() => void) | null = null;
    const coalescer = new EventCoalescer<number>({
      intervalMs: 33,
      onBatch: (b) => batches.push(b),
      setTimer: (fn) => {
        scheduledFn = fn;
        return 1;
      },
      clearTimer: () => {
        scheduledFn = null;
      },
    });
    coalescer.push(1);
    coalescer.push(2);
    assert.ok(scheduledFn);
    (scheduledFn as () => void)();
    assert.deepEqual(batches, [[1, 2]]);
    coalescer.dispose();
  });
});
