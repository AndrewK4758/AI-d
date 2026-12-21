import { Box, Text, useApp, useInput } from "ink";
import React, { useState } from "react";
import type { HealthResponse, Session } from "../client/uds-client.js";

export type ViewTab = "agent" | "proxy" | "eval";

export interface AppProps {
  health: HealthResponse;
  sessions: Session[];
  socketPath: string;
  initialTab?: ViewTab;
}

export function App({ health, sessions, socketPath, initialTab = "agent" }: AppProps): React.ReactElement {
  const [tab, setTab] = useState<ViewTab>(initialTab);
  const { exit } = useApp();

  useInput((input) => {
    if (input === "1") setTab("agent");
    else if (input === "2") setTab("proxy");
    else if (input === "3") setTab("eval");
    else if (input === "q") exit();
  });

  const tabLabel = (id: ViewTab, idx: string, name: string): React.ReactElement => {
    const active = tab === id;
    return (
      <Text bold={active} color={active ? "cyan" : "gray"}>
        {active ? `[${idx}:${name}]` : ` ${idx}:${name} `}
      </Text>
    );
  };

  return (
    <Box flexDirection="column" borderStyle="round" borderColor="blue" paddingX={1}>
      <Box justifyContent="space-between">
        <Box gap={1}>
          <Text bold color="white">
            aid v{health.version}
          </Text>
          <Text color="gray">|</Text>
          {tabLabel("agent", "1", "Agent")}
          {tabLabel("proxy", "2", "Proxy")}
          {tabLabel("eval", "3", "Eval")}
        </Box>
        <Text color="green">
          PID {health.pid} | DB v{health.db_schema_version}
        </Text>
      </Box>

      <Box marginY={1} flexDirection="column">
        {tab === "agent" && (
          <Box flexDirection="column">
            <Text bold color="cyan">
              Agent Workspace (M0 Foundation Shell)
            </Text>
            <Text color="gray">
              Sessions persisted in SQLite WAL: {sessions.length}
            </Text>
            {sessions.length === 0 ? (
              <Text color="yellow">No sessions yet. Plane 2 ADK v2 runtime lands in M2.</Text>
            ) : (
              sessions.slice(0, 8).map((s) => (
                <Text key={s.session_id}>
                  - {s.session_id} ({s.agent_name}) {s.title || s.workspace_root}
                </Text>
              ))
            )}
          </Box>
        )}

        {tab === "proxy" && (
          <Box flexDirection="column">
            <Text bold color="cyan">
              Live Proxy Inspector (M1 Placeholder)
            </Text>
            <Text color="gray">Configured proxy listen: {health.proxy_listen}</Text>
            {health.lanes.map((lane) => (
              <Text key={lane.name}>
                - {lane.name} ({lane.driver}): {lane.state}
              </Text>
            ))}
          </Box>
        )}

        {tab === "eval" && (
          <Box flexDirection="column">
            <Text bold color="cyan">
              Eval &amp; Cassette Runner (M4 Placeholder)
            </Text>
            <Text color="gray">
              Offline JSONL cassette replay and multi-model matrix runner land in M4.
            </Text>
          </Box>
        )}
      </Box>

      <Box justifyContent="space-between">
        <Text color="gray">sock: {socketPath}</Text>
        <Text color={health.status === "ok" ? "green" : "red"}>
          status: {health.status} | [1/2/3] views | [q] detach
        </Text>
      </Box>
    </Box>
  );
}
