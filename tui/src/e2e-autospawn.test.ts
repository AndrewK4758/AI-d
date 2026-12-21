import assert from "node:assert/strict";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { after, describe, it } from "node:test";
import {
  createSession,
  ensureDaemon,
  listApprovals,
  listCassettes,
  listEvals,
  listSessions,
  listTraces,
  resolveDaemonBin,
} from "./client/uds-client.js";

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

describe("aidd auto-spawn end-to-end over UDS", () => {
  // Short directory under /tmp avoids Linux Unix socket ~108-byte path limit in Bazel TEST_TMPDIR.
  const tmpDir = fs.mkdtempSync(path.join("/tmp", "aid-e2e-"));
  let daemonPid: number | null = null;

  after(() => {
    if (daemonPid !== null) {
      try {
        process.kill(daemonPid, "SIGTERM");
      } catch {
        // Already exited.
      }
    }
    fs.rmSync(tmpDir, { recursive: true, force: true });
  });

  it("auto-spawns static Go aidd with ephemeral proxy port, persists sessions, exposes traces/cassettes, and cleans socket on SIGTERM", async () => {
    const daemonBin = resolveDaemonBin();
    assert.ok(fs.existsSync(daemonBin), `Expected aidd binary at ${daemonBin}`);

    const socketPath = path.join(tmpDir, "daemon.sock");
    const dbPath = path.join(tmpDir, "state.db");
    const cassettesDir = path.join(tmpDir, "cassettes");

    const health = await ensureDaemon({
      socketPath,
      dbPath,
      daemonBin,
      proxyListen: "127.0.0.1:0",
      cassettesDir,
      timeoutMs: 8000,
    });
    daemonPid = Number(health.pid);

    assert.equal(health.status, "ok");
    assert.equal(health.db_schema_version, 1);
    assert.match(health.proxy_listen, /^127\.0\.0\.1:\d+$/);
    assert.ok(daemonPid > 0);

    const sockMode = fs.statSync(socketPath).mode & 0o777;
    assert.equal(sockMode, 0o600);

    const created = await createSession(socketPath, {
      agent_name: "coder",
      workspace_root: tmpDir,
      title: "E2E Auto-Spawn Session",
    });
    assert.match(created.session_id, /^ses_/);

    const sessions = await listSessions(socketPath);
    assert.equal(sessions.length, 1);
    assert.equal(sessions[0]?.session_id, created.session_id);
    assert.equal(sessions[0]?.title, "E2E Auto-Spawn Session");

    const traces = await listTraces(socketPath);
    assert.deepEqual(traces, []);
    const cassettes = await listCassettes(socketPath);
    assert.deepEqual(cassettes, []);
    const approvals = await listApprovals(socketPath);
    assert.deepEqual(approvals, []);
    const evals = await listEvals(socketPath);
    assert.deepEqual(evals, []);

    process.kill(daemonPid, "SIGTERM");
    const deadline = Date.now() + 5000;
    let exited = false;
    while (Date.now() < deadline) {
      try {
        process.kill(daemonPid, 0);
        await sleep(25);
      } catch {
        exited = true;
        break;
      }
    }
    assert.equal(exited, true, `aidd PID ${daemonPid} did not exit after SIGTERM`);
    daemonPid = null;
    assert.equal(fs.existsSync(socketPath), false, "daemon.sock should be removed on graceful shutdown");
  });

  it("formats non-JSON HTTP error responses cleanly without SyntaxError", async () => {
    const mockSock = path.join(tmpDir, "mock-404.sock");
    const server = http.createServer((_req, res) => {
      res.writeHead(404, { "content-type": "text/plain; charset=utf-8" });
      res.end("404 page not found\n");
    });
    await new Promise<void>((resolve) => server.listen(mockSock, resolve));
    try {
      await assert.rejects(
        () => listEvals(mockSock),
        /HTTP 404 from GET \/v1\/evals: 404 page not found/,
      );
    } finally {
      await new Promise<void>((resolve) => server.close(() => resolve()));
    }
  });
});
