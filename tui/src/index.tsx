import { render } from "ink";
import React from "react";
import {
  defaultDBPath,
  defaultSocketPath,
  ensureDaemon,
  listSessions,
  resolveDaemonBin,
} from "./client/uds-client.js";
import { App, type ViewTab } from "./views/App.js";

function initialTabFromArgs(args: string[]): ViewTab {
  if (args.includes("inspect")) return "proxy";
  if (args.includes("eval")) return "eval";
  return "agent";
}

async function main(): Promise<void> {
  const socketPath = defaultSocketPath();
  const dbPath = defaultDBPath();
  const daemonBin = resolveDaemonBin();

  const health = await ensureDaemon({ socketPath, dbPath, daemonBin });
  const sessions = await listSessions(socketPath);

  render(
    <App
      health={health}
      sessions={sessions}
      socketPath={socketPath}
      initialTab={initialTabFromArgs(process.argv.slice(2))}
    />,
  );
}

main().catch((err) => {
  console.error("aid tui:", err instanceof Error ? err.message : String(err));
  process.exit(1);
});
