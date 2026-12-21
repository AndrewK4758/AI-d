export interface CoalescerOptions<T> {
  intervalMs?: number;
  onBatch: (batch: T[]) => void;
  setTimer?: (fn: () => void, ms: number) => unknown;
  clearTimer?: (handle: unknown) => void;
}

/**
 * Batches high-frequency daemon events (default 33ms / ~30Hz) before
 * triggering Ink React state updates so fast token streams stay smooth.
 */
export class EventCoalescer<T> {
  private readonly intervalMs: number;
  private readonly onBatch: (batch: T[]) => void;
  private readonly setTimer: (fn: () => void, ms: number) => unknown;
  private readonly clearTimer: (handle: unknown) => void;
  private queue: T[] = [];
  private timerHandle: unknown = null;

  constructor(options: CoalescerOptions<T>) {
    this.intervalMs = options.intervalMs ?? 33;
    this.onBatch = options.onBatch;
    this.setTimer = options.setTimer ?? ((fn, ms) => setTimeout(fn, ms));
    this.clearTimer =
      options.clearTimer ?? ((handle) => clearTimeout(handle as ReturnType<typeof setTimeout>));
  }

  push(event: T): void {
    this.queue.push(event);
    if (this.timerHandle === null) {
      this.timerHandle = this.setTimer(() => {
        this.timerHandle = null;
        this.flush();
      }, this.intervalMs);
    }
  }

  flush(): void {
    if (this.timerHandle !== null) {
      this.clearTimer(this.timerHandle);
      this.timerHandle = null;
    }
    if (this.queue.length === 0) {
      return;
    }
    const batch = this.queue;
    this.queue = [];
    this.onBatch(batch);
  }

  pending(): number {
    return this.queue.length;
  }

  dispose(): void {
    if (this.timerHandle !== null) {
      this.clearTimer(this.timerHandle);
      this.timerHandle = null;
    }
    this.queue = [];
  }
}
