import { useStdout } from "ink";
import { useEffect, useState } from "react";

export interface TerminalSize {
  termWidth: number;
  termHeight: number;
  contentWidth: number;
  bodyHeight: number;
}

function readSize(stdout: NodeJS.WritableStream | undefined): TerminalSize {
  const tty = stdout as { columns?: number; rows?: number } | undefined;
  const cols = typeof tty?.columns === "number" && tty.columns > 0 ? tty.columns : 100;
  const rows = typeof tty?.rows === "number" && tty.rows > 0 ? tty.rows : 32;
  const termWidth = Math.max(36, cols);
  const termHeight = Math.max(12, rows);
  const contentWidth = Math.max(34, Math.min(termWidth - 2, 120));
  const bodyHeight = Math.max(8, termHeight - 3);
  return { termWidth, termHeight, contentWidth, bodyHeight };
}

/**
 * Tracks live terminal/pane dimensions and reflows immediately on resize.
 * Uses a centered 120-column cap on wide monitors and fills narrow panes edge-to-edge.
 */
export function useTerminalSize(): TerminalSize {
  const { stdout } = useStdout();
  const [size, setSize] = useState<TerminalSize>(() => readSize(stdout));

  useEffect(() => {
    const onResize = () => setSize(readSize(stdout));
    onResize();
    const emitter = stdout as {
      on?: (ev: string, fn: () => void) => void;
      off?: (ev: string, fn: () => void) => void;
    } | undefined;
    if (typeof emitter?.on === "function") {
      emitter.on("resize", onResize);
      return () => {
        emitter.off?.("resize", onResize);
      };
    }
    return undefined;
  }, [stdout]);

  return size;
}
