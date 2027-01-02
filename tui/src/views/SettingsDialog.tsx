import { Box, Text, useInput } from "ink";
import React, { useEffect, useState } from "react";
import type {
  BudgetsSettings,
  ConfigResponse,
  GuardrailsSettings,
  JetBrainsCandidate,
  MCPProbeResult,
  MCPServerSpec,
  SandboxSettings,
  UpdateConfigRequest,
  WebSearchSettings,
} from "../client/uds-client.js";
import {
  DEFAULT_SAMPLING_PREFS,
  type ModelSamplingPrefs,
  type TranscriptViewMode,
} from "../client/ui-store.js";
import { isCtrlEnterKey, useRawSpecialKeys } from "./keys.js";
import type { GraphicsMode } from "./kittyGraphics.js";
import { isMouseSequence, stripMouseSequences } from "./mouse.js";
import { truncateText, useTheme, type IconStyle, type ThemeId } from "./theme.js";
import { AppButton } from "./ui.js";

const DEFAULT_THEME: ThemeId = "solar-forge";
const DEFAULT_ICON_STYLE: IconStyle = "plain";
const DEFAULT_GRAPHICS_MODE: GraphicsMode = "auto";

export type SettingsTab = "appearance" | "model" | "mcp" | "daemon";

const THEME_OPTIONS: Array<{ id: ThemeId; label: string }> = [
  { id: "solar-forge", label: "Solar Forge" },
  { id: "ollie", label: "Ollie" },
];

const ICON_OPTIONS: Array<{ id: IconStyle; label: string }> = [
  { id: "plain", label: "Plain" },
  { id: "nerd", label: "Nerd Font" },
];

const GRAPHICS_OPTIONS: Array<{ id: GraphicsMode; label: string }> = [
  { id: "auto", label: "Auto" },
  { id: "on", label: "On" },
  { id: "off", label: "Off" },
];

const TRANSCRIPT_OPTIONS: Array<{ id: TranscriptViewMode; label: string }> = [
  { id: "compact", label: "Compact" },
  { id: "expanded", label: "Expanded" },
];

const SECRET_MODES: Array<GuardrailsSettings["secret_mode"]> = ["redact", "block", "warn"];
const SANDBOX_MODES: Array<SandboxSettings["mode"]> = ["strict", "policy-only"];
const SANDBOX_DRIVERS: Array<"bwrap" | "docker"> = ["bwrap", "docker"];
const WEB_SEARCH_PROVIDERS: Array<NonNullable<WebSearchSettings["provider"]>> = [
  "searxng",
  "brave",
  "tavily",
];
const BUDGET_ACTIONS: Array<BudgetsSettings["on_exceed"]> = [
  "deny_cloud_allow_local",
  "deny",
  "warn",
];
const MCP_TRANSPORTS: Array<"streamable_http" | "sse" | "stdio"> = [
  "streamable_http",
  "sse",
  "stdio",
];
const MCP_POLICIES: Array<"ask_user" | "allow" | "deny"> = ["ask_user", "allow", "deny"];

interface NumericRowSpec {
  key: keyof Omit<ModelSamplingPrefs, "autoCompact" | "seed">;
  label: string;
  start: number;
  step: number;
  min: number;
  max: number;
  integer?: boolean;
  percent?: boolean;
  required?: boolean;
}

const MODEL_NUMERIC_ROWS: NumericRowSpec[] = [
  { key: "compactThreshold", label: "Compact at", start: 0.75, step: 0.05, min: 0.4, max: 0.95, percent: true, required: true },
  { key: "temperature", label: "Temperature", start: 0.7, step: 0.05, min: 0, max: 2 },
  { key: "topP", label: "Top-P", start: 0.9, step: 0.05, min: 0.05, max: 1 },
  { key: "topK", label: "Top-K", start: 40, step: 5, min: 0, max: 200, integer: true },
  { key: "minP", label: "Min-P", start: 0.05, step: 0.01, min: 0, max: 1 },
  { key: "repeatPenalty", label: "Repeat penalty", start: 1.1, step: 0.05, min: 0.5, max: 2 },
  { key: "presencePenalty", label: "Presence pen.", start: 0, step: 0.1, min: -2, max: 2 },
  { key: "frequencyPenalty", label: "Frequency pen.", start: 0, step: 0.1, min: -2, max: 2 },
  { key: "maxTokens", label: "Max tokens", start: 2048, step: 256, min: 128, max: 32768, integer: true },
];

const MODEL_KEEP_IDX = 1 + MODEL_NUMERIC_ROWS.length; // 10
const MODEL_CANCEL_IDX = MODEL_KEEP_IDX + 1; // 11
const MODEL_FOCUS_COUNT = MODEL_CANCEL_IDX + 1; // 12

const DAEMON_KEEP_IDX = 15;
const DAEMON_CANCEL_IDX = 16;
const DAEMON_FOCUS_COUNT = 17;

type DaemonTextField = "docker_image" | "web_base_url" | "web_api_key_env";

interface DaemonDraft {
  guardrails: GuardrailsSettings;
  sandbox: SandboxSettings;
  web_search: WebSearchSettings;
  budgets: BudgetsSettings;
}

function validateDockerImageInput(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  if (trimmed.startsWith("-")) return "Docker image must not start with '-'";
  if (/\s/.test(trimmed)) return "Docker image must not contain whitespace";
  if (/[\x00-\x1f\x7f]/.test(trimmed)) return "Docker image must not contain control characters";
  return null;
}

function validateWebBaseURLInput(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  if (/[\s\x00-\x1f\x7f]/.test(trimmed)) return "Search URL must not contain whitespace or control chars";
  try {
    const u = new URL(trimmed);
    if (u.protocol !== "http:" && u.protocol !== "https:") {
      return "Search URL must start with http:// or https://";
    }
    if (!u.host) return "Search URL host is required";
    if (u.username || u.password) return "Search URL must not include userinfo";
  } catch {
    return "Search URL must be a valid http:// or https:// URL";
  }
  return null;
}

function validateWebAPIKeyEnvInput(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(trimmed)) {
    return "Env var name must match [A-Za-z_][A-Za-z0-9_]*";
  }
  return null;
}

function defaultDaemonDraft(cfg?: ConfigResponse | null): DaemonDraft {
  return {
    guardrails: cfg?.guardrails
      ? { ...cfg.guardrails }
      : {
          secret_mode: "redact",
          reversible_memory_map: true,
          max_repair_buffer_bytes: 262144,
          tag_lookahead_bytes: 32,
          retry_on_malformed_tool: true,
        },
    sandbox: cfg?.sandbox
      ? {
          ...cfg.sandbox,
          driver: cfg.sandbox.driver ?? "bwrap",
          docker_image: cfg.sandbox.docker_image ?? "",
        }
      : {
          mode: "strict",
          driver: "bwrap",
          bwrap_path: "/usr/bin/bwrap",
          docker_image: "",
          allow_network: false,
        },
    web_search: cfg?.web_search
      ? {
          ...cfg.web_search,
          base_url: cfg.web_search.base_url ?? "",
          api_key_env: cfg.web_search.api_key_env ?? "",
        }
      : {
          enabled: false,
          base_url: "",
          api_key_env: "",
          max_results: 8,
          timeout_ms: 10000,
          fetch_max_bytes: 131072,
        },
    budgets: cfg?.budgets
      ? { ...cfg.budgets }
      : {
          per_session_usd: 2,
          daily_usd: 15,
          monthly_usd: 120,
          per_session_max_tokens: 500000,
          on_exceed: "deny_cloud_allow_local",
        },
  };
}

function daemonDraftEqual(a: DaemonDraft, b: DaemonDraft): boolean {
  return (
    a.guardrails.secret_mode === b.guardrails.secret_mode &&
    a.guardrails.reversible_memory_map === b.guardrails.reversible_memory_map &&
    a.guardrails.retry_on_malformed_tool === b.guardrails.retry_on_malformed_tool &&
    a.sandbox.mode === b.sandbox.mode &&
    (a.sandbox.driver ?? "bwrap") === (b.sandbox.driver ?? "bwrap") &&
    (a.sandbox.docker_image ?? "") === (b.sandbox.docker_image ?? "") &&
    a.sandbox.allow_network === b.sandbox.allow_network &&
    a.web_search.enabled === b.web_search.enabled &&
    (a.web_search.provider ?? "") === (b.web_search.provider ?? "") &&
    (a.web_search.base_url ?? "") === (b.web_search.base_url ?? "") &&
    (a.web_search.api_key_env ?? "") === (b.web_search.api_key_env ?? "") &&
    a.web_search.max_results === b.web_search.max_results &&
    a.web_search.timeout_ms === b.web_search.timeout_ms &&
    a.web_search.fetch_max_bytes === b.web_search.fetch_max_bytes &&
    a.budgets.on_exceed === b.budgets.on_exceed &&
    a.budgets.per_session_usd === b.budgets.per_session_usd &&
    a.budgets.daily_usd === b.budgets.daily_usd &&
    a.budgets.monthly_usd === b.budgets.monthly_usd
  );
}

function formatRowValue(spec: NumericRowSpec, value: number | undefined): string {
  if (value === undefined) return "default";
  if (spec.percent) return `${Math.round(value * 100)}%`;
  if (spec.integer) return String(Math.round(value));
  return value.toFixed(2);
}

function stepRowValue(spec: NumericRowSpec, current: number | undefined, dir: -1 | 1): number {
  const base = current === undefined ? spec.start : current + dir * spec.step;
  const clamped = Math.max(spec.min, Math.min(spec.max, base));
  return spec.integer ? Math.round(clamped) : Number(clamped.toFixed(2));
}

function samplingEqual(a: ModelSamplingPrefs, b: ModelSamplingPrefs): boolean {
  return (
    a.autoCompact === b.autoCompact &&
    a.compactThreshold === b.compactThreshold &&
    a.temperature === b.temperature &&
    a.topP === b.topP &&
    a.topK === b.topK &&
    a.minP === b.minP &&
    a.repeatPenalty === b.repeatPenalty &&
    a.presencePenalty === b.presencePenalty &&
    a.frequencyPenalty === b.frequencyPenalty &&
    a.maxTokens === b.maxTokens &&
    a.seed === b.seed
  );
}

function cycleItem<T>(list: readonly T[], current: T, dir: -1 | 1): T {
  const idx = list.indexOf(current);
  const start = idx >= 0 ? idx : 0;
  return list[(start + dir + list.length) % list.length]!;
}

export interface SettingsDialogProps {
  initialTheme: ThemeId;
  initialIconStyle: IconStyle;
  initialGraphicsMode?: GraphicsMode;
  initialTranscriptMode?: TranscriptViewMode;
  initialSampling?: ModelSamplingPrefs;
  initialTab?: SettingsTab;
  daemonConfig?: ConfigResponse | null;
  mcpProbes?: Record<string, MCPProbeResult>;
  jetbrainsCandidates?: JetBrainsCandidate[];
  jetbrainsDiscovering?: boolean;
  graphicsReason?: string;
  maxWidth?: number;
  isActive: boolean;
  onPreview: (
    theme: ThemeId,
    iconStyle: IconStyle,
    graphicsMode: GraphicsMode,
    sampling: ModelSamplingPrefs,
    transcriptMode?: TranscriptViewMode,
  ) => void;
  onKeep: (
    theme: ThemeId,
    iconStyle: IconStyle,
    graphicsMode: GraphicsMode,
    sampling: ModelSamplingPrefs,
    transcriptMode?: TranscriptViewMode,
  ) => void;
  onCancel: (
    theme: ThemeId,
    iconStyle: IconStyle,
    graphicsMode: GraphicsMode,
    sampling: ModelSamplingPrefs,
    transcriptMode?: TranscriptViewMode,
  ) => void;
  onSaveDaemonConfig?: (patch: UpdateConfigRequest) => void;
  onUpsertMCPServer?: (spec: MCPServerSpec) => void;
  onDeleteMCPServer?: (name: string) => void;
  onTestMCPServer?: (name: string) => void;
  onDiscoverJetBrains?: () => void;
  onConnectJetBrains?: (candidate?: JetBrainsCandidate) => void;
}

interface AddMCPFormState {
  name: string;
  transport: "streamable_http" | "sse" | "stdio";
  target: string;
  args: string;
  policy: "ask_user" | "allow" | "deny";
  fieldIdx: number; // 0..4
  error: string;
}

const EMPTY_ADD_FORM: AddMCPFormState = {
  name: "",
  transport: "streamable_http",
  target: "",
  args: "",
  policy: "ask_user",
  fieldIdx: 0,
  error: "",
};

export function SettingsDialog({
  initialTheme,
  initialIconStyle,
  initialGraphicsMode = DEFAULT_GRAPHICS_MODE,
  initialTranscriptMode = "compact",
  initialSampling = DEFAULT_SAMPLING_PREFS,
  initialTab = "appearance",
  daemonConfig = null,
  mcpProbes = {},
  jetbrainsCandidates = [],
  jetbrainsDiscovering = false,
  graphicsReason = "",
  maxWidth = 84,
  isActive,
  onPreview,
  onKeep,
  onCancel,
  onSaveDaemonConfig,
  onUpsertMCPServer,
  onDeleteMCPServer,
  onTestMCPServer,
  onDiscoverJetBrains,
  onConnectJetBrains,
}: SettingsDialogProps): React.ReactElement {
  const th = useTheme();
  const boxWidth = Math.max(44, Math.min(84, maxWidth - 4));
  const stacked = boxWidth < 64;
  const contentWidth = stacked ? boxWidth - 6 : boxWidth - 31;

  const [baselineTheme] = useState<ThemeId>(initialTheme);
  const [baselineIcons] = useState<IconStyle>(initialIconStyle);
  const [baselineGraphics] = useState<GraphicsMode>(initialGraphicsMode);
  const [baselineTranscriptMode] = useState<TranscriptViewMode>(initialTranscriptMode);
  const [baselineSampling] = useState<ModelSamplingPrefs>({ ...initialSampling });
  const [baselineDaemon, setBaselineDaemon] = useState<DaemonDraft>(() =>
    defaultDaemonDraft(daemonConfig),
  );

  const [draftTheme, setDraftTheme] = useState<ThemeId>(initialTheme);
  const [draftIcons, setDraftIcons] = useState<IconStyle>(initialIconStyle);
  const [draftGraphics, setDraftGraphics] = useState<GraphicsMode>(initialGraphicsMode);
  const [draftTranscriptMode, setDraftTranscriptMode] = useState<TranscriptViewMode>(initialTranscriptMode);
  const [draftSampling, setDraftSampling] = useState<ModelSamplingPrefs>({ ...initialSampling });
  const [draftDaemon, setDraftDaemon] = useState<DaemonDraft>(() =>
    defaultDaemonDraft(daemonConfig),
  );

  const [tab, setTab] = useState<SettingsTab>(initialTab);
  const [focusIdx, setFocusIdx] = useState(0);
  const [mcpIdx, setMcpIdx] = useState(0);
  const [addForm, setAddForm] = useState<AddMCPFormState | null>(null);
  const [daemonTextEdit, setDaemonTextEdit] = useState<{
    field: DaemonTextField;
    value: string;
    error: string;
  } | null>(null);

  const daemonDirty = !daemonDraftEqual(draftDaemon, baselineDaemon);
  const appearanceDirty =
    draftTheme !== baselineTheme ||
    draftIcons !== baselineIcons ||
    draftGraphics !== baselineGraphics ||
    draftTranscriptMode !== baselineTranscriptMode;
  const modelDirty = !samplingEqual(draftSampling, baselineSampling);

  useEffect(() => {
    if (daemonConfig && !daemonDirty) {
      const next = defaultDaemonDraft(daemonConfig);
      setBaselineDaemon(next);
      setDraftDaemon(next);
    }
  }, [daemonConfig, daemonDirty]);

  const servers = daemonConfig?.mcp_servers ?? [];
  const clampedMcpIdx = servers.length === 0 ? 0 : Math.min(mcpIdx, servers.length - 1);

  const setThemeWithPreview = (next: ThemeId) => {
    setDraftTheme(next);
    onPreview(next, draftIcons, draftGraphics, draftSampling, draftTranscriptMode);
  };

  const setIconsWithPreview = (next: IconStyle) => {
    setDraftIcons(next);
    onPreview(draftTheme, next, draftGraphics, draftSampling, draftTranscriptMode);
  };

  const setGraphicsWithPreview = (next: GraphicsMode) => {
    setDraftGraphics(next);
    onPreview(draftTheme, draftIcons, next, draftSampling, draftTranscriptMode);
  };

  const setTranscriptModeWithPreview = (next: TranscriptViewMode) => {
    setDraftTranscriptMode(next);
    onPreview(draftTheme, draftIcons, draftGraphics, draftSampling, next);
  };

  const switchTab = (next: SettingsTab) => {
    setAddForm(null);
    setDaemonTextEdit(null);
    setTab(next);
    setFocusIdx(0);
  };

  const applyDaemonTextEdit = (state: { field: DaemonTextField; value: string; error: string }) => {
    const err =
      state.field === "docker_image"
        ? validateDockerImageInput(state.value)
        : state.field === "web_base_url"
          ? validateWebBaseURLInput(state.value)
          : validateWebAPIKeyEnvInput(state.value);
    if (err) {
      setDaemonTextEdit({ ...state, error: err });
      return;
    }
    const trimmed = state.value.trim();
    if (state.field === "docker_image") {
      setDraftDaemon((prev) => ({
        ...prev,
        sandbox: { ...prev.sandbox, docker_image: trimmed || undefined },
      }));
    } else if (state.field === "web_base_url") {
      setDraftDaemon((prev) => ({
        ...prev,
        web_search: { ...prev.web_search, base_url: trimmed },
      }));
    } else {
      setDraftDaemon((prev) => ({
        ...prev,
        web_search: { ...prev.web_search, api_key_env: trimmed },
      }));
    }
    setDaemonTextEdit(null);
  };

  const commitAll = () => {
    if (daemonDirty && onSaveDaemonConfig) {
      onSaveDaemonConfig({
        guardrails: draftDaemon.guardrails,
        sandbox: {
          ...draftDaemon.sandbox,
          driver: draftDaemon.sandbox.driver ?? "bwrap",
          docker_image: draftDaemon.sandbox.docker_image?.trim() || undefined,
        },
        web_search: {
          ...draftDaemon.web_search,
          provider: draftDaemon.web_search.provider || undefined,
          base_url: draftDaemon.web_search.base_url?.trim() ?? "",
          api_key_env: draftDaemon.web_search.api_key_env?.trim() ?? "",
        },
        budgets: draftDaemon.budgets,
      });
    }
    onKeep(draftTheme, draftIcons, draftGraphics, draftSampling, draftTranscriptMode);
  };

  const submitAddForm = (form: AddMCPFormState) => {
    const cleanName = form.name.trim();
    const cleanTarget = form.target.trim();
    if (!/^[a-zA-Z0-9_-]+$/.test(cleanName)) {
      setAddForm({ ...form, error: "Name must match [a-zA-Z0-9_-]+" });
      return;
    }
    if (!cleanTarget) {
      setAddForm({
        ...form,
        error: form.transport === "stdio" ? "Command is required" : "URL is required",
      });
      return;
    }
    if (
      form.transport !== "stdio" &&
      !cleanTarget.startsWith("http://") &&
      !cleanTarget.startsWith("https://")
    ) {
      setAddForm({ ...form, error: "URL must start with http:// or https://" });
      return;
    }
    const spec: MCPServerSpec =
      form.transport === "stdio"
        ? {
            name: cleanName,
            enabled: true,
            transport: "stdio",
            command: cleanTarget,
            args: form.args.trim() ? form.args.trim().split(/\s+/) : undefined,
            tool_policy: form.policy,
          }
        : {
            name: cleanName,
            enabled: true,
            transport: form.transport,
            url: cleanTarget,
            tool_policy: form.policy,
          };
    onUpsertMCPServer?.(spec);
    setAddForm(null);
  };

  useRawSpecialKeys({
    isActive,
    onCtrlEnter: () => {
      if (addForm) {
        submitAddForm(addForm);
        return;
      }
      if (daemonTextEdit) {
        applyDaemonTextEdit(daemonTextEdit);
        return;
      }
      commitAll();
    },
  });

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;

      // Inline Add MCP Server form captures ALL keys (including 1..4 for ports/IPs)
      if (addForm) {
        if (key.escape) {
          setAddForm(null);
          return;
        }
        if (isCtrlEnterKey(input, key)) {
          submitAddForm(addForm);
          return;
        }
        if (key.tab && key.shift) {
          setAddForm({ ...addForm, fieldIdx: (addForm.fieldIdx + 4) % 5 });
          return;
        }
        if (key.tab || key.return || key.downArrow) {
          if (key.return && addForm.fieldIdx === 4) {
            submitAddForm(addForm);
            return;
          }
          setAddForm({ ...addForm, fieldIdx: (addForm.fieldIdx + 1) % 5 });
          return;
        }
        if (key.upArrow) {
          setAddForm({ ...addForm, fieldIdx: (addForm.fieldIdx + 4) % 5 });
          return;
        }
        if (addForm.fieldIdx === 1) {
          if (key.rightArrow || input === "l" || input === " ") {
            setAddForm({ ...addForm, transport: cycleItem(MCP_TRANSPORTS, addForm.transport, 1), error: "" });
          } else if (key.leftArrow || input === "h") {
            setAddForm({ ...addForm, transport: cycleItem(MCP_TRANSPORTS, addForm.transport, -1), error: "" });
          }
          return;
        }
        if (addForm.fieldIdx === 4) {
          if (key.rightArrow || input === "l" || input === " ") {
            setAddForm({ ...addForm, policy: cycleItem(MCP_POLICIES, addForm.policy, 1), error: "" });
          } else if (key.leftArrow || input === "h") {
            setAddForm({ ...addForm, policy: cycleItem(MCP_POLICIES, addForm.policy, -1), error: "" });
          }
          return;
        }
        const fieldKey = addForm.fieldIdx === 0 ? "name" : addForm.fieldIdx === 2 ? "target" : "args";
        if (key.backspace || key.delete) {
          setAddForm({ ...addForm, [fieldKey]: addForm[fieldKey].slice(0, -1), error: "" });
          return;
        }
        if (input && !key.ctrl && !key.meta) {
          const clean = stripMouseSequences(input).replace(/[\r\n]/g, "");
          if (clean) {
            setAddForm({ ...addForm, [fieldKey]: addForm[fieldKey] + clean, error: "" });
          }
        }
        return;
      }

      if (daemonTextEdit) {
        if (key.escape) {
          setDaemonTextEdit(null);
          return;
        }
        if (isCtrlEnterKey(input, key) || key.return) {
          applyDaemonTextEdit(daemonTextEdit);
          return;
        }
        if (key.ctrl && input === "u") {
          setDaemonTextEdit({ ...daemonTextEdit, value: "", error: "" });
          return;
        }
        if (key.backspace || key.delete) {
          setDaemonTextEdit({ ...daemonTextEdit, value: daemonTextEdit.value.slice(0, -1), error: "" });
          return;
        }
        if (input && !key.ctrl && !key.meta) {
          const clean = stripMouseSequences(input).replace(/[\r\n]/g, "");
          if (clean) {
            setDaemonTextEdit({ ...daemonTextEdit, value: daemonTextEdit.value + clean, error: "" });
          }
        }
        return;
      }

      if (key.escape) {
        onCancel(baselineTheme, baselineIcons, baselineGraphics, baselineSampling, baselineTranscriptMode);
        return;
      }
      if (isCtrlEnterKey(input, key)) {
        commitAll();
        return;
      }
      if (key.return) {
        if (tab === "daemon") {
          if (focusIdx === 5) {
            setDaemonTextEdit({ field: "docker_image", value: draftDaemon.sandbox.docker_image ?? "", error: "" });
          } else if (focusIdx === 13) {
            setDaemonTextEdit({ field: "web_base_url", value: draftDaemon.web_search.base_url ?? "", error: "" });
          } else if (focusIdx === 14) {
            setDaemonTextEdit({ field: "web_api_key_env", value: draftDaemon.web_search.api_key_env ?? "", error: "" });
          }
        }
        return;
      }
      if (input === "1") {
        switchTab("appearance");
        return;
      }
      if (input === "2") {
        switchTab("model");
        return;
      }
      if (input === "3") {
        switchTab("mcp");
        return;
      }
      if (input === "4") {
        switchTab("daemon");
        return;
      }

      if (tab === "appearance") {
        if (key.tab && key.shift) {
          setFocusIdx((f) => (f + 5) % 6);
          return;
        }
        if (key.tab) {
          setFocusIdx((f) => (f + 1) % 6);
          return;
        }
        if (focusIdx === 0) {
          const cur = THEME_OPTIONS.findIndex((t) => t.id === draftTheme);
          if (key.downArrow || input === "j") {
            setThemeWithPreview(THEME_OPTIONS[(cur + 1) % THEME_OPTIONS.length]!.id);
          } else if (key.upArrow || input === "k") {
            setThemeWithPreview(THEME_OPTIONS[(cur - 1 + THEME_OPTIONS.length) % THEME_OPTIONS.length]!.id);
          }
          return;
        }
        if (focusIdx === 1) {
          const cur = ICON_OPTIONS.findIndex((o) => o.id === draftIcons);
          if (key.rightArrow || key.downArrow || input === "l") {
            setIconsWithPreview(ICON_OPTIONS[(cur + 1) % ICON_OPTIONS.length]!.id);
          } else if (key.leftArrow || key.upArrow || input === "h") {
            setIconsWithPreview(ICON_OPTIONS[(cur - 1 + ICON_OPTIONS.length) % ICON_OPTIONS.length]!.id);
          }
          return;
        }
        if (focusIdx === 2) {
          const cur = GRAPHICS_OPTIONS.findIndex((o) => o.id === draftGraphics);
          if (key.rightArrow || key.downArrow || input === "l") {
            setGraphicsWithPreview(GRAPHICS_OPTIONS[(cur + 1) % GRAPHICS_OPTIONS.length]!.id);
          } else if (key.leftArrow || key.upArrow || input === "h") {
            setGraphicsWithPreview(GRAPHICS_OPTIONS[(cur - 1 + GRAPHICS_OPTIONS.length) % GRAPHICS_OPTIONS.length]!.id);
          }
          return;
        }
        if (focusIdx === 3) {
          const cur = TRANSCRIPT_OPTIONS.findIndex((o) => o.id === draftTranscriptMode);
          if (key.rightArrow || key.downArrow || input === "l" || input === " ") {
            setTranscriptModeWithPreview(TRANSCRIPT_OPTIONS[(cur + 1) % TRANSCRIPT_OPTIONS.length]!.id);
          } else if (key.leftArrow || key.upArrow || input === "h") {
            setTranscriptModeWithPreview(TRANSCRIPT_OPTIONS[(cur - 1 + TRANSCRIPT_OPTIONS.length) % TRANSCRIPT_OPTIONS.length]!.id);
          }
          return;
        }
        if (focusIdx === 4 && (input === " " || key.rightArrow)) {
          if (input === " ") commitAll();
          else setFocusIdx(5);
          return;
        }
        if (focusIdx === 5 && (input === " " || key.leftArrow)) {
          if (input === " ") onCancel(baselineTheme, baselineIcons, baselineGraphics, baselineSampling, baselineTranscriptMode);
          else setFocusIdx(4);
        }
        return;
      }

      if (tab === "model") {
        if (key.tab && key.shift) {
          setFocusIdx((f) => (f + MODEL_FOCUS_COUNT - 1) % MODEL_FOCUS_COUNT);
          return;
        }
        if (key.tab || key.downArrow || input === "j") {
          setFocusIdx((f) => (f + 1) % MODEL_FOCUS_COUNT);
          return;
        }
        if (key.upArrow || input === "k") {
          setFocusIdx((f) => (f + MODEL_FOCUS_COUNT - 1) % MODEL_FOCUS_COUNT);
          return;
        }
        if (input === "R" || input === "r") {
          setDraftSampling({ ...DEFAULT_SAMPLING_PREFS });
          return;
        }
        if (key.backspace || key.delete) {
          if (focusIdx === 0) {
            setDraftSampling((prev) => ({ ...prev, autoCompact: DEFAULT_SAMPLING_PREFS.autoCompact }));
          } else if (focusIdx >= 1 && focusIdx < MODEL_KEEP_IDX) {
            const spec = MODEL_NUMERIC_ROWS[focusIdx - 1]!;
            setDraftSampling((prev) => {
              const next = { ...prev };
              if (spec.required) next.compactThreshold = DEFAULT_SAMPLING_PREFS.compactThreshold;
              else delete next[spec.key];
              return next;
            });
          }
          return;
        }
        if (focusIdx === 0) {
          if (key.leftArrow || key.rightArrow || input === "h" || input === "l" || input === " ") {
            setDraftSampling((prev) => ({ ...prev, autoCompact: !prev.autoCompact }));
          }
          return;
        }
        if (focusIdx >= 1 && focusIdx < MODEL_KEEP_IDX) {
          const spec = MODEL_NUMERIC_ROWS[focusIdx - 1]!;
          if (key.rightArrow || input === "l") {
            setDraftSampling((prev) => ({ ...prev, [spec.key]: stepRowValue(spec, prev[spec.key], 1) }));
          } else if (key.leftArrow || input === "h") {
            setDraftSampling((prev) => ({ ...prev, [spec.key]: stepRowValue(spec, prev[spec.key], -1) }));
          }
          return;
        }
        if (focusIdx === MODEL_KEEP_IDX && (input === " " || key.rightArrow)) {
          if (input === " ") commitAll();
          else setFocusIdx(MODEL_CANCEL_IDX);
          return;
        }
        if (focusIdx === MODEL_CANCEL_IDX && (input === " " || key.leftArrow)) {
          if (input === " ") onCancel(baselineTheme, baselineIcons, baselineGraphics, baselineSampling, baselineTranscriptMode);
          else setFocusIdx(MODEL_KEEP_IDX);
        }
        return;
      }

      if (tab === "mcp") {
        if (key.downArrow || input === "j") {
          if (servers.length > 0) setMcpIdx((i) => (i + 1) % servers.length);
          return;
        }
        if (key.upArrow || input === "k") {
          if (servers.length > 0) setMcpIdx((i) => (i - 1 + servers.length) % servers.length);
          return;
        }
        if (input === "a") {
          setAddForm({ ...EMPTY_ADD_FORM });
          return;
        }
        if (input === "d") {
          onDiscoverJetBrains?.();
          return;
        }
        if (input === "J") {
          const target =
            jetbrainsCandidates.find((c) => !c.already_configured) ?? jetbrainsCandidates[0];
          onConnectJetBrains?.(target);
          return;
        }
        const selected = servers[clampedMcpIdx];
        if (!selected) return;
        if (input === "t") {
          onTestMCPServer?.(selected.name);
        } else if (input === " ") {
          onUpsertMCPServer?.({
            ...selected,
            enabled: selected.enabled === false,
          });
        } else if (input === "p") {
          const curPolicy = selected.tool_policy ?? "ask_user";
          onUpsertMCPServer?.({
            ...selected,
            tool_policy: cycleItem(MCP_POLICIES, curPolicy, 1),
          });
        } else if (input === "x" || key.delete) {
          onDeleteMCPServer?.(selected.name);
        }
        return;
      }

      // Daemon Config tab
      if (key.tab && key.shift) {
        setFocusIdx((f) => (f + DAEMON_FOCUS_COUNT - 1) % DAEMON_FOCUS_COUNT);
        return;
      }
      if (key.tab || key.downArrow || input === "j") {
        setFocusIdx((f) => (f + 1) % DAEMON_FOCUS_COUNT);
        return;
      }
      if (key.upArrow || input === "k") {
        setFocusIdx((f) => (f + DAEMON_FOCUS_COUNT - 1) % DAEMON_FOCUS_COUNT);
        return;
      }
      const dir: -1 | 1 | 0 =
        key.rightArrow || input === "l"
          ? 1
          : key.leftArrow || input === "h"
            ? -1
            : 0;
      if (focusIdx === 0 && (dir !== 0 || input === " ")) {
        const d: -1 | 1 = dir === 0 ? 1 : dir;
        setDraftDaemon((prev) => ({
          ...prev,
          guardrails: { ...prev.guardrails, secret_mode: cycleItem(SECRET_MODES, prev.guardrails.secret_mode, d) },
        }));
      } else if (focusIdx === 1 && (dir !== 0 || input === " ")) {
        setDraftDaemon((prev) => ({
          ...prev,
          guardrails: { ...prev.guardrails, reversible_memory_map: !prev.guardrails.reversible_memory_map },
        }));
      } else if (focusIdx === 2 && (dir !== 0 || input === " ")) {
        setDraftDaemon((prev) => ({
          ...prev,
          guardrails: { ...prev.guardrails, retry_on_malformed_tool: !prev.guardrails.retry_on_malformed_tool },
        }));
      } else if (focusIdx === 3 && (dir !== 0 || input === " ")) {
        const d: -1 | 1 = dir === 0 ? 1 : dir;
        setDraftDaemon((prev) => ({
          ...prev,
          sandbox: { ...prev.sandbox, mode: cycleItem(SANDBOX_MODES, prev.sandbox.mode, d) },
        }));
      } else if (focusIdx === 4 && (dir !== 0 || input === " ")) {
        const d: -1 | 1 = dir === 0 ? 1 : dir;
        setDraftDaemon((prev) => ({
          ...prev,
          sandbox: { ...prev.sandbox, driver: cycleItem(SANDBOX_DRIVERS, prev.sandbox.driver ?? "bwrap", d) },
        }));
      } else if (focusIdx === 5 && (input === " " || input === "e")) {
        setDaemonTextEdit({ field: "docker_image", value: draftDaemon.sandbox.docker_image ?? "", error: "" });
      } else if (focusIdx === 6 && (dir !== 0 || input === " ")) {
        setDraftDaemon((prev) => ({
          ...prev,
          sandbox: { ...prev.sandbox, allow_network: !prev.sandbox.allow_network },
        }));
      } else if (focusIdx === 7 && (dir !== 0 || input === " ")) {
        const d: -1 | 1 = dir === 0 ? 1 : dir;
        setDraftDaemon((prev) => ({
          ...prev,
          budgets: { ...prev.budgets, on_exceed: cycleItem(BUDGET_ACTIONS, prev.budgets.on_exceed, d) },
        }));
      } else if (focusIdx === 8 && dir !== 0) {
        setDraftDaemon((prev) => ({
          ...prev,
          budgets: {
            ...prev.budgets,
            per_session_usd: Number(Math.max(0, Math.min(100, prev.budgets.per_session_usd + dir * 0.5)).toFixed(2)),
          },
        }));
      } else if (focusIdx === 9 && dir !== 0) {
        setDraftDaemon((prev) => ({
          ...prev,
          budgets: {
            ...prev.budgets,
            daily_usd: Number(Math.max(0, Math.min(500, prev.budgets.daily_usd + dir)).toFixed(2)),
          },
        }));
      } else if (focusIdx === 10 && dir !== 0) {
        setDraftDaemon((prev) => ({
          ...prev,
          budgets: {
            ...prev.budgets,
            monthly_usd: Number(Math.max(0, Math.min(2000, prev.budgets.monthly_usd + dir * 10)).toFixed(2)),
          },
        }));
      } else if (focusIdx === 11 && (dir !== 0 || input === " ")) {
        setDraftDaemon((prev) => {
          const nextEnabled = !prev.web_search.enabled;
          return {
            ...prev,
            web_search: {
              ...prev.web_search,
              enabled: nextEnabled,
              provider: nextEnabled ? (prev.web_search.provider ?? "brave") : prev.web_search.provider,
            },
          };
        });
      } else if (focusIdx === 12 && (dir !== 0 || input === " ")) {
        const d: -1 | 1 = dir === 0 ? 1 : dir;
        setDraftDaemon((prev) => ({
          ...prev,
          web_search: {
            ...prev.web_search,
            provider: cycleItem(WEB_SEARCH_PROVIDERS, prev.web_search.provider ?? "searxng", d),
          },
        }));
      } else if (focusIdx === 13 && (input === " " || input === "e")) {
        setDaemonTextEdit({ field: "web_base_url", value: draftDaemon.web_search.base_url ?? "", error: "" });
      } else if (focusIdx === 14 && (input === " " || input === "e")) {
        setDaemonTextEdit({ field: "web_api_key_env", value: draftDaemon.web_search.api_key_env ?? "", error: "" });
      } else if (focusIdx === DAEMON_KEEP_IDX && (input === " " || key.rightArrow)) {
        if (input === " ") commitAll();
        else setFocusIdx(DAEMON_CANCEL_IDX);
      } else if (focusIdx === DAEMON_CANCEL_IDX && (input === " " || key.leftArrow)) {
        if (input === " ") onCancel(baselineTheme, baselineIcons, baselineGraphics, baselineSampling, baselineTranscriptMode);
        else setFocusIdx(DAEMON_KEEP_IDX);
      }
    },
    { isActive },
  );

  const daemonRows: Array<{ label: string; value: string; color?: string }> = [
    { label: "Secret guardrail", value: draftDaemon.guardrails.secret_mode, color: th.gold },
    { label: "Reversible map", value: draftDaemon.guardrails.reversible_memory_map ? "on" : "off", color: draftDaemon.guardrails.reversible_memory_map ? th.success : th.warning },
    { label: "Retry bad tools", value: draftDaemon.guardrails.retry_on_malformed_tool ? "on" : "off", color: draftDaemon.guardrails.retry_on_malformed_tool ? th.success : th.warning },
    { label: "Sandbox mode", value: draftDaemon.sandbox.mode, color: draftDaemon.sandbox.mode === "strict" ? th.success : th.warning },
    { label: "Sandbox driver", value: draftDaemon.sandbox.driver ?? "bwrap", color: (draftDaemon.sandbox.driver ?? "bwrap") === "docker" ? th.info : th.success },
    {
      label: "Docker image",
      value:
        daemonTextEdit?.field === "docker_image"
          ? `${daemonTextEdit.value}█`
          : draftDaemon.sandbox.docker_image || "debian:bookworm-slim (default)",
      color: daemonTextEdit?.field === "docker_image" ? th.gold : draftDaemon.sandbox.docker_image ? th.text : th.readOnly,
    },
    { label: "Sandbox network", value: draftDaemon.sandbox.allow_network ? "on" : "off", color: draftDaemon.sandbox.allow_network ? th.warning : th.success },
    { label: "On budget cap", value: draftDaemon.budgets.on_exceed, color: th.info },
    { label: "Session cap ($)", value: `$${draftDaemon.budgets.per_session_usd.toFixed(2)}` },
    { label: "Daily cap ($)", value: `$${draftDaemon.budgets.daily_usd.toFixed(2)}` },
    { label: "Monthly cap ($)", value: `$${draftDaemon.budgets.monthly_usd.toFixed(2)}` },
    { label: "Web search", value: draftDaemon.web_search.enabled ? "on" : "off", color: draftDaemon.web_search.enabled ? th.warning : th.readOnly },
    { label: "Search provider", value: draftDaemon.web_search.provider ?? "(none)", color: draftDaemon.web_search.provider ? th.info : th.readOnly },
    {
      label: "Search URL",
      value:
        daemonTextEdit?.field === "web_base_url"
          ? `${daemonTextEdit.value}█`
          : draftDaemon.web_search.base_url || "(default)",
      color: daemonTextEdit?.field === "web_base_url" ? th.gold : draftDaemon.web_search.base_url ? th.text : th.readOnly,
    },
    {
      label: "Search key env",
      value:
        daemonTextEdit?.field === "web_api_key_env"
          ? `${daemonTextEdit.value}█`
          : draftDaemon.web_search.api_key_env || "(provider default)",
      color: daemonTextEdit?.field === "web_api_key_env" ? th.gold : draftDaemon.web_search.api_key_env ? th.text : th.readOnly,
    },
  ];

  const tabItems: Array<{ id: SettingsTab; label: string; dirty: boolean }> = [
    { id: "appearance", label: "1 Appearance", dirty: appearanceDirty },
    { id: "model", label: "2 Model & Context", dirty: modelDirty },
    { id: "mcp", label: "3 MCP & JetBrains", dirty: false },
    { id: "daemon", label: "4 Daemon Config", dirty: daemonDirty },
  ];

  return (
    <Box
      flexDirection="column"
      borderStyle="round"
      borderColor={th.border}
      paddingX={2}
      paddingY={1}
      width={boxWidth}
    >
      <Text bold color={th.text}>
        Settings
      </Text>

      <Box marginTop={1} flexDirection={stacked ? "column" : "row"} gap={stacked ? 1 : 2}>
        <Box
          flexDirection={stacked ? "row" : "column"}
          flexWrap={stacked ? "wrap" : "nowrap"}
          gap={stacked ? 1 : 0}
          width={stacked ? undefined : 23}
          flexShrink={0}
          borderStyle={stacked ? undefined : "single"}
          borderRight={!stacked}
          borderTop={false}
          borderBottom={false}
          borderLeft={false}
          borderColor={th.border}
          paddingRight={stacked ? 0 : 1}
        >
          {tabItems.map((t) => (
            <Text
              key={t.id}
              color={tab === t.id ? th.text : th.subtext}
              backgroundColor={tab === t.id ? th.activeBg : undefined}
              bold={tab === t.id}
            >
              {tab === t.id ? "▸ " : "  "}
              {t.label}
              {t.dirty ? " •" : ""}
            </Text>
          ))}
        </Box>

        {tab === "appearance" ? (
          <Box flexDirection="column" flexGrow={1}>
            <Text bold={focusIdx === 0} color={focusIdx === 0 ? th.gold : th.subtext}>
              Theme
            </Text>
            {THEME_OPTIONS.map((opt) => {
              const selected = draftTheme === opt.id;
              const diffSuffix =
                selected && opt.id !== DEFAULT_THEME ? "  (default: Solar Forge)" : "";
              return (
                <Text
                  key={opt.id}
                  color={selected ? th.text : th.subtext}
                  backgroundColor={selected && focusIdx === 0 ? th.activeBg : undefined}
                  bold={selected}
                >
                  {selected ? "▸ " : "  "}
                  {opt.label}
                  <Text color={th.readOnly}>{diffSuffix}</Text>
                </Text>
              );
            })}

            <Box marginTop={1} flexDirection="column">
              <Text bold={focusIdx === 1} color={focusIdx === 1 ? th.gold : th.subtext}>
                Icons
              </Text>
              <Box gap={2} flexWrap="wrap">
                {ICON_OPTIONS.map((opt) => {
                  const chosen = draftIcons === opt.id;
                  return (
                    <Text
                      key={opt.id}
                      color={chosen ? th.text : th.subtext}
                      bold={chosen && focusIdx === 1}
                    >
                      {chosen ? "(•)" : "( )"} {opt.label}
                    </Text>
                  );
                })}
              </Box>
              {draftIcons !== DEFAULT_ICON_STYLE && (
                <Text color={th.readOnly}>(default: Plain)</Text>
              )}
            </Box>

            <Box marginTop={1} flexDirection="column">
              <Text bold={focusIdx === 2} color={focusIdx === 2 ? th.gold : th.subtext}>
                Graphics
              </Text>
              <Box gap={2} flexWrap="wrap">
                {GRAPHICS_OPTIONS.map((opt) => {
                  const chosen = draftGraphics === opt.id;
                  return (
                    <Text
                      key={opt.id}
                      color={chosen ? th.text : th.subtext}
                      bold={chosen && focusIdx === 2}
                    >
                      {chosen ? "(•)" : "( )"} {opt.label}
                    </Text>
                  );
                })}
              </Box>
              <Text color={th.readOnly}>
                {draftGraphics !== DEFAULT_GRAPHICS_MODE
                  ? "(default: Auto)"
                  : graphicsReason
                    ? `Auto: ${graphicsReason}`
                    : "Kitty graphics (Ghostty / Kitty / WezTerm)"}
              </Text>
            </Box>

            <Box marginTop={1} flexDirection="column">
              <Text bold={focusIdx === 3} color={focusIdx === 3 ? th.gold : th.subtext}>
                Transcript
              </Text>
              <Box gap={2} flexWrap="wrap">
                {TRANSCRIPT_OPTIONS.map((opt) => {
                  const chosen = draftTranscriptMode === opt.id;
                  return (
                    <Text
                      key={opt.id}
                      color={chosen ? th.text : th.subtext}
                      bold={chosen && focusIdx === 3}
                    >
                      {chosen ? "(•)" : "( )"} {opt.label}
                    </Text>
                  );
                })}
              </Box>
              <Text color={th.readOnly}>
                {draftTranscriptMode !== "compact"
                  ? "(default: Compact · Ctrl+O toggles)"
                  : "Thoughts & tool turns (Ctrl+O / /view)"}
              </Text>
            </Box>
          </Box>
        ) : tab === "model" ? (
          <Box flexDirection="column" flexGrow={1}>
            <Text
              backgroundColor={focusIdx === 0 ? th.activeBg : undefined}
              color={focusIdx === 0 ? th.gold : th.subtext}
              bold={focusIdx === 0}
            >
              {focusIdx === 0 ? "▸ " : "  "}
              {"Auto-compact".padEnd(16, " ")}
              <Text color={draftSampling.autoCompact ? th.success : th.warning}>
                {draftSampling.autoCompact ? "on" : "off"}
              </Text>
            </Text>
            {MODEL_NUMERIC_ROWS.map((spec, idx) => {
              const rowIdx = idx + 1;
              const active = focusIdx === rowIdx;
              const val = draftSampling[spec.key];
              const isCustom = spec.required
                ? val !== DEFAULT_SAMPLING_PREFS.compactThreshold
                : val !== undefined;
              return (
                <Text
                  key={spec.key}
                  backgroundColor={active ? th.activeBg : undefined}
                  color={active ? th.gold : th.subtext}
                  bold={active}
                >
                  {active ? "▸ " : "  "}
                  {spec.label.padEnd(16, " ")}
                  <Text color={isCustom ? th.text : th.readOnly}>
                    {active ? "‹ " : "  "}
                    {formatRowValue(spec, val)}
                    {active ? " ›" : ""}
                  </Text>
                </Text>
              );
            })}
            <Text color={th.readOnly}>
              {"  h/l tweak · Backspace reset · R all"}
            </Text>
          </Box>
        ) : tab === "mcp" ? (
          <Box flexDirection="column" flexGrow={1}>
            <Text bold color={th.gold}>
              MCP Servers ({servers.length})
            </Text>
            {servers.length === 0 ? (
              <Text color={th.readOnly}>  No MCP servers configured. Press a to add or J for JetBrains.</Text>
            ) : (
              servers.slice(0, 5).map((srv, idx) => {
                const active = !addForm && idx === clampedMcpIdx;
                const enabled = srv.enabled !== false;
                const probe = mcpProbes[srv.name];
                const probeTag = probe
                  ? probe.connected
                    ? `ok (${probe.tool_count}t)`
                    : "err"
                  : "untested";
                const endpoint = srv.url || srv.command || "";
                const line = `${srv.name} · ${srv.transport ?? "auto"} · ${enabled ? "on" : "off"} · ${srv.tool_policy ?? "ask_user"} · ${probeTag}`;
                return (
                  <Box key={srv.name} flexDirection="column">
                    <Text
                      backgroundColor={active ? th.activeBg : undefined}
                      color={active ? th.text : th.subtext}
                      bold={active}
                    >
                      {active ? "▸ " : "  "}
                      {truncateText(line, Math.max(20, contentWidth - 4))}
                    </Text>
                    {active && endpoint && (
                      <Text color={th.readOnly}>
                        {"    "}
                        {truncateText(endpoint, Math.max(16, contentWidth - 6))}
                      </Text>
                    )}
                  </Box>
                );
              })
            )}

            <Box marginTop={1} flexDirection="column">
              <Text bold color={th.info}>
                JetBrains IDEs{jetbrainsDiscovering ? " (scanning…)" : ""}
              </Text>
              {jetbrainsCandidates.length === 0 ? (
                <Text color={th.readOnly}>
                  {"  No running JetBrains IDEs detected — press d to rescan"}
                </Text>
              ) : (
                jetbrainsCandidates.slice(0, 4).map((jb) => (
                  <Text key={`${jb.ide}-${jb.port}`} color={th.subtext}>
                    {"  "}
                    <Text color={jb.already_configured ? th.success : th.gold}>
                      {jb.already_configured ? "● " : "○ "}
                    </Text>
                    {`${jb.ide} :${jb.port} (${jb.tool_count} tools)`}
                    <Text color={th.readOnly}>
                      {jb.already_configured ? " connected" : " [J connect]"}
                    </Text>
                  </Text>
                ))
              )}
            </Box>

            {addForm && (
              <Box
                marginTop={1}
                flexDirection="column"
                borderStyle="single"
                borderColor={th.gold}
                paddingX={1}
              >
                <Text bold color={th.gold}>
                  Add MCP Server
                </Text>
                {[
                  { label: "Name", value: addForm.name || "(e.g. docs)" },
                  { label: "Transport", value: `‹ ${addForm.transport} ›` },
                  { label: addForm.transport === "stdio" ? "Command" : "URL", value: addForm.target || (addForm.transport === "stdio" ? "(e.g. npx)" : "(http://127.0.0.1:...)") },
                  { label: "Args", value: addForm.args || "(optional, space-sep)" },
                  { label: "Policy", value: `‹ ${addForm.policy} ›` },
                ].map((f, fIdx) => (
                  <Text
                    key={f.label}
                    color={addForm.fieldIdx === fIdx ? th.text : th.subtext}
                    backgroundColor={addForm.fieldIdx === fIdx ? th.activeBg : undefined}
                    bold={addForm.fieldIdx === fIdx}
                  >
                    {addForm.fieldIdx === fIdx ? "▸ " : "  "}
                    {f.label.padEnd(10, " ")}
                    {truncateText(f.value, Math.max(12, contentWidth - 16))}
                  </Text>
                ))}
                {addForm.error ? <Text color={th.error}>{addForm.error}</Text> : null}
                <Text color={th.readOnly}>Tab field · Ctrl+Enter save · Esc cancel</Text>
              </Box>
            )}

            {!addForm && (
              <Box marginTop={1}>
                <Text color={th.readOnly}>
                  {"  a add · d scan · J connect · t test · Space on/off · p policy · x rm"}
                </Text>
              </Box>
            )}
          </Box>
        ) : (
          <Box flexDirection="column" flexGrow={1}>
            {daemonRows.map((row, idx) => {
              const active = focusIdx === idx;
              return (
                <Text
                  key={row.label}
                  backgroundColor={active ? th.activeBg : undefined}
                  color={active ? th.gold : th.subtext}
                  bold={active}
                >
                  {active ? "▸ " : "  "}
                  {row.label.padEnd(18, " ")}
                  <Text color={row.color ?? th.text}>
                    {active && idx !== 5 && idx !== 13 && idx !== 14 ? "‹ " : "  "}
                    {row.value}
                    {active && idx !== 5 && idx !== 13 && idx !== 14 ? " ›" : ""}
                  </Text>
                </Text>
              );
            })}
            {daemonTextEdit?.error && (
              <Text color={th.error}>{`  ${daemonTextEdit.error}`}</Text>
            )}
            <Box marginTop={1} flexDirection="column">
              <Text color={th.readOnly}>
                {`  Global extra dirs: ${daemonConfig?.sandbox.extra_dirs?.length ?? 0} (manage via /dirs)`}
              </Text>
              <Text color={th.readOnly}>
                {truncateText(
                  `  ${daemonConfig?.config_path || "(in-memory)"} · ${daemonConfig?.lane_count ?? 0} lanes · ${daemonConfig?.route_count ?? 0} routes`,
                  Math.max(20, contentWidth - 2),
                )}
              </Text>
              <Text color={th.readOnly}>
                {daemonTextEdit
                  ? "  Enter apply · Ctrl+U clear · Esc cancel"
                  : focusIdx === 13 || focusIdx === 14
                    ? "  h/l tweak · Enter edit field · Ctrl+Enter save & reload"
                    : "  h/l tweak · Enter edit image · Ctrl+Enter save & reload"}
              </Text>
            </Box>
          </Box>
        )}
      </Box>

      <Box marginTop={1} justifyContent="flex-end" gap={2} flexWrap="wrap">
        <AppButton
          label={addForm ? "Ctrl+Enter Add" : daemonTextEdit ? "Enter Apply" : "Ctrl+Enter Keep"}
          variant="primary"
          focused={
            addForm || daemonTextEdit
              ? false
              : tab === "appearance"
                ? focusIdx === 4
                : tab === "model"
                  ? focusIdx === MODEL_KEEP_IDX
                  : tab === "daemon"
                    ? focusIdx === DAEMON_KEEP_IDX
                    : false
          }
        />
        <AppButton
          label="Esc Cancel"
          variant="secondary"
          focused={
            addForm || daemonTextEdit
              ? false
              : tab === "appearance"
                ? focusIdx === 5
                : tab === "model"
                  ? focusIdx === MODEL_CANCEL_IDX
                  : tab === "daemon"
                    ? focusIdx === DAEMON_CANCEL_IDX
                    : false
          }
        />
      </Box>
    </Box>
  );
}
