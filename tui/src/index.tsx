import { render } from "ink";
import React, { useCallback, useEffect, useState } from "react";
import { EventCoalescer } from "./client/coalescer.js";
import {
  defaultDBPath,
  defaultSocketPath,
  ensureDaemon,
  getTrace,
  listSessions,
  listTraces,
  replayCassette,
  resolveDaemonBin,
  saveCassette,
  subscribeEvents,
  type EventEnvelope,
  type HealthResponse,
  type ProxyTrace,
  type ProxyTraceDetail,
  type Session,
} from "./client/uds-client.js";
import { App, type ViewTab } from "./views/App.js";

function initialTabFromArgs(args: string[]): ViewTab {
  if (args.includes("inspect")) return "proxy";
  if (args.includes("eval")) return "eval";
  return "agent";
}

interface LiveShellProps {
  socketPath: string;
  initialHealth: HealthResponse;
  initialSessions: Session[];
  initialTraces: ProxyTrace[];
  initialTab: ViewTab;
}

function LiveShell({
  socketPath,
  initialHealth,
  initialSessions,
  initialTraces,
  initialTab,
}: LiveShellProps): React.ReactElement {
  const [traces, setTraces] = useState<ProxyTrace[]>(initialTraces);
  const [detail, setDetail] = useState<ProxyTraceDetail | null>(null);
  const [statusMessage, setStatusMessage] = useState("");

  useEffect(() => {
    const coalescer = new EventCoalescer<EventEnvelope>({
      intervalMs: 33,
      onBatch: (batch) => {
        if (batch.some((e) => e.topic === "proxy.trace.done")) {
          listTraces(socketPath)
            .then(setTraces)
            .catch(() => {});
        }
      },
    });
    const unsubscribe = subscribeEvents(
      socketPath,
      0,
      (ev) => coalescer.push(ev),
      ["proxy.trace.done"],
    );
    return () => {
      unsubscribe();
      coalescer.dispose();
    };
  }, [socketPath]);

  const handleSelectTrace = useCallback(
    (traceId: string) => {
      getTrace(socketPath, traceId)
        .then(setDetail)
        .catch(() => setDetail(null));
    },
    [socketPath],
  );

  const handleSaveCassette = useCallback(
    (traceId: string) => {
      saveCassette(socketPath, traceId)
        .then((sum) => {
          setStatusMessage(`Saved cassette ${sum.cassette_sha256.slice(0, 12)} (${sum.redaction_count} redacted)`);
          return listTraces(socketPath).then(setTraces);
        })
        .catch((err) => setStatusMessage(`Save failed: ${String(err)}`));
    },
    [socketPath],
  );

  const handleReplayTrace = useCallback(
    (trace: ProxyTrace) => {
      const run = async () => {
        let sha = trace.cassette_sha256;
        if (!sha) {
          const sum = await saveCassette(socketPath, trace.trace_id);
          sha = sum.cassette_sha256;
        }
        const res = await replayCassette(socketPath, sha, "replay");
        setStatusMessage(
          `Replayed ${sha.slice(0, 12)} in ${res.duration_ms.toFixed(1)}ms (repairs: ${res.repairs.join(",") || "none"})`,
        );
      };
      run().catch((err) => setStatusMessage(`Replay failed: ${String(err)}`));
    },
    [socketPath],
  );

  return (
    <App
      health={initialHealth}
      sessions={initialSessions}
      traces={traces}
      selectedTraceDetail={detail}
      statusMessage={statusMessage}
      socketPath={socketPath}
      initialTab={initialTab}
      onSelectTrace={handleSelectTrace}
      onSaveCassette={handleSaveCassette}
      onReplayTrace={handleReplayTrace}
    />
  );
}

async function main(): Promise<void> {
  const socketPath = defaultSocketPath();
  const dbPath = defaultDBPath();
  const daemonBin = resolveDaemonBin();

  const health = await ensureDaemon({ socketPath, dbPath, daemonBin });
  const [sessions, traces] = await Promise.all([listSessions(socketPath), listTraces(socketPath)]);

  render(
    <LiveShell
      socketPath={socketPath}
      initialHealth={health}
      initialSessions={sessions}
      initialTraces={traces}
      initialTab={initialTabFromArgs(process.argv.slice(2))}
    />,
  );
}

main().catch((err) => {
  console.error("aid tui:", err instanceof Error ? err.message : String(err));
  process.exit(1);
});
