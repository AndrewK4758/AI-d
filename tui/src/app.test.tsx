import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";
import { render } from "ink-testing-library";
import React from "react";
import { EventCoalescer } from "./client/coalescer.js";
import type {
  ApprovalRequest,
  ConfigResponse,
  ContextDir,
  EvalRunDetail,
  HealthResponse,
  JetBrainsCandidate,
  MCPServerSpec,
  ProxyModelInfo,
  ProxyTrace,
  ProxyTraceDetail,
  Session,
  UpdateConfigRequest,
} from "./client/uds-client.js";
import {
  DEFAULT_SAMPLING_PREFS,
  loadUIState,
  saveUIState,
  type ModelSamplingPrefs,
  type TranscriptViewMode,
} from "./client/ui-store.js";
import { App } from "./views/App.js";
import { layoutColumns, truncatePathStart } from "./views/columns.js";
import {
  buildOsc52Sequence,
  extractLastCodeBlock,
  formatTranscriptForCopy,
  normalizePastedText,
} from "./views/clipboard.js";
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
import {
  PROSE_MAX_MEASURE,
  estimateMarkdownRows,
  formatJsonPreview,
  parseInlineTokens,
  parseMarkdownBlocks,
  tokenizeCodeLine,
  wrapInlineTokens,
  wrapText,
} from "./views/textFormat.js";
import { getTheme } from "./views/theme.js";
import { formatAge, formatAgo, formatLocalAt, formatRunning, formatTook } from "./views/times.js";
import {
  IDLE_SCROLLBAR_DRAG,
  computeScrollRailMetrics,
  handleScrollbarMouseEvent,
} from "./views/ui.js";

const nowMs = new Date(2026, 11, 22, 10, 30, 0).getTime();
const nowNs = nowMs * 1_000_000;

const sampleHealth: HealthResponse = {
  status: "ok",
  version: "0.2.1",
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
const stripAnsiSimple = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");

async function waitForFrame(
  getFrame: () => string,
  pred: (plain: string) => boolean,
  timeoutMs = 1500,
  settleMs = 25,
): Promise<string> {
  const deadline = Date.now() + timeoutMs;
  let last = stripAnsiSimple(getFrame());
  while (Date.now() < deadline) {
    if (pred(last)) {
      if (settleMs > 0) await sleep(settleMs);
      return stripAnsiSimple(getFrame());
    }
    await sleep(10);
    last = stripAnsiSimple(getFrame());
  }
  return last;
}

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

  it("parses and strips SGR 1006 mouse sequences including drag and ignores horizontal wheel", () => {
    assert.equal(isMouseSequence("\x1b[<0;22;1M"), true);
    assert.equal(isMouseSequence("\x1b[<32;95;12M"), true);
    assert.equal(isMouseSequence("[<64;10;5M"), true);
    assert.equal(isMouseSequence("hello"), false);
    assert.equal(stripMouseSequences("ab\x1b[<0;2;3M\x1b[<32;9;4Mcd"), "abcd");
    const evs = parseMouseEvents(
      "\x1b[<0;22;1M\x1b[<32;95;12M\x1b[<36;95;14M\x1b[<0;95;14m\x1b[<64;10;5M\x1b[<65;10;5M\x1b[<66;10;5M\x1b[<67;10;5M",
    );
    assert.equal(evs.length, 6);
    assert.deepEqual(evs[0], { kind: "press", button: "left", col: 22, row: 1, shift: false, alt: false, ctrl: false });
    assert.deepEqual(evs[1], { kind: "drag", button: "left", col: 95, row: 12, shift: false, alt: false, ctrl: false });
    assert.deepEqual(evs[2], { kind: "drag", button: "left", col: 95, row: 14, shift: true, alt: false, ctrl: false });
    assert.equal(evs[3]?.kind, "release");
    assert.equal(evs[4]?.kind, "wheel_up");
    assert.equal(evs[5]?.kind, "wheel_down");

    // Unit test scrollbar hit-testing & drag state machine
    const metrics = computeScrollRailMetrics(50, 12, 38);
    assert.ok(metrics);
    assert.equal(metrics.hasArrows, true);
    assert.equal(metrics.trackRows, 10);
    assert.equal(metrics.maxScroll, 38);
    const geom = { railCol: 95, railTopRow: 4, totalRows: 50, viewportRows: 12, scrollTop: 38 };
    // Click ▲ arrow (row 4)
    const upArrow = handleScrollbarMouseEvent(
      { kind: "press", button: "left", col: 95, row: 4, shift: false, alt: false, ctrl: false },
      IDLE_SCROLLBAR_DRAG,
      geom,
    );
    assert.equal(upArrow.handled, true);
    assert.equal(upArrow.nextScrollTop, 37);
    assert.equal(upArrow.nextDrag.active, false);
    // Click ▼ arrow (row 15) when near top
    const downArrow = handleScrollbarMouseEvent(
      { kind: "press", button: "left", col: 95, row: 15, shift: false, alt: false, ctrl: false },
      IDLE_SCROLLBAR_DRAG,
      { ...geom, scrollTop: 0 },
    );
    assert.equal(downArrow.handled, true);
    assert.equal(downArrow.nextScrollTop, 1);
    // Grab thumb without jumping, drag with horizontal drift, then release
    const thumbRow = 5 + metrics.thumbStart;
    const grab = handleScrollbarMouseEvent(
      { kind: "press", button: "left", col: 94, row: thumbRow, shift: false, alt: false, ctrl: false },
      IDLE_SCROLLBAR_DRAG,
      geom,
    );
    assert.equal(grab.handled, true);
    assert.equal(grab.nextDrag.active, true);
    assert.equal(grab.nextScrollTop, undefined);
    const dragged = handleScrollbarMouseEvent(
      { kind: "drag", button: "left", col: 20, row: 5, shift: false, alt: false, ctrl: false },
      grab.nextDrag,
      geom,
    );
    assert.equal(dragged.handled, true);
    assert.equal(dragged.nextScrollTop, 0);
    const released = handleScrollbarMouseEvent(
      { kind: "release", button: "left", col: 20, row: 5, shift: false, alt: false, ctrl: false },
      dragged.nextDrag,
      geom,
    );
    assert.equal(released.handled, true);
    assert.equal(released.nextDrag.active, false);
    const afterRelease = handleScrollbarMouseEvent(
      { kind: "drag", button: "left", col: 95, row: 14, shift: false, alt: false, ctrl: false },
      released.nextDrag,
      geom,
    );
    assert.equal(afterRelease.handled, false);
    // Track click above thumb jumps immediately and arms drag
    const trackJump = handleScrollbarMouseEvent(
      { kind: "press", button: "left", col: 95, row: 6, shift: false, alt: false, ctrl: false },
      IDLE_SCROLLBAR_DRAG,
      geom,
    );
    assert.equal(trackJump.handled, true);
    assert.equal(trackJump.nextDrag.active, true);
    assert.ok(trackJump.nextScrollTop !== undefined && trackJump.nextScrollTop < 38);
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
      assert.match(f0, /\? \/help/);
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
      assert.match(f0, /\[QUEUE]/);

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
      assert.match(inst.lastFrame() ?? "", /\[STEER]/);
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
      assert.match(await waitForFrame(latestUiFrame, (f) => /claude-code/.test(f)), /claude-code/);

      // Click Instances on top nav bar (row 1, col 12)
      inst.stdin.write("\x1b[<0;12;1M");
      assert.match(await waitForFrame(latestUiFrame, (f) => /Edit main config/.test(f)), /Edit main config/);

      // Double-click row 11 (data row 1 = ses_run, accounting for header underline) on Home
      inst.stdin.write("\x1b[<0;14;11M");
      await sleep(20);
      inst.stdin.write("\x1b[<0;14;11M");
      const agentFrame = await waitForFrame(
        latestUiFrame,
        (f) => f.includes("RefactorRouterPage") && f.includes("Ask AI-d"),
      );
      assert.match(agentFrame, /RefactorRouterPage/);
      assert.deepEqual(opened, ["ses_run"]);

      // /config Settings live preview + revert + keep
      inst.stdin.write("/config");
      assert.match(await waitForFrame(latestUiFrame, (f) => f.includes("/config")), /\/config/);
      inst.stdin.write("\r");
      assert.match(
        await waitForFrame(
          latestUiFrame,
          (f) => f.includes("1 Appearance") && f.includes("4 Daemon Config"),
        ),
        /1 Appearance/,
      );
      inst.stdin.write("j");
      assert.match(await waitForFrame(latestUiFrame, (f) => /Appearance •/.test(f)), /Appearance •/);
      inst.stdin.write("\x1b");
      const afterCancel = await waitForFrame(
        latestUiFrame,
        (f) => !f.includes("1 Appearance") && f.includes("Solar Forge"),
      );
      assert.match(afterCancel, /Solar Forge/);
      assert.equal(savedPrefs, null);

      inst.stdin.write("/config");
      assert.match(await waitForFrame(latestUiFrame, (f) => f.includes("/config")), /\/config/);
      inst.stdin.write("\r");
      assert.match(
        await waitForFrame(
          latestUiFrame,
          (f) => f.includes("1 Appearance") && f.includes("4 Daemon Config"),
        ),
        /1 Appearance/,
      );
      inst.stdin.write("j");
      assert.match(await waitForFrame(latestUiFrame, (f) => /Appearance •/.test(f)), /Appearance •/);
      inst.stdin.write("\x1b[13;5u");
      await waitForFrame(latestUiFrame, (f) => !f.includes("1 Appearance") && savedPrefs !== null);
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
      assert.match(narrowFrame, /\? help/);

      Object.defineProperty(tty, "columns", { value: 180, configurable: true });
      Object.defineProperty(tty, "rows", { value: 40, configurable: true });
      tty.emit("resize");
      await sleep(25);
      const wideFrame = inst.lastFrame() ?? "";
      assert.match(wideFrame, /\? \/help/);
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

  it("parses and wraps markdown, inline tokens, code lines, and JSON previews accurately", () => {
    // Word wrap + hard-break oversized token
    assert.deepEqual(wrapText("alpha beta gamma delta", 12), ["alpha beta", "gamma delta"]);
    const broken = wrapText("supercalifragilistic", 8);
    assert.deepEqual(broken, ["supercal", "ifragili", "stic"]);

    // Rich Markdown blocks
    const md = [
      "# Heading One",
      "## Heading Two",
      "###### Heading Six",
      "",
      "First paragraph line one",
      "First paragraph line two",
      "",
      "- outer bullet",
      "  - nested bullet",
      "1. first ordered",
      "2. second ordered",
      "- [x] completed task",
      "- [ ] pending task",
      "",
      "> Quoted wisdom",
      "",
      "---",
      "",
      "| Name | Score | Align |",
      "| :--- | ---: | :---: |",
      "| alpha | 10 | ok |",
      "",
      "```ts",
      "const x = 42;",
      "```",
      "",
      "```go",
      "func open() {",
    ].join("\n");
    const blocks = parseMarkdownBlocks(md);
    assert.equal(blocks.filter((b) => b.kind === "heading").length, 3);
    const para = blocks.find((b) => b.kind === "paragraph");
    assert.ok(para && para.kind === "paragraph");
    assert.deepEqual(para.lines, ["First paragraph line one", "First paragraph line two"]);
    const lists = blocks.filter((b) => b.kind === "list");
    assert.ok(lists.length >= 1);
    const allItems = lists.flatMap((l) => (l.kind === "list" ? l.items : []));
    assert.equal(allItems.find((it) => it.text === "nested bullet")?.indent, 1);
    assert.equal(allItems.find((it) => it.text === "first ordered")?.ordered, true);
    assert.equal(allItems.find((it) => it.text === "completed task")?.checked, true);
    assert.equal(allItems.find((it) => it.text === "pending task")?.checked, false);
    assert.ok(blocks.some((b) => b.kind === "blockquote"));
    assert.ok(blocks.some((b) => b.kind === "hr"));
    const table = blocks.find((b) => b.kind === "table");
    assert.ok(table && table.kind === "table");
    assert.deepEqual(table.alignments, ["left", "right", "center"]);
    const codes = blocks.filter((b) => b.kind === "code");
    assert.equal(codes.length, 2);
    assert.equal(codes[0]?.kind === "code" && codes[0].unclosed, false);
    assert.equal(codes[1]?.kind === "code" && codes[1].unclosed, true);

    // Inline tokens: snake_case intact, word-bounded _italic_, streaming safety
    const inline = parseInlineTokens(
      "Use `foo_bar` and snake_case_name with **bold**, *em*, _word_, ***both***, ~~old~~, [Docs](https://example.com) and **unclosed",
    );
    assert.ok(inline.some((t) => t.kind === "code" && t.text === "foo_bar"));
    assert.ok(inline.some((t) => t.kind === "text" && t.text.includes("snake_case_name")));
    assert.ok(inline.some((t) => t.kind === "bold" && t.text === "bold"));
    assert.ok(inline.some((t) => t.kind === "italic" && t.text === "em"));
    assert.ok(inline.some((t) => t.kind === "italic" && t.text === "word"));
    assert.ok(inline.some((t) => t.kind === "bold_italic" && t.text === "both"));
    assert.ok(inline.some((t) => t.kind === "strike" && t.text === "old"));
    assert.ok(inline.some((t) => t.kind === "link" && t.label === "Docs" && t.url === "https://example.com"));
    assert.ok(inline.some((t) => t.kind === "text" && t.text.includes("**unclosed")));

    // Code tokenizer
    const tsTokens = tokenizeCodeLine('const count = 12; // note "ok"', "ts");
    assert.ok(tsTokens.some((t) => t.kind === "keyword" && t.text === "const"));
    assert.ok(tsTokens.some((t) => t.kind === "number" && t.text === "12"));
    assert.ok(tsTokens.some((t) => t.kind === "comment"));
    assert.equal(tokenizeCodeLine("+added", "diff")[0]?.kind, "diff_add");
    assert.equal(tokenizeCodeLine("-removed", "diff")[0]?.kind, "diff_del");
    assert.equal(tokenizeCodeLine("@@ -1 +1 @@", "diff")[0]?.kind, "diff_hunk");

    // JSON preview
    const preview = formatJsonPreview('{"a":1,"b":2,"c":3,"d":4}', 30, 4);
    assert.equal(preview.length, 4);
    assert.match(preview[3]!, /\+\d+ more line/);

    // Row estimate grows for wrapping + code/table
    assert.ok(estimateMarkdownRows(md, 60) > 15);
    assert.ok(estimateMarkdownRows("word ".repeat(60), 40) >= 6);
  });

  it("renders rich formatted markdown cleanly with capped prose measure and toggleable thinking", async () => {
    const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");
    const longParagraph =
      "This long prose sentence intentionally exceeds one hundred and twenty characters so we can verify comfortable reading measure stays capped inside wide terminals.";
    const richTurns = [
      {
        id: "t_user",
        role: "user" as const,
        text: "Please inspect snake_case_var and format the summary cleanly.",
      },
      {
        id: "t_asst",
        role: "assistant" as const,
        thinking: "Checking prose wrapping rules and table layout budgets carefully.",
        text: [
          "# Report Title",
          "## Key Findings",
          longParagraph,
          "",
          "- A longer bullet item explaining how readable wrapping prevents cramped walls of text across wide terminal viewports",
          "1. Ordered step one",
          "- [x] Done item",
          "- [ ] Open item",
          "",
          "> Readability note with **bold** emphasis",
          "",
          "| Col | Value |",
          "| :--- | ---: |",
          "| snake_case_var | 42 |",
          "",
          "See [Docs](https://example.com) for details.",
          "",
          "```ts",
          "const answer = 42;",
          "const label = \"ready\";",
          "return { answer, label };",
          "```",
        ].join("\n"),
      },
    ];

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        turns: richTurns,
        initialRoute: { page: "agent", sessionId: "ses_run" },
        socketPath: sampleHealth.control_socket,
      }),
    );
    try {
      const tty = inst.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 180, configurable: true });
      Object.defineProperty(tty, "rows", { value: 80, configurable: true });
      tty.emit("resize");
      await sleep(30);

      const frame = stripAnsi(inst.lastFrame() ?? "");
      assert.doesNotMatch(frame, /\*\*bold\*\*/);
      assert.doesNotMatch(frame, /\| :--- \|/);
      assert.match(frame, /✓ Done item/);
      assert.match(frame, /○ Open item/);
      assert.match(frame, /1 │ const answer = 42;/);
      assert.match(frame, /─┼─/);
      assert.match(frame, /snake_case_var/);
      assert.match(frame, /Docs \(https:\/\/example\.com\)/);

      // Verify long prose line is wrapped to <= PROSE_MAX_MEASURE (84) chars
      const proseLine = frame.split("\n").find((l) => l.includes("This long prose sentence"));
      assert.ok(proseLine, "expected wrapped prose line in rendered frame");
      const trimmedProse = proseLine.trim();
      assert.ok(
        trimmedProse.length <= PROSE_MAX_MEASURE,
        `expected prose line <= ${PROSE_MAX_MEASURE} chars, got ${trimmedProse.length}: ${trimmedProse}`,
      );

      // Historical thinking hidden by default, revealed on Ctrl+T
      assert.doesNotMatch(frame, /Checking prose wrapping rules/);
      inst.stdin.write("\x14");
      await sleep(25);
      const afterToggle = stripAnsi(inst.lastFrame() ?? "");
      assert.match(afterToggle, /Checking prose wrapping rules/);
    } finally {
      inst.unmount();
    }
  });

  it("wraps inline tokens strictly within max width while preserving styles", () => {
    const tokens = parseInlineTokens(
      "Inspect `backend/internal/gateway/gateway.go` with **very important details** and [Reference](https://example.com/docs) superlongidentifierwithoutanyspacesatall",
    );
    const lines = wrapInlineTokens(tokens, 28);
    assert.ok(lines.length >= 4);
    for (const ln of lines) {
      const visible = ln
        .map((t) => (t.kind === "link" ? (t.label === t.url ? t.label : `${t.label} (${t.url})`) : t.text))
        .join("");
      assert.ok(visible.length <= 28, `line exceeded 28 chars (${visible.length}): ${visible}`);
      assert.equal(visible, visible.trim());
    }
    const flatKinds = new Set(lines.flatMap((ln) => ln.map((t) => t.kind)));
    assert.ok(flatKinds.has("code"));
    assert.ok(flatKinds.has("bold"));
    assert.ok(flatKinds.has("link"));
  });

  it("keeps composer box and top nav intact on tight 96x24 viewport with long markdown response and scrolls via PgUp/PgDn", async () => {
    const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");
    const longReply = [
      "I have explored the codebase and analyzed the core logic in `backend/internal/gateway/gateway.go` across the proxy and runtime layers.",
      "",
      "### 1. Tooling & Workspace Security (`backend/internal/runtime/tools/tools.go`)",
      "- **Symlink Handling:** The `ResolveWorkspacePath` function uses `filepath.EvalSymlinks` to find the root, but subsequent traversal checks rely on `filepath.Clean`. If a symlink *inside* points *outside*, access could leak.",
      "- **Improvement:** Implement a strict prefix check after final path resolution to ensure the resolved absolute target file starts inside the workspace root directory.",
      "",
      "**2. Gateway Performance & Reliability (`backend/internal/gateway/gateway.go`)**",
      "- **Token Counting Logic:** OpenAI dialect usage extraction unmarshals raw JSON responses. If an upstream LLM returns malformed JSON or unexpected structure, usage tracking drops silently.",
      "- **Improvement:** Add a dedicated Usage Extractor interface handling streaming and non-streaming formats cleanly without duplicating parsing logic across dialects.",
      "- **Buffer Handling:** Multiple places use `bytes.Buffer` or `strings.Builder` for accumulating responses, creating high memory spikes on very long outputs.",
      "- **Streaming Design:** Pipe chunks directly to the client and store rather than buffering full replies in memory.",
      "",
      "### 3. Error Handling Consistency",
      "- **Proxy Errors:** Replace raw string error types in `writeProxyError` with a strongly typed `ErrorCode` enum for deterministic handling by the TUI.",
      "- **Audit Logging:** Ensure every rejected request logs the typed code alongside trace metadata.",
      "",
      "Would you like me to start by hardening `ResolveWorkspacePath` against symlink escapes?",
    ].join("\n");

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        turns: [{ id: "t_long", role: "assistant", text: longReply }],
        initialRoute: { page: "agent", sessionId: "ses_run" },
        socketPath: sampleHealth.control_socket,
      }),
    );
    try {
      const tty = inst.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 96, configurable: true });
      Object.defineProperty(tty, "rows", { value: 24, configurable: true });
      tty.emit("resize");
      await sleep(30);

      const frame = stripAnsi(inst.lastFrame() ?? "");
      const rows = frame.split("\n");
      assert.equal(rows.length, 24, `expected exactly 24 rows, got ${rows.length}`);
      assert.match(rows[0]!, /AI-d/);
      assert.match(rows[1]!, /^─+$/);

      // Composer box MUST stay intact as 3 separate lines (top border, input, bottom border)
      const topBorderIdx = rows.findIndex((r) => /^\s*╭─+╮\s*$/.test(r));
      const botBorderIdx = rows.findIndex((r) => /^\s*╰─+╯\s*$/.test(r));
      assert.ok(topBorderIdx > 0, `expected intact composer top border, got frame:\n${frame}`);
      assert.equal(botBorderIdx, topBorderIdx + 2, `expected composer box height 3, got top=${topBorderIdx} bot=${botBorderIdx}`);
      assert.match(rows[topBorderIdx + 1]!, /^.*│ ❯ Ask AI-d.*│\s*$/);

      // Blank row separates multi-line bullet items (bottom of reply shows Error Handling bullets)
      assert.match(frame, /Audit Logging:/);
      const errIdx = rows.findIndex((r) => r.includes("Audit Logging:"));
      assert.ok(
        errIdx > 2 && rows[errIdx - 1]!.replace(/[│█]/g, "").trim() === "",
        `expected blank spacer row before bullet item, saw:\n${rows.slice(Math.max(0, errIdx - 3), errIdx + 2).join("\n")}`,
      );

      // Scroll up via PgUp to reveal section 1 heading with zero raw backticks
      inst.stdin.write("\x1b[5~");
      await sleep(25);
      inst.stdin.write("\x1b[5~");
      await sleep(25);
      const scrolledUp = stripAnsi(inst.lastFrame() ?? "");
      assert.match(scrolledUp, /1\. Tooling & Workspace Security/);
      assert.doesNotMatch(scrolledUp, /`backend\/internal\/runtime\/tools\/tools\.go`/);
      assert.match(scrolledUp, /backend\/internal\/runtime\/tools\/tools\.go/);

      // Scroll back down via PgDn
      inst.stdin.write("\x1b[6~");
      await sleep(20);
      inst.stdin.write("\x1b[6~");
      await sleep(25);
      const scrolledDown = stripAnsi(inst.lastFrame() ?? "");
      assert.match(scrolledDown, /hardening ResolveWorkspacePath/);
    } finally {
      inst.unmount();
    }
  });

  it("supports arrow-key selection, scrolling, Tab completion, and Enter in / commands menu", async () => {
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
      await sleep(20);
      // Open full / menu -> starts at 1/43 (/agents)
      inst.stdin.write("/");
      await sleep(20);
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /1\/43/);

      // Down arrow 5 times -> 6/43 (/steer, expects argument -> Enter fills "/steer ")
      for (let i = 0; i < 5; i++) {
        inst.stdin.write("\x1b[B");
        await sleep(10);
      }
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /6\/43/);
      inst.stdin.write("\r");
      await sleep(20);
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /❯ \/steer /);

      // Clear and scroll past 6 items down to /models (index 11 -> 12/43), Tab completes highlighted item
      inst.stdin.write("\x15");
      await sleep(15);
      inst.stdin.write("/");
      await sleep(15);
      for (let i = 0; i < 11; i++) {
        inst.stdin.write("\x1b[B");
        await sleep(10);
      }
      const midFrame = stripAnsi(inst.lastFrame() ?? "");
      assert.match(midFrame, /12\/43/);
      assert.match(midFrame, /▸ \/models/);
      inst.stdin.write("\t");
      await sleep(20);
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /❯ \/models/);

      // Up arrow wraps around from 1/43 -> 43/43 (/quit) and navigate /c -> /config to execute on Enter
      inst.stdin.write("\x15");
      await sleep(15);
      inst.stdin.write("/");
      await sleep(15);
      inst.stdin.write("\x1b[A");
      await sleep(15);
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /43\/43/);

      inst.stdin.write("\x15");
      await sleep(15);
      inst.stdin.write("/c");
      await sleep(15);
      inst.stdin.write("\x1b[B"); // /copy -> /clearqueue
      await sleep(15);
      inst.stdin.write("\x1b[B"); // /clearqueue -> /config
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(25);
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /Appearance/);
    } finally {
      inst.unmount();
    }
  });

  it("shows delete hint on Home and requires y or Ctrl+Enter confirmation before deleting a session", async () => {
    const deleted: string[] = [];
    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        socketPath: sampleHealth.control_socket,
        onDeleteSession: (ses) => deleted.push(ses.session_id),
      }),
    );
    try {
      await sleep(20);
      // Visible hint on main screen
      assert.match(inst.lastFrame() ?? "", /d delete/);

      // d opens confirm dialog; Enter must NOT confirm
      inst.stdin.write("d");
      await sleep(20);
      assert.match(inst.lastFrame() ?? "", /Delete instance/);
      inst.stdin.write("\r");
      await sleep(20);
      assert.deepEqual(deleted, []);

      // Esc cancels without deleting
      inst.stdin.write("\x1b");
      await sleep(20);
      assert.doesNotMatch(inst.lastFrame() ?? "", /Delete instance/);
      assert.deepEqual(deleted, []);

      // d then y confirms deletion
      inst.stdin.write("d");
      await sleep(20);
      inst.stdin.write("y");
      await sleep(25);
      assert.deepEqual(deleted, ["ses_apr"]);

      // d then Ctrl+Enter also confirms deletion
      inst.stdin.write("d");
      await sleep(20);
      inst.stdin.write("\x1b[13;5u");
      await sleep(25);
      assert.deepEqual(deleted, ["ses_apr", "ses_apr"]);
    } finally {
      inst.unmount();
    }
  });

  it("toggles Help via Alt+H and /help (zero F1), cancels in-flight runs on Esc, and syncs forcedRoute", async () => {
    const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");
    const cancelled: Array<string | undefined> = [];
    const routesSeen: Array<{ page: string; sessionId?: string }> = [];
    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        activeStatus: "running",
        initialRoute: { page: "agent", sessionId: undefined },
        socketPath: sampleHealth.control_socket,
        onCancelRun: (sid) => cancelled.push(sid),
        onRouteChange: (r) => routesSeen.push(r.page === "agent" ? { page: r.page, sessionId: r.sessionId } : { page: r.page }),
      }),
    );
    try {
      await sleep(20);
      const baseFrame = stripAnsi(inst.lastFrame() ?? "");
      assert.doesNotMatch(baseFrame, /\bF1\b/);

      // Alt+H opens and toggles Help closed
      inst.stdin.write("\x1bh");
      await sleep(20);
      assert.match(inst.lastFrame() ?? "", /Antigravity Shortcuts & Mouse/);
      assert.doesNotMatch(stripAnsi(inst.lastFrame() ?? ""), /\bF1\b/);
      inst.stdin.write("\x1bh");
      await sleep(20);
      assert.doesNotMatch(inst.lastFrame() ?? "", /Antigravity Shortcuts & Mouse/);

      // /help opens Help as well
      inst.stdin.write("/help");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(20);
      assert.match(inst.lastFrame() ?? "", /Antigravity Shortcuts & Mouse/);
      inst.stdin.write("\x1b");
      await sleep(20);
      assert.doesNotMatch(inst.lastFrame() ?? "", /Antigravity Shortcuts & Mouse/);

      // Esc cancels in-flight run (legacy \x1b and Kitty \x1b[27u)
      inst.stdin.write("\x1b");
      await sleep(20);
      assert.equal(cancelled.length, 1);
      inst.stdin.write("\x1b[27u");
      await sleep(20);
      assert.equal(cancelled.length, 2);

      // forcedRoute transitions draft (undefined) -> new session ID
      inst.rerender(
        React.createElement(App, {
          health: sampleHealth,
          sessions: sampleSessions,
          models: sampleModels,
          activeStatus: "running",
          initialRoute: { page: "agent", sessionId: undefined },
          forcedRoute: { seq: 1, route: { page: "agent", sessionId: "ses_run" } },
          socketPath: sampleHealth.control_socket,
          onCancelRun: (sid) => cancelled.push(sid),
          onRouteChange: (r) => routesSeen.push(r.page === "agent" ? { page: r.page, sessionId: r.sessionId } : { page: r.page }),
        }),
      );
      await sleep(25);
      assert.ok(routesSeen.some((r) => r.page === "agent" && r.sessionId === "ses_run"));

      inst.stdin.write("\x1b");
      await sleep(20);
      assert.equal(cancelled[2], "ses_run");
    } finally {
      inst.unmount();
    }
  });

  it("supports clipboard helpers, header/footer-only agent chrome, copy/paste, and session rename", async () => {
    const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");

    // Pure clipboard helpers
    assert.equal(normalizePastedText("a\r\nb\x1b[<0;1;1Mc\rd"), "a\nbc\nd");
    assert.equal(normalizePastedText("hello\n  world\t!", true), "hello world !");
    assert.equal(
      extractLastCodeBlock("intro\n```ts\nconst a = 1;\n```\nmid\n```sh\necho hi\n```"),
      "echo hi",
    );
    assert.equal(extractLastCodeBlock("no code here"), null);
    assert.equal(
      formatTranscriptForCopy([
        { role: "user", text: "hi" },
        { role: "tool", text: "fs_read {}" },
        { role: "assistant", text: "hello back" },
      ]),
      "> User\n> hi\n\nAI-d\nhello back",
    );
    const osc = buildOsc52Sequence("ok");
    assert.equal(osc, `\x1b]52;c;${Buffer.from("ok", "utf8").toString("base64")}\x07`);

    // AgentWorkspace: header/footer-only chrome + copy/paste + /rename
    const copied: Array<[string, string]> = [];
    const renamed: Array<[string | undefined, string, boolean]> = [];
    const submitted: string[] = [];
    const agentTurns = [
      { id: "u1", role: "user" as const, text: "Show snippet" },
      { id: "a1", role: "assistant" as const, text: "Here:\n```go\nfmt.Println(1)\n```" },
    ];
    const instAgent = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        turns: agentTurns,
        activeModel: "qwen",
        workspaceRoot: "/home/ak/projects/aid",
        initialRoute: { page: "agent", sessionId: undefined },
        socketPath: sampleHealth.control_socket,
        onCopyText: (t, lbl) => copied.push([lbl, t]),
        onReadClipboard: async () => "pasted line",
        onRenameSession: (sid, title, autoGen) => renamed.push([sid, title, autoGen]),
        onSubmitPrompt: (p) => submitted.push(p),
      }),
    );
    try {
      const tty = instAgent.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 110, configurable: true });
      Object.defineProperty(tty, "rows", { value: 24, configurable: true });
      tty.emit("resize");
      await sleep(25);

      const frame = stripAnsi(instAgent.lastFrame() ?? "");
      const lines = frame.split("\n");
      assert.ok(lines[0]!.length <= 110, `header row wrapped/exceeded 110 cols: ${lines[0]!.length}`);
      assert.match(lines[0]!, /qwen/);
      assert.match(lines[0]!, /strict/);
      assert.match(lines[lines.length - 1]!, /aid/);
      assert.doesNotMatch(frame, /Ready on/);

      // Alt+C copies last reply
      instAgent.stdin.write("\x1bc");
      await sleep(20);
      assert.equal(copied[0]?.[0], "reply");
      assert.match(copied[0]?.[1] ?? "", /fmt\.Println\(1\)/);

      // /copy code copies last code block
      instAgent.stdin.write("/copy code");
      await sleep(15);
      instAgent.stdin.write("\r");
      await sleep(20);
      assert.deepEqual(copied[1], ["code block", "fmt.Println(1)"]);

      // /copy all copies formatted transcript
      instAgent.stdin.write("/copy all");
      await sleep(15);
      instAgent.stdin.write("\r");
      await sleep(20);
      assert.equal(copied[2]?.[0], "transcript");
      assert.match(copied[2]?.[1] ?? "", /> User/);

      // Ctrl+V pastes clipboard text
      instAgent.stdin.write("\x16");
      await sleep(25);
      assert.match(stripAnsi(instAgent.lastFrame() ?? ""), /pasted line/);
      instAgent.stdin.write("\x15");
      await sleep(15);

      // Bracketed paste inserts multi-line text atomically without submitting
      instAgent.stdin.write("\x1b[200~line one\nline two\x1b[201~");
      await sleep(25);
      assert.deepEqual(submitted, []);
      assert.match(stripAnsi(instAgent.lastFrame() ?? ""), /line one/);
      assert.match(stripAnsi(instAgent.lastFrame() ?? ""), /line two/);
      instAgent.stdin.write("\x15");
      await sleep(15);

      // /rename Custom Name and /rename auto
      instAgent.stdin.write("/rename Custom Name");
      await sleep(15);
      instAgent.stdin.write("\r");
      await sleep(20);
      instAgent.stdin.write("/rename auto");
      await sleep(15);
      instAgent.stdin.write("\r");
      await sleep(20);
      assert.deepEqual(renamed, [
        [undefined, "Custom Name", false],
        [undefined, "", true],
      ]);
    } finally {
      instAgent.unmount();
    }

    // Home screen: R opens RenameDialog, Enter saves, Alt+A triggers auto-name
    const homeRenamed: Array<[string | undefined, string, boolean]> = [];
    const instHome = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        socketPath: sampleHealth.control_socket,
        onRenameSession: (sid, title, autoGen) => homeRenamed.push([sid, title, autoGen]),
      }),
    );
    try {
      await sleep(20);
      assert.match(instHome.lastFrame() ?? "", /R rename/);
      instHome.stdin.write("R");
      await sleep(20);
      assert.match(instHome.lastFrame() ?? "", /Rename session/);
      instHome.stdin.write("\x15");
      await sleep(15);
      instHome.stdin.write("New Title");
      await sleep(15);
      instHome.stdin.write("\r");
      await sleep(25);
      assert.deepEqual(homeRenamed[0], ["ses_apr", "New Title", false]);

      instHome.stdin.write("R");
      await sleep(20);
      instHome.stdin.write("\x1ba");
      await sleep(25);
      assert.deepEqual(homeRenamed[1], ["ses_apr", "", true]);
    } finally {
      instHome.unmount();
    }
  });

  it("persists ModelSamplingPrefs, supports Settings Model & Context tab, compact/sampling slash commands, and live context meter", async () => {
    const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");

    // 1. ui-store sampling round-trip & sanitization
    const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "aid-uistore-"));
    try {
      const stateFile = path.join(tmpDir, "ui-state.json");
      saveUIState(
        {
          version: 2,
          theme: "ollie",
          iconStyle: "nerd",
          graphicsMode: "off",
          sampling: {
            autoCompact: false,
            compactThreshold: 0.85,
            temperature: 0.35,
            topP: 0.9,
            topK: 40,
            minP: 0.05,
            repeatPenalty: 1.1,
            maxTokens: 2048,
            seed: 42,
          },
          lastRoute: "agent",
          lastSessionId: "ses_ctx",
        },
        stateFile,
      );
      const loaded = loadUIState(stateFile);
      assert.ok(loaded && loaded.sampling);
      assert.deepEqual(loaded.sampling, {
        autoCompact: false,
        compactThreshold: 0.85,
        temperature: 0.35,
        topP: 0.9,
        topK: 40,
        minP: 0.05,
        repeatPenalty: 1.1,
        maxTokens: 2048,
        seed: 42,
      });

      // Out-of-range values sanitized cleanly
      fs.writeFileSync(
        stateFile,
        JSON.stringify({
          version: 2,
          theme: "solar-forge",
          iconStyle: "plain",
          lastRoute: "home",
          sampling: { autoCompact: true, compactThreshold: 0.99, temperature: 9, topP: 0, topK: -5, maxTokens: 0 },
        }),
      );
      const sanitized = loadUIState(stateFile);
      assert.deepEqual(sanitized?.sampling, { autoCompact: true, compactThreshold: 0.95 });
    } finally {
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }

    // 2. Agent top header live context meter + /compact + /autocompact + /set + Settings tab 2
    const ctxSessions: Session[] = [
      {
        ...sampleSessions[1]!,
        session_id: "ses_ctx",
        context_tokens: 12288,
        context_window: 131072,
      },
    ];
    const compacted: Array<[string | undefined, string]> = [];
    const samplingUpdates: ModelSamplingPrefs[] = [];
    let savedPrefs: [string, string, string, ModelSamplingPrefs | undefined] | null = null;

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: ctxSessions,
        models: sampleModels,
        activeModel: "qwen3.5",
        initialSampling: DEFAULT_SAMPLING_PREFS,
        initialRoute: { page: "agent", sessionId: "ses_ctx" },
        socketPath: sampleHealth.control_socket,
        onCompactSession: (sid, focus) => compacted.push([sid, focus]),
        onUpdateSampling: (next) => samplingUpdates.push(next),
        onSavePreferences: (t, ic, gm, s) => {
          savedPrefs = [t, ic, gm, s];
        },
      }),
    );
    try {
      const tty = inst.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 124, configurable: true });
      Object.defineProperty(tty, "rows", { value: 28, configurable: true });
      tty.emit("resize");
      await sleep(25);

      const headerLine = stripAnsi(inst.lastFrame() ?? "").split("\n")[0] ?? "";
      assert.ok(headerLine.length <= 124, `header exceeded 124 cols: ${headerLine.length}`);
      assert.match(headerLine, /qwen3\.5 \(12K\/128K\)/);

      // /compact focus on tests
      inst.stdin.write("/compact focus on tests");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(20);
      assert.deepEqual(compacted, [["ses_ctx", "focus on tests"]]);

      // /autocompact 80% and /autocompact off
      inst.stdin.write("/autocompact 80%");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(20);
      inst.stdin.write("/autocompact off");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(20);
      assert.equal(samplingUpdates[0]?.compactThreshold, 0.8);
      assert.equal(samplingUpdates[0]?.autoCompact, true);
      assert.equal(samplingUpdates[1]?.autoCompact, false);

      // /set temp 0.35, /set top_k 40, then header shows T=0.35, then /set temp default
      inst.stdin.write("/set temp 0.35");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(20);
      inst.stdin.write("/set top_k 40");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(20);
      assert.equal(samplingUpdates[2]?.temperature, 0.35);
      assert.equal(samplingUpdates[3]?.topK, 40);
      assert.match(stripAnsi(inst.lastFrame() ?? "").split("\n")[0] ?? "", /T=0\.35/);

      inst.stdin.write("/set temp default");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(20);
      assert.equal(samplingUpdates[4]?.temperature, undefined);

      // /params opens Settings directly on Model & Context tab (tab 2)
      inst.stdin.write("/params");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(25);
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /2 Model & Context/);
      // Toggle Auto-compact back on (row 0), step Compact at +5% (row 1 -> 85%), set Temp (row 2 -> 0.70), Top-P (row 3 -> 0.90), Top-K reset via Backspace (row 4)
      const sendKey = async (seq: string) => {
        inst.stdin.write(seq);
        await sleep(10);
      };
      await sendKey(" "); // Auto-compact -> on
      for (let step = 0; step < 3; step++) {
        await sendKey("j");
        await sendKey("l");
      }
      await sendKey("j"); // Top-K (40)
      await sendKey("\x7f"); // Backspace -> default (undefined)
      await sendKey("\x1b[13;5u"); // Ctrl+Enter Keep
      await sleep(15);
      assert.ok(savedPrefs, "expected Settings Ctrl+Enter Keep to invoke onSavePreferences");
      assert.deepEqual(savedPrefs![3], {
        autoCompact: true,
        compactThreshold: 0.85,
        temperature: 0.7,
        topP: 0.9,
      });
    } finally {
      inst.unmount();
    }
  });

  it("supports Config Menu MCP & JetBrains tab, Daemon Config tab, and /mcp + /jetbrains slash commands", async () => {
    const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");
    const baseCfg: ConfigResponse = {
      config_path: "/tmp/aid-config-test.yaml",
      writable: true,
      proxy_listen: "127.0.0.1:4000",
      guardrails: {
        secret_mode: "redact",
        reversible_memory_map: true,
        max_repair_buffer_bytes: 262144,
        tag_lookahead_bytes: 32,
        retry_on_malformed_tool: true,
      },
      sandbox: {
        mode: "strict",
        bwrap_path: "/usr/bin/bwrap",
        allow_network: false,
      },
      budgets: {
        per_session_usd: 2,
        daily_usd: 15,
        monthly_usd: 120,
        per_session_max_tokens: 500000,
        on_exceed: "deny_cloud_allow_local",
      },
      mcp_servers: [
        {
          name: "docs",
          enabled: true,
          transport: "streamable_http",
          url: "http://127.0.0.1:9001/stream",
          tool_policy: "ask_user",
        },
      ],
      lane_count: 1,
      route_count: 2,
      policy_rule_count: 4,
    };
    const jbList: JetBrainsCandidate[] = [
      {
        ide: "intellij",
        name: "jetbrains_intellij",
        port: 64342,
        url: "http://127.0.0.1:64342/stream",
        transport: "streamable_http",
        reachable: true,
        already_configured: false,
        tool_count: 14,
      },
    ];
    const upserted: MCPServerSpec[] = [];
    const deleted: string[] = [];
    const tested: string[] = [];
    let discoveredCount = 0;
    const connectedJB: Array<JetBrainsCandidate | undefined> = [];
    const savedDaemon: UpdateConfigRequest[] = [];

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        initialRoute: { page: "agent", sessionId: "ses_run" },
        daemonConfig: baseCfg,
        mcpProbes: { docs: { name: "docs", connected: true, transport: "streamable_http", tool_count: 3, latency_ms: 12 } },
        jetbrainsCandidates: jbList,
        socketPath: sampleHealth.control_socket,
        onUpsertMCPServer: (s) => upserted.push(s),
        onDeleteMCPServer: (n) => deleted.push(n),
        onTestMCPServer: (n) => tested.push(n),
        onDiscoverJetBrains: () => { discoveredCount++; },
        onConnectJetBrains: (c) => connectedJB.push(c),
        onSaveDaemonConfig: (patch) => savedDaemon.push(patch),
      }),
    );
    try {
      // /mcp opens tab 3 and scans JetBrains
      inst.stdin.write("/mcp");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(25);
      const mcpFrame = stripAnsi(inst.lastFrame() ?? "");
      assert.match(mcpFrame, /3 MCP & JetBrains/);
      assert.match(mcpFrame, /docs.*ok \(3t\)/);
      assert.match(mcpFrame, /intellij :64342 \(14 tools\)/);
      assert.equal(discoveredCount, 1);

      // Test, toggle enabled, cycle policy, scan, connect JetBrains, delete
      inst.stdin.write("t");
      await sleep(10);
      inst.stdin.write(" ");
      await sleep(10);
      inst.stdin.write("p");
      await sleep(10);
      inst.stdin.write("d");
      await sleep(10);
      inst.stdin.write("J");
      await sleep(10);
      inst.stdin.write("x");
      await sleep(15);
      assert.deepEqual(tested, ["docs"]);
      assert.equal(upserted[0]?.enabled, false);
      assert.equal(upserted[1]?.tool_policy, "allow");
      assert.equal(discoveredCount, 2);
      assert.equal(connectedJB[0]?.ide, "intellij");
      assert.deepEqual(deleted, ["docs"]);

      // Open inline Add MCP form and ensure digits 1..4 type into URL without switching tabs
      inst.stdin.write("a");
      await sleep(15);
      inst.stdin.write("api2");
      await sleep(10);
      inst.stdin.write("\t"); // -> transport
      await sleep(10);
      inst.stdin.write("\t"); // -> URL
      await sleep(10);
      inst.stdin.write("http://127.0.0.1:64342/stream");
      await sleep(15);
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /Add MCP Server/);
      inst.stdin.write("\x1b[13;5u"); // Ctrl+Enter Add
      await sleep(20);
      assert.equal(upserted[2]?.name, "api2");
      assert.equal(upserted[2]?.url, "http://127.0.0.1:64342/stream");

      // Switch to tab 4 Daemon Config, tweak secret_mode -> block, save via Ctrl+Enter
      inst.stdin.write("4");
      await sleep(20);
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /4 Daemon Config/);
      inst.stdin.write("l");
      await sleep(15);
      inst.stdin.write("\x1b[13;5u");
      await sleep(20);
      assert.equal(savedDaemon[0]?.guardrails?.secret_mode, "block");

      // Slash commands: /mcp add, /mcp test, /mcp rm, /jetbrains connect
      inst.stdin.write("/mcp add extra http://127.0.0.1:8123/sse");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(15);
      inst.stdin.write("/jetbrains connect goland");
      await sleep(15);
      inst.stdin.write("\r");
      await sleep(15);
      assert.equal(upserted[3]?.name, "extra");
      assert.equal(upserted[3]?.transport, "sse");
      assert.equal(connectedJB[1]?.ide, "goland");
    } finally {
      inst.unmount();
    }
  });

  it("supports workspace & context dir slash commands, WorkspaceDialog, Home w/W keys, and resting bar count", async () => {
    const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");
    const sendKey = async (inst: ReturnType<typeof render>, seq: string) => {
      inst.stdin.write(seq);
      await sleep(12);
    };
    const wsUpdates: Array<[string | undefined, string]> = [];
    const dirUpdates: Array<[string | undefined, ContextDir[]]> = [];
    const globalUpdates: ContextDir[][] = [];

    const cfgWithGlobal: ConfigResponse = {
      config_path: "/tmp/aid-cfg.yaml",
      writable: true,
      proxy_listen: "127.0.0.1:4000",
      guardrails: {
        secret_mode: "redact",
        reversible_memory_map: true,
        max_repair_buffer_bytes: 262144,
        tag_lookahead_bytes: 32,
        retry_on_malformed_tool: true,
      },
      sandbox: {
        mode: "strict",
        bwrap_path: "/usr/bin/bwrap",
        allow_network: false,
        extra_dirs: [{ path: "/tmp/global-shared", mode: "ro" }],
      },
      budgets: {
        per_session_usd: 2,
        daily_usd: 15,
        monthly_usd: 120,
        per_session_max_tokens: 500000,
        on_exceed: "deny_cloud_allow_local",
      },
      mcp_servers: [],
      lane_count: 1,
      route_count: 1,
      policy_rule_count: 0,
    };

    const sessionsWithDirs: Session[] = [
      {
        ...sampleSessions[1]!,
        session_id: "ses_dirs",
        workspace_root: "/tmp/project-a",
        context_dirs: [
          { path: "/tmp/initial-rw", mode: "rw" },
          { path: "/tmp/global-shared", mode: "ro" }, // overlaps global -> deduped to 2 total
        ],
      },
    ];

    const submitCmd = async (inst: ReturnType<typeof render>, cmd: string) => {
      const needle = cmd.slice(0, Math.min(cmd.length, 16));
      inst.stdin.write(cmd);
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes(needle), 500);
      inst.stdin.write("\r");
      await sleep(30);
    };

    const Harness = (): React.ReactElement => {
      const [sesList, setSesList] = React.useState<Session[]>(sessionsWithDirs);
      const [defWS, setDefWS] = React.useState("/tmp/default-proj");
      const [defDirs, setDefDirs] = React.useState<ContextDir[]>([{ path: "/tmp/def-extra", mode: "rw" }]);
      const [cfg, setCfg] = React.useState<ConfigResponse>(cfgWithGlobal);
      return React.createElement(App, {
        health: sampleHealth,
        sessions: sesList,
        workspaceRoot: defWS,
        defaultContextDirs: defDirs,
        daemonConfig: cfg,
        initialRoute: { page: "agent", sessionId: "ses_dirs" },
        socketPath: sampleHealth.control_socket,
        onUpdateWorkspace: (sid, p) => {
          wsUpdates.push([sid, p]);
          if (sid) setSesList((prev) => prev.map((s) => (s.session_id === sid ? { ...s, workspace_root: p } : s)));
          else setDefWS(p);
        },
        onUpdateContextDirs: (sid, dirs) => {
          dirUpdates.push([sid, dirs]);
          if (sid) setSesList((prev) => prev.map((s) => (s.session_id === sid ? { ...s, context_dirs: dirs } : s)));
          else setDefDirs(dirs);
        },
        onUpdateGlobalDirs: (dirs) => {
          globalUpdates.push(dirs);
          setCfg((prev) => ({ ...prev, sandbox: { ...prev.sandbox, extra_dirs: dirs } }));
        },
      });
    };

    const inst = render(React.createElement(Harness));
    try {
      const tty = inst.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 120, configurable: true });
      Object.defineProperty(tty, "rows", { value: 28, configurable: true });
      tty.emit("resize");
      await sleep(25);

      const bottomLine = stripAnsi(inst.lastFrame() ?? "").split("\n").pop() ?? "";
      assert.match(bottomLine, /\+2 dirs/);

      // /add-dir /tmp/extra, /add-dir /tmp/docs:ro, /rm-dir /tmp/initial-rw, /cd /tmp/other
      await submitCmd(inst, "/add-dir /tmp/extra");
      assert.deepEqual(dirUpdates[0], [
        "ses_dirs",
        [
          { path: "/tmp/initial-rw", mode: "rw" },
          { path: "/tmp/global-shared", mode: "ro" },
          { path: "/tmp/extra", mode: "rw" },
        ],
      ]);

      await submitCmd(inst, "/add-dir /tmp/docs:ro");
      assert.equal(dirUpdates[1]?.[1]?.[3]?.path, "/tmp/docs");
      assert.equal(dirUpdates[1]?.[1]?.[3]?.mode, "ro");

      await submitCmd(inst, "/rm-dir /tmp/initial-rw");
      assert.deepEqual(dirUpdates[2], [
        "ses_dirs",
        [
          { path: "/tmp/global-shared", mode: "ro" },
          { path: "/tmp/extra", mode: "rw" },
          { path: "/tmp/docs", mode: "ro" },
        ],
      ]);

      await submitCmd(inst, "/cd /tmp/other");
      assert.deepEqual(wsUpdates[0], ["ses_dirs", "/tmp/other"]);

      // /dirs opens WorkspaceDialog (3 session + 1 global = 4)
      await submitCmd(inst, "/dirs");
      const modalFrame = stripAnsi(inst.lastFrame() ?? "");
      assert.match(modalFrame, /Primary Workspace \(rw\)/);
      assert.match(modalFrame, /Context & Bubblewrap Sandbox Dirs \(4\)/);

      // Toggle selected session dir (/tmp/global-shared) ro -> rw via 'm'
      await sendKey(inst, "m");
      assert.equal(dirUpdates[3]?.[1]?.[0]?.mode, "rw");

      // Remove selected session dir via 'x'
      await sendKey(inst, "x");
      assert.equal(dirUpdates[4]?.[1]?.length, 2);

      // Edit primary workspace inline via 'p'
      await sendKey(inst, "p");
      await sendKey(inst, "\x15"); // Ctrl+U clear
      await submitCmd(inst, "/tmp/edited-ws");
      assert.deepEqual(wsUpdates[1], ["ses_dirs", "/tmp/edited-ws"]);

      // Add a global dir via inline 'a' form (path, Tab, toggle mode -> ro, Tab, toggle scope -> global, Ctrl+Enter)
      await sendKey(inst, "a");
      await sendKey(inst, "/tmp/added-global");
      await sendKey(inst, "\t"); // -> Access
      await sendKey(inst, "l"); // -> ro
      await sendKey(inst, "\t"); // -> Scope
      await sendKey(inst, "l"); // -> global
      await sendKey(inst, "\x1b[13;5u"); // Ctrl+Enter submit
      assert.deepEqual(globalUpdates[0], [
        { path: "/tmp/global-shared", mode: "ro" },
        { path: "/tmp/added-global", mode: "ro" },
      ]);

      // Close modal, return Home, test 'w' (default) and 'W' (selected session)
      inst.stdin.write("\x1b");
      await sleep(35);
      await submitCmd(inst, "/home");
      const homeFrame = stripAnsi(inst.lastFrame() ?? "");
      // defaultContextDirs has /tmp/def-extra + global has 2 => 3 dirs total
      assert.match(homeFrame, /Workspace: \/tmp\/default-proj \(\+3 dirs\)/);

      await sendKey(inst, "w");
      await sleep(20);
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /Default Workspace & Context Dirs/);
      inst.stdin.write("\x1b");
      await sleep(35);

      await sendKey(inst, "W");
      await sleep(20);
      assert.match(stripAnsi(inst.lastFrame() ?? ""), /Workspace · RefactorRouterPage/);
    } finally {
      inst.unmount();
    }
  });

  it("supports compact vs expanded mode for thoughts and turns across Ctrl+O, Alt+E, slash commands, live streaming, and ui-store", async () => {
    const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");
    const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "aid-viewmode-"));
    try {
      const stateFile = path.join(tmpDir, "ui-state.json");
      saveUIState(
        {
          version: 2,
          theme: "solar-forge",
          iconStyle: "plain",
          transcriptMode: "expanded",
          lastRoute: "home",
        },
        stateFile,
      );
      assert.equal(loadUIState(stateFile)?.transcriptMode, "expanded");
      fs.writeFileSync(
        stateFile,
        JSON.stringify({ version: 2, theme: "solar-forge", iconStyle: "plain", lastRoute: "home" }),
      );
      assert.equal(loadUIState(stateFile)?.transcriptMode, "compact");
    } finally {
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }

    const longThinking = Array.from({ length: 12 }, (_, i) => `thought-line-${String(i + 1).padStart(2, "0")}`).join("\n");
    const turns = [
      { id: "u1", role: "user" as const, text: "Check foo.go", createdAtMs: nowMs },
      { id: "a_think", role: "assistant" as const, text: "", thinking: longThinking, createdAtMs: nowMs + 1000 },
      {
        id: "tc1",
        role: "tool" as const,
        text: 'fs_read [read_only] {"path":"foo.go","start_line":1,"end_line":40}',
        toolName: "fs_read",
        toolArgs: '{"path":"foo.go","start_line":1,"end_line":40}',
        createdAtMs: nowMs + 1500,
      },
      {
        id: "tr1",
        role: "tool" as const,
        text: 'fs_read -> ok: {"lines":40,"path":"foo.go"}',
        toolName: "fs_read",
        toolStatus: "ok",
        createdAtMs: nowMs + 2000,
      },
      { id: "a_final", role: "assistant" as const, text: "Done reading foo.go.", createdAtMs: nowMs + 2500 },
    ];
    const modeChanges: TranscriptViewMode[] = [];
    const submitCmd = async (inst: ReturnType<typeof render>, cmd: string) => {
      const needle = cmd.slice(0, Math.min(cmd.length, 16));
      inst.stdin.write(cmd);
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes(needle), 500);
      inst.stdin.write("\r");
      await sleep(30);
    };

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        turns,
        activeThinking: "Step A initial\nChecking final edge case",
        activeStatus: "running",
        initialRoute: { page: "agent", sessionId: "ses_run" },
        socketPath: sampleHealth.control_socket,
        onChangeTranscriptMode: (m) => modeChanges.push(m),
      }),
    );
    try {
      const tty = inst.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 124, configurable: true });
      Object.defineProperty(tty, "rows", { value: 44, configurable: true });
      tty.emit("resize");
      await sleep(25);

      // Default compact mode: collapsed thought pill, no leaked body, live tail preview, folded tool row, compact header badge
      const compactFrame = stripAnsi(inst.lastFrame() ?? "");
      assert.match(compactFrame.split("\n")[0] ?? "", /⊟ compact/);
      assert.match(compactFrame, /Thought \(.*12 lines\) ▸/);
      assert.doesNotMatch(compactFrame, /thought-line-01/);
      assert.doesNotMatch(compactFrame, /thought-line-12/);
      assert.match(compactFrame, /Checking final edge case/);
      assert.doesNotMatch(compactFrame, /Step A initial/);
      assert.match(compactFrame, /Read\(foo\.go\)/);

      // Ctrl+O expands both thoughts & turns from default compact mode
      inst.stdin.write("\x0f");
      await sleep(30);
      const ctrlOExpanded = stripAnsi(inst.lastFrame() ?? "");
      assert.match(ctrlOExpanded.split("\n")[0] ?? "", /⊞ expanded/);
      assert.match(ctrlOExpanded, /── Turn 1/);
      assert.match(ctrlOExpanded, /thought-line-01/);
      assert.match(ctrlOExpanded, /thought-line-12/);
      assert.match(ctrlOExpanded, /"start_line": 1/);
      assert.match(ctrlOExpanded, /Read \[ok\]/);
      assert.match(ctrlOExpanded, /Step A initial/);
      assert.equal(modeChanges[0], "expanded");

      // Second Ctrl+O condenses both back to compact
      inst.stdin.write("\x0f");
      await sleep(30);
      const ctrlOCompact = stripAnsi(inst.lastFrame() ?? "");
      assert.match(ctrlOCompact.split("\n")[0] ?? "", /⊟ compact/);
      assert.doesNotMatch(ctrlOCompact, /thought-line-01/);
      assert.doesNotMatch(ctrlOCompact, /thought-line-12/);
      assert.match(ctrlOCompact, /Read\(foo\.go\)/);
      assert.equal(modeChanges[1], "compact");

      // Alt+E still acts as secondary alias to expand
      inst.stdin.write("\x1be");
      await sleep(30);
      const expandedFrame = stripAnsi(inst.lastFrame() ?? "");
      assert.match(expandedFrame.split("\n")[0] ?? "", /⊞ expanded/);
      assert.match(expandedFrame, /── Turn 1/);
      assert.match(expandedFrame, /thought-line-12/);
      assert.equal(modeChanges[2], "expanded");

      // /collapse returns to compact
      await submitCmd(inst, "/collapse");
      const collapsedFrame = stripAnsi(inst.lastFrame() ?? "");
      assert.match(collapsedFrame.split("\n")[0] ?? "", /⊟ compact/);
      assert.doesNotMatch(collapsedFrame, /thought-line-12/);
      assert.equal(modeChanges[3], "compact");

      // /view expanded and /view compact
      await submitCmd(inst, "/view expanded");
      assert.match(stripAnsi(inst.lastFrame() ?? "").split("\n")[0] ?? "", /⊞ expanded/);
      await submitCmd(inst, "/view compact");
      assert.match(stripAnsi(inst.lastFrame() ?? "").split("\n")[0] ?? "", /⊟ compact/);

      // /thoughts toggles thoughts independently without expanding tool turns; Ctrl+O expands both
      await submitCmd(inst, "/thoughts");
      const thoughtsOnly = stripAnsi(inst.lastFrame() ?? "");
      assert.match(thoughtsOnly.split("\n")[0] ?? "", /⊞ thoughts/);
      assert.match(thoughtsOnly, /thought-line-12/);
      assert.match(thoughtsOnly, /Read\(foo\.go\)/);

      inst.stdin.write("\x0f"); // Ctrl+O
      await sleep(25);
      const bothOn = stripAnsi(inst.lastFrame() ?? "");
      assert.match(bothOn.split("\n")[0] ?? "", /⊞ expanded/);
      assert.match(bothOn, /"start_line": 1/);
    } finally {
      inst.unmount();
    }
  });

  it("supports clicking and dragging the AgentWorkspace and InstancesHome scrollbars", async () => {
    const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;]*m/g, "");
    const lines = Array.from(
      { length: 40 },
      (_, i) => `TranscriptLine${String(i + 1).padStart(2, "0")} sample content`,
    );
    const longTurns = [
      { id: "u_sb", role: "user" as const, text: "Show 40 lines" },
      { id: "a_sb", role: "assistant" as const, text: lines.join("\n\n") },
    ];

    const instAgent = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        turns: longTurns,
        initialRoute: { page: "agent", sessionId: "ses_run" },
        socketPath: sampleHealth.control_socket,
      }),
    );
    try {
      const tty = instAgent.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 96, configurable: true });
      Object.defineProperty(tty, "rows", { value: 24, configurable: true });
      tty.emit("resize");
      await sleep(30);

      // Initially anchored at bottom (line 40 visible, line 01 hidden)
      const initial = stripAnsi(instAgent.lastFrame() ?? "");
      assert.match(initial, /TranscriptLine40/);
      assert.doesNotMatch(initial, /TranscriptLine01/);
      assert.match(initial, /▲/);
      assert.match(initial, /▼/);

      // Batch press on bottom track + drag to top + release in a single stdin chunk
      // At 96x24: railCol=95, bodyTopRow=3, railTopRow=4, viewportRows=17 (rows 4..20, track 5..19)
      instAgent.stdin.write("\x1b[<0;95;19M\x1b[<32;40;5M\x1b[<0;40;5m");
      await sleep(35);
      const afterDragUp = stripAnsi(instAgent.lastFrame() ?? "");
      assert.match(afterDragUp, /TranscriptLine01/);
      assert.doesNotMatch(afterDragUp, /TranscriptLine40/);
      // Verify no mouse sequence leaked into the composer
      assert.doesNotMatch(afterDragUp, /\[<\d+/);

      // Drag event after release must NOT move scroll position
      instAgent.stdin.write("\x1b[<32;95;19M");
      await sleep(25);
      const afterStrayDrag = stripAnsi(instAgent.lastFrame() ?? "");
      assert.match(afterStrayDrag, /TranscriptLine01/);

      // Grab thumb near top (row 5) and drag to bottom (row 19), then release
      instAgent.stdin.write("\x1b[<0;95;5M\x1b[<32;95;19M\x1b[<0;95;19m");
      await sleep(35);
      const afterDragDown = stripAnsi(instAgent.lastFrame() ?? "");
      assert.match(afterDragDown, /TranscriptLine40/);
      assert.doesNotMatch(afterDragDown, /TranscriptLine01/);

      // Click ▲ arrow (row 4) while anchored at bottom (first click scrolls off trailing blank spacer row)
      instAgent.stdin.write("\x1b[<0;95;4M");
      await sleep(25);
      const afterOneUpArrow = stripAnsi(instAgent.lastFrame() ?? "");
      assert.match(afterOneUpArrow, /TranscriptLine32/);
      instAgent.stdin.write("\x1b[<0;95;4M");
      await sleep(25);
      const afterTwoUpArrows = stripAnsi(instAgent.lastFrame() ?? "");
      assert.doesNotMatch(afterTwoUpArrows, /TranscriptLine40/);
    } finally {
      instAgent.unmount();
    }

    // InstancesHome scrollbar drag test (>15 sessions) must scroll list without opening a session
    const manySessions: Session[] = Array.from({ length: 24 }, (_, i) => ({
      session_id: `ses_${String(i + 1).padStart(2, "0")}`,
      title: `Instance ${String(i + 1).padStart(2, "0")}`,
      agent_name: "aid",
      workspace_root: "/workspace/aid",
      policy_profile: "default-strict",
      state_json: "{}",
      active_model: "auto",
      status: "idle",
      created_at_ns: nowNs - (i + 1) * 1_000_000_000,
      updated_at_ns: nowNs - (i + 1) * 1_000_000_000,
      last_prompt: `Prompt ${i + 1}`,
    }));
    const opened: string[] = [];
    const instHome = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: manySessions,
        initialRoute: { page: "home" },
        socketPath: sampleHealth.control_socket,
        onOpenSession: (id) => opened.push(id),
      }),
    );
    try {
      const tty = instHome.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 96, configurable: true });
      Object.defineProperty(tty, "rows", { value: 24, configurable: true });
      tty.emit("resize");
      await sleep(30);

      const topFrame = stripAnsi(instHome.lastFrame() ?? "");
      assert.match(topFrame, /Instance 01/);
      assert.doesNotMatch(topFrame, /Instance 24/);

      // At 96x24: railCol=95, showHero=true (heroOverhead=4), tableDataStartRow=10, listRows=14 (rows 10..23, track 11..22)
      instHome.stdin.write("\x1b[<0;95;12M\x1b[<32;95;22M\x1b[<0;95;22m");
      await sleep(35);
      const bottomFrame = stripAnsi(instHome.lastFrame() ?? "");
      assert.match(bottomFrame, /Instance 24/);
      assert.doesNotMatch(bottomFrame, /Instance 01/);
      assert.deepEqual(opened, []);
    } finally {
      instHome.unmount();
    }
  });
});

describe("ProxyInspector TraceDetailModal", () => {
  it("opens scrubbed request/response modal on Enter, scrolls, cycles Tab sections, preserves selection on Esc, respects filter Enter, and adapts to 80x24/120x36", async () => {
    const reqObj: Record<string, string> = {
      authorization: "[REDACTED:bearer_token:1]",
    };
    const respObj: Record<string, string> = {
      status: "ok",
    };
    for (let i = 1; i <= 18; i++) {
      reqObj[`req_line_${String(i).padStart(2, "0")}`] = `request-value-${i}`;
      respObj[`resp_line_${String(i).padStart(2, "0")}`] = `response-value-${i}`;
    }
    const richDetails: Record<string, ProxyTraceDetail> = {
      tr_1: {
        trace: sampleTraces[0]!,
        raw_tool_preview: "<tool_call>{'name':'fs.read'}</tool_call>",
        repaired_tool_preview: '{"id":"call_0","name":"fs.read","arguments":{}}',
        request_preview: JSON.stringify(reqObj),
        response_preview: JSON.stringify(respObj),
      },
      tr_2: {
        trace: sampleTraces[1]!,
        raw_tool_preview: "",
        repaired_tool_preview: "",
        request_preview: JSON.stringify({ model: "gemini-flash", api_key: "[REDACTED:api_key:1]" }),
        response_preview: JSON.stringify({ reply: "second-trace-response" }),
      },
    };

    const Harness = () => {
      const [selId, setSelId] = React.useState("tr_1");
      return React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        traces: sampleTraces,
        selectedTraceDetail: richDetails[selId] ?? null,
        models: sampleModels,
        initialRoute: { page: "proxy" },
        socketPath: sampleHealth.control_socket,
        onSelectTrace: (id) => setSelId(id),
      });
    };

    const inst = render(React.createElement(Harness));
    try {
      const tty = inst.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 120, configurable: true });
      Object.defineProperty(tty, "rows", { value: 36, configurable: true });
      tty.emit("resize");

      const proxyReady = await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes("claude-code"));
      assert.match(proxyReady, /claude-code/);

      // Enter opens modal showing scrubbed request_preview and response_preview.
      inst.stdin.write("\r");
      const openFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("Trace tr_1") && f.includes("[REDACTED:bearer_token:1]"),
      );
      assert.match(openFrame, /Trace tr_1/);
      assert.match(openFrame, /REQUEST/);
      assert.match(openFrame, /\[REDACTED:bearer_token:1]/);
      assert.match(openFrame, /lines 1-/);

      // Scroll down advances line counter and slice.
      inst.stdin.write("j");
      inst.stdin.write("j");
      inst.stdin.write("j");
      const scrolledFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("lines 4-"),
      );
      assert.match(scrolledFrame, /lines 4-/);

      // Tab cycles All -> Request -> Response -> All.
      inst.stdin.write("\t");
      const reqOnlyFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("req_line_01") && !f.includes("RESPONSE\n"),
      );
      assert.match(reqOnlyFrame, /req_line_01/);
      assert.doesNotMatch(reqOnlyFrame, /response-value-1/);

      inst.stdin.write("\t");
      const respOnlyFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("resp_line_01") && !f.includes("req_line_01"),
      );
      assert.match(respOnlyFrame, /resp_line_01/);
      assert.doesNotMatch(respOnlyFrame, /req_line_01/);

      // Resize down to 80x24 while open: responsive render without crash.
      Object.defineProperty(tty, "columns", { value: 80, configurable: true });
      Object.defineProperty(tty, "rows", { value: 24, configurable: true });
      tty.emit("resize");
      const narrowModal = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("Trace tr_1") && f.includes("resp_line_01"),
      );
      assert.match(narrowModal, /Trace tr_1/);

      // Esc closes modal cleanly back to Proxy table.
      inst.stdin.write("\x1b");
      const afterClose = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => !f.includes("Trace tr_1") && f.includes("tr_1") && f.includes("opencode"),
      );
      assert.match(afterClose, /tr_1/);

      // Select row 2 (tr_2), open modal, close with Esc, verify tr_2 remains selected (re-Enter opens tr_2).
      inst.stdin.write("j");
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes("tr_2"));
      inst.stdin.write("\r");
      const tr2Open = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("Trace tr_2") && f.includes("second-trace-response"),
      );
      assert.match(tr2Open, /\[REDACTED:api_key:1]/);
      inst.stdin.write("\x1b");
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => !f.includes("Trace tr_2") && f.includes("opencode"));
      inst.stdin.write("\r");
      const tr2Reopen = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("Trace tr_2"),
      );
      assert.match(tr2Reopen, /Trace tr_2/);
      inst.stdin.write("\x1b");
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => !f.includes("Trace tr_2"));

      // Filter input focused: first Enter unfocuses filter without opening modal; second Enter opens modal.
      inst.stdin.write("/");
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes("Search"));
      inst.stdin.write("claude");
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes("1 trace"));
      inst.stdin.write("\r");
      const unfocusedFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("tr_1") && f.includes("1 trace"),
      );
      assert.doesNotMatch(unfocusedFrame, /Trace tr_1/);
      inst.stdin.write("\r");
      const reopenedAfterFilter = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("Trace tr_1") && f.includes("[REDACTED:bearer_token:1]"),
      );
      assert.match(reopenedAfterFilter, /Trace tr_1/);
    } finally {
      inst.unmount();
    }
  });

  it("supports /export command, command palette entry, and Settings Tab 4 sandbox driver + docker image editing", async () => {
    const exports: Array<[string | undefined, string]> = [];
    const savedDaemon: UpdateConfigRequest[] = [];
    const baseCfg: ConfigResponse = {
      config_path: "/tmp/aid-cfg.yaml",
      writable: true,
      proxy_listen: "127.0.0.1:4000",
      guardrails: {
        secret_mode: "redact",
        reversible_memory_map: true,
        max_repair_buffer_bytes: 262144,
        tag_lookahead_bytes: 32,
        retry_on_malformed_tool: true,
      },
      sandbox: {
        mode: "strict",
        driver: "bwrap",
        bwrap_path: "/usr/bin/bwrap",
        allow_network: false,
      },
      budgets: {
        per_session_usd: 2,
        daily_usd: 15,
        monthly_usd: 120,
        per_session_max_tokens: 500000,
        on_exceed: "deny_cloud_allow_local",
      },
      mcp_servers: [],
      lane_count: 1,
      route_count: 1,
      policy_rule_count: 4,
    };

    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        models: sampleModels,
        initialRoute: { page: "agent", sessionId: "ses_run" },
        daemonConfig: baseCfg,
        socketPath: sampleHealth.control_socket,
        onExportSession: (sid, p) => exports.push([sid, p]),
        onSaveDaemonConfig: (patch) => savedDaemon.push(patch),
      }),
    );
    try {
      const tty = inst.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 120, configurable: true });
      Object.defineProperty(tty, "rows", { value: 30, configurable: true });
      tty.emit("resize");
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes("ses_run"));

      // /export and /export /tmp/out.json
      inst.stdin.write("/export");
      await sleep(15);
      inst.stdin.write("\r");
      await waitForFrame(() => inst.lastFrame() ?? "", () => exports.length >= 1);
      inst.stdin.write("/export /tmp/out.json");
      await sleep(15);
      inst.stdin.write("\r");
      await waitForFrame(() => inst.lastFrame() ?? "", () => exports.length >= 2);
      assert.deepEqual(exports, [
        ["ses_run", ""],
        ["ses_run", "/tmp/out.json"],
      ]);

      // Command palette includes Export session JSON (filter to bring into view)
      inst.stdin.write("\x1bp"); // Alt+P
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes("Commands"));
      inst.stdin.write("export");
      const paletteFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("Export session JSON"),
      );
      assert.match(paletteFrame, /Export session JSON/);
      inst.stdin.write("\x1b");
      await sleep(20);

      // Open Settings directly to Daemon Config tab
      inst.stdin.write("/config daemon");
      await sleep(15);
      inst.stdin.write("\r");
      await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("4 Daemon Config") && f.includes("Sandbox driver"),
      );

      // Move to row 4 (Sandbox driver) and cycle bwrap -> docker
      for (let i = 0; i < 4; i++) {
        inst.stdin.write("\x1b[B");
        await sleep(10);
      }
      inst.stdin.write("l");
      await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("Sandbox driver") && f.includes("docker"),
      );

      // Move to row 5 (Docker image), press Enter to edit, test invalid leading '-' and whitespace
      inst.stdin.write("\x1b[B");
      await sleep(15);
      inst.stdin.write("\r");
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes("Enter apply"));

      inst.stdin.write("-bad");
      await sleep(10);
      inst.stdin.write("\r");
      const dashErrFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("must not start with '-'"),
      );
      assert.match(dashErrFrame, /must not start with '-'/);

      // Clear with Ctrl+U, test whitespace error
      inst.stdin.write("\x15");
      await sleep(10);
      inst.stdin.write("bad image");
      await sleep(10);
      inst.stdin.write("\r");
      const wsErrFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("must not contain whitespace"),
      );
      assert.match(wsErrFrame, /must not contain whitespace/);

      // Esc cancels edit without closing Settings
      inst.stdin.write("\x1b");
      const afterCancelFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("4 Daemon Config") && f.includes("Enter edit image"),
      );
      assert.match(afterCancelFrame, /4 Daemon Config/);
      assert.doesNotMatch(afterCancelFrame, /must not contain whitespace/);

      // Re-open edit, type alpine:3.21 (digits 3, 2, 1 MUST NOT switch tabs!), Enter, then Ctrl+Enter to save
      inst.stdin.write("\r");
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes("Enter apply"));
      inst.stdin.write("alpine:3.21");
      const typedFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("alpine:3.21") && f.includes("Enter apply"),
      );
      assert.match(typedFrame, /alpine:3\.21/);
      assert.match(typedFrame, /Docker image/);
      inst.stdin.write("\r");
      await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("alpine:3.21") && f.includes("Enter edit image"),
      );

      inst.stdin.write("\x1b[13;5u"); // Ctrl+Enter save & reload
      await waitForFrame(() => inst.lastFrame() ?? "", () => savedDaemon.length >= 1);
      assert.equal(savedDaemon[0]?.sandbox?.driver, "docker");
      assert.equal(savedDaemon[0]?.sandbox?.docker_image, "alpine:3.21");
    } finally {
      inst.unmount();
    }
  });

  it("renders web_search/web_fetch turns and configures web_search in SettingsDialog", async () => {
    const nowMs = Date.now();
    const turns = [
      { id: "u1", role: "user" as const, text: "Look up bazel docs", createdAtMs: nowMs },
      {
        id: "tc_ws",
        role: "tool" as const,
        text: 'web_search [network] {"query":"bazel bzlmod"}',
        toolName: "web_search",
        toolArgs: '{"query":"bazel bzlmod"}',
        createdAtMs: nowMs + 100,
      },
      {
        id: "tr_ws",
        role: "tool" as const,
        text: 'web_search -> ok: {"results":[{"title":"Bazel"}]}',
        toolName: "web_search",
        toolStatus: "ok",
        createdAtMs: nowMs + 200,
      },
      {
        id: "tc_wf",
        role: "tool" as const,
        text: 'web_fetch [network] {"url":"https://bazel.build/docs"}',
        toolName: "web_fetch",
        toolArgs: '{"url":"https://bazel.build/docs"}',
        createdAtMs: nowMs + 300,
      },
      {
        id: "tr_wf",
        role: "tool" as const,
        text: 'web_fetch -> ok: {"status_code":200}',
        toolName: "web_fetch",
        toolStatus: "ok",
        createdAtMs: nowMs + 400,
      },
    ];
    const baseCfg: ConfigResponse = {
      config_path: "/tmp/aid/config.yaml",
      writable: true,
      proxy_listen: "127.0.0.1:4000",
      guardrails: {
        secret_mode: "redact",
        reversible_memory_map: true,
        max_repair_buffer_bytes: 262144,
        tag_lookahead_bytes: 32,
        retry_on_malformed_tool: true,
      },
      sandbox: {
        mode: "strict",
        driver: "bwrap",
        bwrap_path: "/usr/bin/bwrap",
        allow_network: false,
      },
      web_search: {
        enabled: false,
        max_results: 8,
        timeout_ms: 10000,
        fetch_max_bytes: 131072,
      },
      budgets: {
        per_session_usd: 2,
        daily_usd: 15,
        monthly_usd: 120,
        per_session_max_tokens: 500000,
        on_exceed: "deny_cloud_allow_local",
      },
      mcp_servers: [],
      lane_count: 1,
      route_count: 1,
      policy_rule_count: 0,
    };
    const savedDaemon: UpdateConfigRequest[] = [];
    const inst = render(
      React.createElement(App, {
        health: sampleHealth,
        sessions: sampleSessions,
        turns,
        initialTranscriptMode: "expanded",
        daemonConfig: baseCfg,
        initialRoute: { page: "agent", sessionId: "ses_run" },
        socketPath: sampleHealth.control_socket,
        onSaveDaemonConfig: (patch) => savedDaemon.push(patch),
      }),
    );
    try {
      const tty = inst.stdout as unknown as { emit: (ev: string) => void };
      Object.defineProperty(tty, "columns", { value: 124, configurable: true });
      Object.defineProperty(tty, "rows", { value: 44, configurable: true });
      tty.emit("resize");
      const txFrame = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("WebSearch") && f.includes("WebFetch"),
      );
      assert.match(txFrame, /WebSearch/);
      assert.match(txFrame, /bazel bzlmod/);
      assert.match(txFrame, /WebFetch/);
      assert.match(txFrame, /https:\/\/bazel\.build\/docs/);

      // Open Settings directly to Daemon Config tab.
      inst.stdin.write("/config daemon");
      await sleep(15);
      inst.stdin.write("\r");
      await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("4 Daemon Config") && f.includes("Web search"),
      );

      // Move to row 11 (Web search) and toggle on (defaults provider to brave).
      for (let i = 0; i < 11; i++) {
        inst.stdin.write("\x1b[B");
        await sleep(10);
      }
      inst.stdin.write(" ");
      await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("Web search") && f.includes("brave"),
      );

      // Move to row 12 (Search provider) and cycle brave -> tavily -> searxng.
      inst.stdin.write("\x1b[B");
      await sleep(10);
      inst.stdin.write("l");
      await sleep(10);
      inst.stdin.write("l");
      await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("Search provider") && f.includes("searxng"),
      );

      // Move to row 13 (Search URL), test invalid URL, then type http://127.0.0.1:8888 (digits MUST NOT switch tabs!).
      inst.stdin.write("\x1b[B");
      await sleep(10);
      inst.stdin.write("\r");
      await waitForFrame(() => inst.lastFrame() ?? "", (f) => f.includes("Enter apply"));
      inst.stdin.write("ftp://bad");
      await sleep(10);
      inst.stdin.write("\r");
      const urlErr = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("must start with http:// or https://"),
      );
      assert.match(urlErr, /must start with http:\/\/ or https:\/\//);

      inst.stdin.write("\x15");
      await sleep(10);
      inst.stdin.write("http://127.0.0.1:8888");
      const typed = await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("http://127.0.0.1:8888") && f.includes("Enter apply"),
      );
      assert.match(typed, /Search URL/);
      inst.stdin.write("\r");
      await waitForFrame(
        () => inst.lastFrame() ?? "",
        (f) => f.includes("http://127.0.0.1:8888") && f.includes("Enter edit field"),
      );

      inst.stdin.write("\x1b[13;5u"); // Ctrl+Enter save & reload
      await waitForFrame(() => inst.lastFrame() ?? "", () => savedDaemon.length >= 1);
      assert.equal(savedDaemon[0]?.web_search?.enabled, true);
      assert.equal(savedDaemon[0]?.web_search?.provider, "searxng");
      assert.equal(savedDaemon[0]?.web_search?.base_url, "http://127.0.0.1:8888");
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
