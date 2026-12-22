import { Box, Text, useStdout } from "ink";
import React, { useEffect, useMemo } from "react";
import {
  buildKittyDeleteSequence,
  buildKittyUploadSequence,
  buildPlaceholderRows,
} from "./kittyGraphics.js";

export interface KittyImageProps {
  imageId: number;
  cols: number;
  rows: number;
  pngBytes: Buffer;
  enabled: boolean;
  fallback: React.ReactNode;
}

/**
 * Renders a PNG via Kitty Graphics Protocol U=1 virtual placements and U+10EEEE Unicode
 * placeholder cells owned by Ink's layout tree (zero ghosting on modal/route changes).
 * Falls back cleanly to plain Unicode nodes when graphics are disabled.
 */
export function KittyImage({
  imageId,
  cols,
  rows,
  pngBytes,
  enabled,
  fallback,
}: KittyImageProps): React.ReactElement {
  const { stdout } = useStdout();

  useEffect(() => {
    if (!enabled || !stdout || typeof stdout.write !== "function") return;
    stdout.write(buildKittyUploadSequence(imageId, pngBytes, cols, rows));
    return () => {
      try {
        stdout.write(buildKittyDeleteSequence(imageId));
      } catch {
        // Ignore stream teardown errors during exit.
      }
    };
  }, [enabled, stdout, imageId, pngBytes, cols, rows]);

  const placeholderRows = useMemo(
    () => (enabled ? buildPlaceholderRows(imageId, cols, rows) : []),
    [enabled, imageId, cols, rows],
  );

  if (!enabled) {
    return <>{fallback}</>;
  }

  return (
    <Box flexDirection="column" width={cols} height={rows} flexShrink={0}>
      {placeholderRows.map((line, r) => (
        <Text key={r}>{line}</Text>
      ))}
    </Box>
  );
}
