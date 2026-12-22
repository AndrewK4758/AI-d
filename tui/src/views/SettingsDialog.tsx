import { Box, Text, useInput } from "ink";
import React, { useState } from "react";
import { isCtrlEnterKey, useRawSpecialKeys } from "./keys.js";
import type { GraphicsMode } from "./kittyGraphics.js";
import { useTheme, type IconStyle, type ThemeId } from "./theme.js";
import { AppButton } from "./ui.js";

const DEFAULT_THEME: ThemeId = "solar-forge";
const DEFAULT_ICON_STYLE: IconStyle = "plain";
const DEFAULT_GRAPHICS_MODE: GraphicsMode = "auto";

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

export interface SettingsDialogProps {
  initialTheme: ThemeId;
  initialIconStyle: IconStyle;
  initialGraphicsMode?: GraphicsMode;
  graphicsReason?: string;
  isActive: boolean;
  onPreview: (theme: ThemeId, iconStyle: IconStyle, graphicsMode: GraphicsMode) => void;
  onKeep: (theme: ThemeId, iconStyle: IconStyle, graphicsMode: GraphicsMode) => void;
  onCancel: (theme: ThemeId, iconStyle: IconStyle, graphicsMode: GraphicsMode) => void;
}

/**
 * MentalDesk Settings dialog:
 * - Left non-focusable page list ("Appearance" with "•" when dirty).
 * - Right page controls: Theme list, Icon style, and Graphics OptionSelectors (live preview).
 * - Ctrl+Enter keeps changes; Esc reverts to mount baselines without confirmation.
 * - Enter does nothing. Tab moves focus between controls & buttons.
 */
export function SettingsDialog({
  initialTheme,
  initialIconStyle,
  initialGraphicsMode = DEFAULT_GRAPHICS_MODE,
  graphicsReason = "",
  isActive,
  onPreview,
  onKeep,
  onCancel,
}: SettingsDialogProps): React.ReactElement {
  const th = useTheme();
  const [baselineTheme] = useState<ThemeId>(initialTheme);
  const [baselineIcons] = useState<IconStyle>(initialIconStyle);
  const [baselineGraphics] = useState<GraphicsMode>(initialGraphicsMode);
  const [draftTheme, setDraftTheme] = useState<ThemeId>(initialTheme);
  const [draftIcons, setDraftIcons] = useState<IconStyle>(initialIconStyle);
  const [draftGraphics, setDraftGraphics] = useState<GraphicsMode>(initialGraphicsMode);
  // 0: Theme list, 1: Icon OptionSelector, 2: Graphics OptionSelector, 3: Keep button, 4: Cancel button
  const [focusIdx, setFocusIdx] = useState(0);

  const dirty =
    draftTheme !== baselineTheme ||
    draftIcons !== baselineIcons ||
    draftGraphics !== baselineGraphics;

  const setThemeWithPreview = (next: ThemeId) => {
    setDraftTheme(next);
    onPreview(next, draftIcons, draftGraphics);
  };

  const setIconsWithPreview = (next: IconStyle) => {
    setDraftIcons(next);
    onPreview(draftTheme, next, draftGraphics);
  };

  const setGraphicsWithPreview = (next: GraphicsMode) => {
    setDraftGraphics(next);
    onPreview(draftTheme, draftIcons, next);
  };

  useRawSpecialKeys({
    isActive,
    onCtrlEnter: () => onKeep(draftTheme, draftIcons, draftGraphics),
  });

  useInput(
    (input, key) => {
      if (!isActive) return;
      if (key.escape) {
        onCancel(baselineTheme, baselineIcons, baselineGraphics);
        return;
      }
      if (isCtrlEnterKey(input, key)) {
        onKeep(draftTheme, draftIcons, draftGraphics);
        return;
      }
      if (key.return) {
        return;
      }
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
        if (input === " ") onKeep(draftTheme, draftIcons, draftGraphics);
        else setFocusIdx(4);
        return;
      }
      if (focusIdx === 4 && (input === " " || key.leftArrow)) {
        if (input === " ") onCancel(baselineTheme, baselineIcons, baselineGraphics);
        else setFocusIdx(3);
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
      width={72}
    >
      <Text bold color={th.text}>
        Settings
      </Text>

      <Box marginTop={1} flexDirection="row" gap={2}>
        {/* Left non-focusable page list */}
        <Box
          flexDirection="column"
          width={16}
          borderStyle="single"
          borderRight
          borderTop={false}
          borderBottom={false}
          borderLeft={false}
          borderColor={th.border}
          paddingRight={1}
        >
          <Text color={th.text} bold>
            Appearance{dirty ? " •" : ""}
          </Text>
        </Box>

        {/* Right active page */}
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
            <Box gap={2}>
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
            <Box gap={2}>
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
              {draftGraphics !== DEFAULT_GRAPHICS_MODE ? "(default: Auto)" : graphicsReason ? `Auto: ${graphicsReason}` : "Kitty graphics protocol (Ghostty / Kitty / WezTerm)"}
            </Text>
          </Box>
        </Box>
      </Box>

      <Box marginTop={1} justifyContent="flex-end" gap={2}>
        <AppButton label="Ctrl+Enter Keep" variant="primary" focused={focusIdx === 3} />
        <AppButton label="Esc Cancel" variant="secondary" focused={focusIdx === 4} />
      </Box>
    </Box>
  );
}
