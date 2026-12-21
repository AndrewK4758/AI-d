import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import type { components } from "./api.gen.js";

export type HealthResponse = components["schemas"]["HealthResponse"];
export type Session = components["schemas"]["Session"];
export type CreateSessionRequest = components["schemas"]["CreateSessionRequest"];
export type SessionListResponse = components["schemas"]["SessionListResponse"];

export interface EnsureDaemonOptions {
  socketPath: string;
  dbPath: string;
  daemonBin: string;
  proxyListen?: string;
  timeoutMs?: number;
}

export function defaultSocketPath(): string {
  if (process.env.AID_SOCKET) {
    return process.env.AID_SOCKET;
  }
  if (process.env.XDG_RUNTIME_DIR) {
    return path.join(process.env.XDG_RUNTIME_DIR, "aid", "daemon.sock");
  }
  const uid = typeof process.getuid === "function" ? process.getuid() : 0;
  return path.join(os.tmpdir(), `aid-${uid}`, "daemon.sock");
}

export function defaultDBPath(): string {
  if (process.env.AID_DB) {
    return process.env.AID_DB;
  }
  if (process.env.XDG_DATA_HOME) {
    return path.join(process.env.XDG_DATA_HOME, "aid", "state.db");
  }
  return path.join(os.homedir(), ".local", "share", "aid", "state.db");
}

export function resolveDaemonBin(): string {
  const raw = process.env.AID_DAEMON_BIN;
  if (!raw) {
    return "aidd";
  }
  if (path.isAbsolute(raw) || fs.existsSync(raw)) {
    return path.resolve(raw);
  }
  for (const base of [process.env.JS_BINARY__RUNFILES, process.env.RUNFILES_DIR]) {
    if (!base) continue;
    const candidate = path.join(base, "_main", raw);
    if (fs.existsSync(candidate)) {
      return candidate;
    }
    const direct = path.join(base, raw);
    if (fs.existsSync(direct)) {
      return direct;
    }
  }
  return path.resolve(raw);
}

function unixRequest<T>(
  socketPath: string,
  method: string,
  reqPath: string,
  body?: unknown,
  timeoutMs = 2000,
): Promise<{ status: number; data: T }> {
  return new Promise((resolve, reject) => {
    const payload = body === undefined ? undefined : Buffer.from(JSON.stringify(body), "utf8");
    const req = http.request(
      {
        socketPath,
        method,
        path: reqPath,
        timeout: timeoutMs,
        headers: payload
          ? {
              "content-type": "application/json",
              "content-length": payload.byteLength,
            }
          : undefined,
      },
      (res) => {
        const chunks: Buffer[] = [];
        res.on("data", (chunk: Buffer) => chunks.push(chunk));
        res.on("end", () => {
          const text = Buffer.concat(chunks).toString("utf8");
          try {
            const parsed = JSON.parse(text) as T;
            resolve({ status: res.statusCode ?? 0, data: parsed });
          } catch (err) {
            reject(new Error(`Invalid JSON from ${method} ${reqPath} (status ${res.statusCode}): ${String(err)}`));
          }
        });
      },
    );
    req.on("timeout", () => req.destroy(new Error(`Timeout calling ${method} ${reqPath}`)));
    req.on("error", reject);
    if (payload) {
      req.write(payload);
    }
    req.end();
  });
}

export async function fetchHealth(socketPath: string): Promise<HealthResponse> {
  const { status, data } = await unixRequest<HealthResponse>(socketPath, "GET", "/healthz");
  if (status !== 200) {
    throw new Error(`GET /healthz returned HTTP ${status}`);
  }
  return data;
}

export async function listSessions(socketPath: string): Promise<Session[]> {
  const { status, data } = await unixRequest<SessionListResponse>(socketPath, "GET", "/v1/sessions");
  if (status !== 200) {
    throw new Error(`GET /v1/sessions returned HTTP ${status}`);
  }
  return data.sessions;
}

export async function createSession(
  socketPath: string,
  body: CreateSessionRequest,
): Promise<Session> {
  const { status, data } = await unixRequest<Session>(socketPath, "POST", "/v1/sessions", body);
  if (status !== 201) {
    throw new Error(`POST /v1/sessions returned HTTP ${status}`);
  }
  return data;
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

export async function ensureDaemon(options: EnsureDaemonOptions): Promise<HealthResponse> {
  const { socketPath, dbPath, daemonBin, proxyListen = "127.0.0.1:4000", timeoutMs = 5000 } = options;

  try {
    return await fetchHealth(socketPath);
  } catch {
    // Daemon not reachable; spawn detached and wait for readiness.
  }

  const child = spawn(
    daemonBin,
    ["serve", "--daemon", "--socket", socketPath, "--db", dbPath, "--proxy-listen", proxyListen],
    {
      detached: true,
      stdio: "ignore",
    },
  );
  child.unref();

  const deadline = Date.now() + timeoutMs;
  let lastErr: unknown;
  while (Date.now() < deadline) {
    await sleep(15);
    try {
      return await fetchHealth(socketPath);
    } catch (err) {
      lastErr = err;
    }
  }
  throw new Error(`Timed out waiting for aidd at ${socketPath}: ${String(lastErr)}`);
}
