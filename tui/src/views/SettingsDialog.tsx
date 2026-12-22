import { Box, Text, useInput } from "ink";
import React, { useState } from "react";
import {
  DEFAULT_SAMPLING_PREFS,
  type ModelSamplingPrefs,
} from "../client/ui-store.js";
import { isCtrlEnterKey, useRawSpecialKeys } from "./keys.js";
import type { GraphicsMode } from "./kittyGraphics.js";
import { isMouseSequence } from "./mouse.js";
import { useTheme, type IconStyle, type ThemeId } from "./theme.js";
import { AppButton } from "./ui.js";

const DEFAULT_THEME: ThemeId = "solar-forge";
const DEFAULT_ICON_STYLE: IconStyle = "plain";
const DEFAULT_GRAPHICS_MODE: GraphicsMode = "auto";

export type SettingsTab = "appearance" | "model";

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

export interface SettingsDialogProps {
  initialTheme: ThemeId;
  initialIconStyle: IconStyle;
  initialGraphicsMode?: GraphicsMode;
  initialSampling?: ModelSamplingPrefs;
  initialTab?: SettingsTab;
  graphicsReason?: string;
  maxWidth?: number;
  isActive: boolean;
  onPreview: (
    theme: ThemeId,
    iconStyle: IconStyle,
    graphicsMode: GraphicsMode,
    sampling: ModelSamplingPrefs,
  ) => void;
  onKeep: (
    theme: ThemeId,
    iconStyle: IconStyle,
    graphicsMode: GraphicsMode,
    sampling: ModelSamplingPrefs,
  ) => void;
  onCancel: (
    theme: ThemeId,
    iconStyle: IconStyle,
    graphicsMode: GraphicsMode,
    sampling: ModelSamplingPrefs,
  ) => void;
}

export function SettingsDialog({
  initialTheme,
  initialIconStyle,
  initialGraphicsMode = DEFAULT_GRAPHICS_MODE,
  initialSampling = DEFAULT_SAMPLING_PREFS,
  initialTab = "appearance",
  graphicsReason = "",
  maxWidth = 80,
  isActive,
  onPreview,
  onKeep,
  onCancel,
}: SettingsDialogProps): React.ReactElement {
  const th = useTheme();
  const boxWidth = Math.max(40, Math.min(80, maxWidth - 4));
  const stacked = boxWidth < 62;
  const [baselineTheme] = useState<ThemeId>(initialTheme);
  const [baselineIcons] = useState<IconStyle>(initialIconStyle);
  const [baselineGraphics] = useState<GraphicsMode>(initialGraphicsMode);
  const [baselineSampling] = useState<ModelSamplingPrefs>({ ...initialSampling });

  const [draftTheme, setDraftTheme] = useState<ThemeId>(initialTheme);
  const [draftIcons, setDraftIcons] = useState<IconStyle>(initialIconStyle);
  const [draftGraphics, setDraftGraphics] = useState<GraphicsMode>(initialGraphicsMode);
  const [draftSampling, setDraftSampling] = useState<ModelSamplingPrefs>({ ...initialSampling });
  const [tab, setTab] = useState<SettingsTab>(initialTab);
  const [focusIdx, setFocusIdx] = useState(0);

  const appearanceDirty =
    draftTheme !== baselineTheme ||
    draftIcons !== baselineIcons ||
    draftGraphics !== baselineGraphics;
  const modelDirty = !samplingEqual(draftSampling, baselineSampling);

  const setThemeWithPreview = (next: ThemeId) => {
    setDraftTheme(next);
    onPreview(next, draftIcons, draftGraphics, draftSampling);
  };

  const setIconsWithPreview = (next: IconStyle) => {
    setDraftIcons(next);
    onPreview(draftTheme, next, draftGraphics, draftSampling);
  };

  const setGraphicsWithPreview = (next: GraphicsMode) => {
    setDraftGraphics(next);
    onPreview(draftTheme, draftIcons, next, draftSampling);
  };

  const switchTab = (next: SettingsTab) => {
    setTab(next);
    setFocusIdx(0);
  };

  useRawSpecialKeys({
    isActive,
    onCtrlEnter: () => onKeep(draftTheme, draftIcons, draftGraphics, draftSampling),
  });

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;
      if (key.escape) {
        onCancel(baselineTheme, baselineIcons, baselineGraphics, baselineSampling);
        return;
      }
      if (isCtrlEnterKey(input, key)) {
        onKeep(draftTheme, draftIcons, draftGraphics, draftSampling);
        return;
      }
      if (key.return) {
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

      if (tab === "appearance") {
        if (key.tab && key.shift) {
          setFocusIdx((f) => (f + 4) % 5);
          return;
        }
        if (key.tab) {
          setFocusIdx((f) => (f + 1) % 5);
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
        if (focusIdx === 3 && (input === " " || key.rightArrow)) {
          if (input === " ") onKeep(draftTheme, draftIcons, draftGraphics, draftSampling);
          else setFocusIdx(4);
          return;
        }
        if (focusIdx === 4 && (input === " " || key.leftArrow)) {
          if (input === " ") onCancel(baselineTheme, baselineIcons, baselineGraphics, baselineSampling);
          else setFocusIdx(3);
        }
        return;
      }

      // Model & Context tab
      if (key.tab && key.shift) {
        setFocusIdx((f) => (f + MODEL_FOCUS_COUNT - 1) % MODEL_FOCUS_COUNT);
        return;
      }
      if (key.tab) {
        setFocusIdx((f) => (f + 1) % MODEL_FOCUS_COUNT);
        return;
      }
      if (key.downArrow || input === "j") {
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
            if (spec.required) {
              next.compactThreshold = DEFAULT_SAMPLING_PREFS.compactThreshold;
            } else {
              delete next[spec.key];
            }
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
          setDraftSampling((prev) => ({
            ...prev,
            [spec.key]: stepRowValue(spec, prev[spec.key], 1),
          }));
        } else if (key.leftArrow || input === "h") {
          setDraftSampling((prev) => ({
            ...prev,
            [spec.key]: stepRowValue(spec, prev[spec.key], -1),
          }));
        }
        return;
      }
      if (focusIdx === MODEL_KEEP_IDX && (input === " " || key.rightArrow)) {
        if (input === " ") onKeep(draftTheme, draftIcons, draftGraphics, draftSampling);
        else setFocusIdx(MODEL_CANCEL_IDX);
        return;
      }
      if (focusIdx === MODEL_CANCEL_IDX && (input === " " || key.leftArrow)) {
        if (input === " ") onCancel(baselineTheme, baselineIcons, baselineGraphics, baselineSampling);
        else setFocusIdx(MODEL_KEEP_IDX);
      }
    },
    { isActive },
  );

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
          gap={stacked ? 2 : 0}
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
          <Text
            color={tab === "appearance" ? th.text : th.subtext}
            backgroundColor={tab === "appearance" ? th.activeBg : undefined}
            bold={tab === "appearance"}
          >
            {tab === "appearance" ? "▸ " : "  "}1 Appearance{appearanceDirty ? " •" : ""}
          </Text>
          <Text
            color={tab === "model" ? th.text : th.subtext}
            backgroundColor={tab === "model" ? th.activeBg : undefined}
            bold={tab === "model"}
          >
            {tab === "model" ? "▸ " : "  "}2 Model & Context{modelDirty ? " •" : ""}
          </Text>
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
          </Box>
        ) : (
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
        )}
      </Box>

      <Box marginTop={1} justifyContent="flex-end" gap={2} flexWrap="wrap">
        <AppButton
          label="Ctrl+Enter Keep"
          variant="primary"
          focused={tab === "appearance" ? focusIdx === 3 : focusIdx === MODEL_KEEP_IDX}
        />
        <AppButton
          label="Esc Cancel"
          variant="secondary"
          focused={tab === "appearance" ? focusIdx === 4 : focusIdx === MODEL_CANCEL_IDX}
        />
      </Box>
    </Box>
  );
}
