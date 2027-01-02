# AI-d (`aid` / `aidd`)

AI-d is a local AI daemon (`aidd`), multi-dialect inference proxy, sandboxed agent runtime, and interactive terminal UI (`aid`). It sits between your CLI tools or apps and your local or cloud inference servers, handling protocol translation, streaming tool-call repair, secret redaction, KV prefix affinity, budgets, and sandboxed tool execution.

Built as a Bazel `9.4.0` Bzlmod monorepo:

- **Backend (`aidd`):** Zero-CGO static Go `1.27.5` daemon with SQLite state, Linux `bubblewrap` (`bwrap`) sandboxing, MCP client support, and an isolated proxy gateway (`backend/internal/gateway` has zero ADK dependencies).
- **Terminal UI (`aid`):** Node.js `26.15.1`, Ink 8, and React 19 TUI with page routing, Kitty graphics support, formatted Markdown/diffs, and SGR mouse drag scrollbars.
- **Contract:** Single-source OpenAPI 3.1.0 specification at [`contracts/openapi.yaml`](contracts/openapi.yaml).
- **Pre-release:** [v0.2.1 on GitHub](https://github.com/AndrewK4758/AI-d/releases/tag/v0.2.1)
- **Architecture Spec:** [`docs/aid-architecture-spec.html`](docs/aid-architecture-spec.html)

---

## Core Capabilities

- **Multi-dialect inference proxy (`http://127.0.0.1:4000`):**
  - `GET /v1/models`
  - `POST /v1/chat/completions` (OpenAI Chat Completions)
  - `POST /v1/responses` (OpenAI Responses API)
  - `POST /v1/messages` and `POST /v1/messages/count_tokens` (Anthropic Messages)
  - `POST /v1beta/models/{model}:generateContent` and `:streamGenerateContent` (Gemini REST)
  - `POST /v1/embeddings`
- **Streaming tool-call repair, route matching & guardrails:** Repairs malformed/DSL tool calls mid-stream (including Gemma 4 DSL output), supports one-shot constrained retry via `retry_on_malformed_tool` when zero user bytes or tool calls have flushed, evaluates `routes[].match` predicates (`requires_tools`, `max_context_tokens`, `endpoint` including `/v1/embeddings`), redacts/blocks/warns on secrets (`redact`, `block`, `warn`) with optional reversible memory mapping, tracks KV prefix hashes and `llama.cpp` slot affinity, applies per-lane circuit breakers/retries, and enforces session/daily/monthly budgets.
- **Sandboxed local agent runtime & control plane:** SQLite-backed session history, per-session run queueing with cooperative (`inject`) and interrupting (`interrupt`) steering, policy profiles (`default-strict`, `auto-edit`, `plan-readonly`), Linux `bwrap` or hardened Docker (`sandbox.driver: "docker"`, `sandbox.docker_image`) sandboxes with multi-directory mounts (`--workspace`, `--add-dir`) and per-call network grants (`tier: "network"`), optional built-in `web_search` and SSRF-guarded `web_fetch` tools (`searxng`, `brave`, `tavily`), default `delegate_subagent` tool with monotonically scoped child workspaces/tiers/budgets and ADK v2 directed graph workflows, optional authenticated `server.control_tcp` with constant-time bearer auth, resumable SSE and zero-dep WebSocket `/v1/events`, scrubbed session export (`GET /v1/sessions/{id}/export`), MCP server management, JetBrains IDE discovery/connection, context compaction, A2A server endpoint, and replay/live cassette evaluations.
- **Interactive terminal UI (`aid`):** Centered responsive layout with `Instances`, `Agent`, `Proxy` (with `[Enter]` scrubbed request/response modal), and `Evals` pages; compact vs expanded model thoughts and tool turns (`Ctrl+O` / `/view` / `Ctrl+T`); click-and-drag mouse scrollbars (SGR `1002`/`1006`, preserving Ghostty `Shift+Drag` text selection); clipboard copy/paste; `/export [path]`; session rename/fork/delete; and a 4-tab `/config` dialog including sandbox driver and Docker image controls.

---

## Prerequisites

Exact toolchain versions from [`.tool-versions`](.tool-versions):

- **Bazel:** `9.4.0`
- **Go:** `1.27.5` (downloaded by Bazel toolchain if not installed globally)
- **Node.js:** `26.15.1` (used with pnpm/Bazel for the TUI)
- **Optional on Linux:** `bubblewrap` (`/usr/bin/bwrap`) for strict filesystem sandboxing. If unavailable (or on non-Linux hosts), set `sandbox.mode: "policy-only"` in your config or pass `--sandbox-mode policy-only` to `aidd serve`.

If you use `asdf`, add shims to `PATH`:

```bash
export PATH="$HOME/.asdf/shims:$PATH"
```

---

## Quick Start

### 1. One-line install (Linux amd64 / WSL2, zero prerequisites)

```bash
curl -fsSL https://raw.githubusercontent.com/AndrewK4758/AI-d/main/install.sh | bash
```

Or pin to `v0.2.1`:

```bash
curl -fsSL https://github.com/AndrewK4758/AI-d/releases/download/v0.2.1/install.sh | bash -s -- --version v0.2.1
```

The release tarball is self-contained (`aidd`, `aid`, compiled TUI, runtime dependencies, and bundled Node.js `26.15.1`), verifies SHA-256 before extracting, installs to `~/.local/opt/aid`, links `aid` and `aidd` into `~/.local/bin`, and creates `~/.config/aid/config.yaml` only if missing.

### 2. Clone and launch from source

```bash
git clone https://github.com/AndrewK4758/AI-d.git aid
cd aid
bazel run //:aid
```

`aid` automatically spawns and connects to `aidd` over a Unix domain socket if it is not already running.

Common launch flags (pass after `--`):

```bash
bazel run //:aid -- \
  --workspace /path/to/primary-repo \
  --add-dir /path/to/second-repo:ro \
  --compact
```

| Flag | Purpose |
| :--- | :--- |
| `--workspace`, `--cwd`, `-C <dir>` | Primary workspace root for the session (defaults to launch directory) |
| `--add-dir <path>[:ro\|rw]` | Add extra directory to session context and `bwrap` sandbox (repeatable; defaults to `rw`) |
| `--compact` / `--expanded` / `--view <mode>` | Initial transcript view mode for model thoughts and tool turns |
| `--model <id>` | Initial model alias or `lane/model` override |
| `--session <id>` | Open an existing session directly |
| `--new` | Start on a new blank agent instance |
| `--theme <solar-forge\|ollie>` | Color theme override |
| `--no-graphics` / `--graphics` | Force Kitty graphics emblem off or on |
| `--no-mouse` | Disable SGR mouse tracking |
| `--no-restore` | Ignore saved UI state on launch |
| `--inline` | Render inline instead of alternate screen |
| `inspect` / `eval` | Open directly on the Proxy or Evals page |

### 3. Standalone daemon and CLI commands

```bash
# Run daemon directly (with optional authenticated TCP control plane alongside UDS)
AID_CONTROL_TCP_TOKEN="replace-with-your-secret" \
  bazel run //:daemon -- serve \
  --config "$HOME/.config/aid/config.yaml" \
  --control-tcp 127.0.0.1:4100 \
  --control-tcp-token-env AID_CONTROL_TCP_TOKEN

# Check daemon health and environment diagnostics (reports live control_socket, bwrap, docker, SQLite)
bazel run //:daemon -- status
bazel run //:daemon -- doctor

# Headless one-shot agent run (supports repeatable --add-dir)
bazel run //:daemon -- run --workspace /path/to/repo --add-dir /path/to/ref:ro --json "Summarize README.md"

# Run cassette replay or live eval suite
bazel run //:daemon -- eval run --suite tool-repair-v1 --mode replay
```

A reference systemd user unit is included at [`dist/aid.service`](dist/aid.service), and a sample config is at [`dist/config.sample.yaml`](dist/config.sample.yaml).

### 4. Manual pre-release tarball (`v0.2.1` Linux amd64)

Download `aid-0.2.1-linux-amd64.tar.gz` and `SHA256SUMS.txt` from the [v0.2.1 pre-release](https://github.com/AndrewK4758/AI-d/releases/tag/v0.2.1):

```bash
sha256sum -c SHA256SUMS.txt
tar -xzf aid-0.2.1-linux-amd64.tar.gz
./bin/aid version
./bin/aidd doctor
```

The archive is self-contained and includes `bin/aidd`, `bin/aid`, `share/aid/node/bin/node`, `share/aid/tui`, `share/aid/systemd/aid.service`, `share/aid/config.sample.yaml`, and `share/aid/evals`.

### Default Paths and Environment Variables

| Env var | Default path | Purpose |
| :--- | :--- | :--- |
| `AID_CONFIG` | `~/.config/aid/config.yaml` (or `$XDG_CONFIG_HOME/aid/config.yaml`) | YAML configuration file |
| `AID_SOCKET` | `$XDG_RUNTIME_DIR/aid/daemon.sock` (fallback `/tmp/aid-<uid>/daemon.sock`) | Control Unix domain socket |
| `AID_DB` | `~/.local/share/aid/state.db` | SQLite session and trace store |
| `AID_CASSETTES_DIR` | `~/.local/share/aid/cassettes` | Recorded JSONL cassettes |
| `AID_ARTIFACTS_DIR` | `~/.local/share/aid/artifacts` | ADK artifacts |
| `AID_SUITES_DIR` | `evals/suites` | YAML eval suites |
| `AID_WORKSPACE` | Current working directory | Default TUI workspace root |
| `AID_MODEL` | (empty) | Default TUI model override |

---

## Connecting Personal Inference Servers

Create `~/.config/aid/config.yaml` (mode `0600` if referencing API keys or private hosts).

### Two critical configuration rules

1. **Do NOT append `/v1` to `base_url`.** `aidd` automatically appends `/v1/models`, `/v1/chat/completions`, `/v1/responses`, `/v1/messages`, or `/v1beta/models/...`.
   - Correct: `base_url: "http://127.0.0.1:8080"`
   - Wrong: `base_url: "http://127.0.0.1:8080/v1"`
   - Exception: **OpenRouter** lives under `/api/v1/...`, so use `base_url: "https://openrouter.ai/api"`.
2. **Valid `driver` values:** `llamacpp`, `ollama`, `vllm`, `openai`, `anthropic`, `gemini`.
   - The lane named **`local-gpu`** is always queried first for `/v1/models` and default unprefixed model routing; other lanes follow alphabetically.
   - Route targets use `lane/model` (split on the first `/`, so Hugging Face IDs such as `local-gpu/Qwen/Qwen3-Coder-30B-A3B-Instruct` work directly).
   - Never put literal API keys in YAML. Set `api_key_env: "ENV_VAR_NAME"` and export the variable in your environment.

### `llama.cpp` (`llama-server`)

Start `llama-server` with `--jinja` so native tool calling works reliably:

```bash
llama-server \
  -m /path/to/model.gguf \
  --host 127.0.0.1 \
  --port 8080 \
  --jinja \
  -c 32768 \
  -np 4
```

Configure AI-d (`~/.config/aid/config.yaml`):

```yaml
lanes:
  local-gpu:
    driver: "llamacpp"
    base_url: "http://127.0.0.1:8080"
    max_concurrent: 4
    queue_timeout: "45s"
    cache_prompt: true
    slot_affinity: true
    slot_count: 4

routes:
  - alias: "default-code"
    match:
      requires_tools: true
      max_context_tokens: 32768
    primary: "local-gpu/default"
```

*Tip:* Set `max_concurrent` and `slot_count` to match `-np` on `llama-server`. For single-slot setups, use `max_concurrent: 1` and `slot_count: 1`.

### `llama-swap` (default AI-d configuration)

AI-d's built-in default lane targets `llama-swap` at `http://127.0.0.1:11434` with sticky model windows to avoid constant GPU model reloads:

```yaml
lanes:
  local-gpu:
    driver: "llamacpp"
    base_url: "http://127.0.0.1:11434"
    max_concurrent: 1
    queue_timeout: "45s"
    sticky_model_window: "90s"
    switch_cooldown: "8s"
    cache_prompt: true
    slot_affinity: true
    slot_count: 4

routes:
  - alias: "default-code"
    match:
      requires_tools: true
      max_context_tokens: 32768
    primary: "local-gpu/qwen3-coder-30b"
```

### Ollama

Pull a tool-capable model and make sure Ollama is running (`http://127.0.0.1:11434`):

```bash
ollama pull qwen3-coder:30b
```

```yaml
lanes:
  local-gpu:
    driver: "ollama"
    base_url: "http://127.0.0.1:11434"
    max_concurrent: 1
    queue_timeout: "60s"

routes:
  - alias: "default-code"
    match:
      requires_tools: true
    primary: "local-gpu/qwen3-coder:30b"
```

*Tip:* If you raise `OLLAMA_NUM_PARALLEL` on the Ollama server, match `max_concurrent` to it. If you run both Ollama and `llama-swap` on the same machine, bind one of them to a different port.

### vLLM

Start vLLM with automatic tool calling enabled:

```bash
vllm serve Qwen/Qwen3-Coder-30B-A3B-Instruct \
  --host 127.0.0.1 \
  --port 8000 \
  --enable-auto-tool-choice \
  --tool-call-parser qwen3_coder
```

```yaml
lanes:
  local-gpu:
    driver: "vllm"
    base_url: "http://127.0.0.1:8000"
    max_concurrent: 4
    queue_timeout: "60s"

routes:
  - alias: "default-code"
    match:
      requires_tools: true
    primary: "local-gpu/Qwen/Qwen3-Coder-30B-A3B-Instruct"
```

### SGLang

```bash
python -m sglang.launch_server \
  --model-path Qwen/Qwen3-Coder-30B-A3B-Instruct \
  --host 127.0.0.1 \
  --port 30000 \
  --tool-call-parser qwen25
```

```yaml
lanes:
  local-gpu:
    driver: "vllm"
    base_url: "http://127.0.0.1:30000"
    max_concurrent: 4
    queue_timeout: "60s"

routes:
  - alias: "default-code"
    primary: "local-gpu/Qwen/Qwen3-Coder-30B-A3B-Instruct"
```

### LM Studio

Enable the Local Server in LM Studio (Developer tab, default port `1234`):

```yaml
lanes:
  local-gpu:
    driver: "openai"
    base_url: "http://127.0.0.1:1234"
    max_concurrent: 1
    queue_timeout: "60s"

routes:
  - alias: "default-code"
    primary: "local-gpu/<model-id-from-lm-studio>"
```

### MLX-LM (Apple Silicon)

```bash
mlx_lm.server --model mlx-community/Qwen2.5-Coder-32B-Instruct-4bit --port 8080
```

```yaml
sandbox:
  mode: "policy-only" # bwrap is Linux-only

lanes:
  local-gpu:
    driver: "openai"
    base_url: "http://127.0.0.1:8080"
    max_concurrent: 1
    queue_timeout: "60s"

routes:
  - alias: "default-code"
    primary: "local-gpu/mlx-community/Qwen2.5-Coder-32B-Instruct-4bit"
```

### Other Popular Personal Inference Servers

All OpenAI-compatible servers connect with `driver: "openai"` (or `"vllm"` for continuous-batching GPU servers) and no trailing `/v1`:

| Server | Typical `base_url` | `driver` | Notes |
| :--- | :--- | :--- | :--- |
| **TabbyAPI (ExLlamaV2)** | `http://127.0.0.1:5000` | `openai` | Set `api_key_env` if auth keys are enabled in TabbyAPI `config.yml` |
| **KoboldCpp** | `http://127.0.0.1:5001` | `openai` | Exposes OpenAI-compatible `/v1/chat/completions` and `/v1/models` |
| **Jan** | `http://127.0.0.1:1337` | `openai` | Enable Local API Server in Jan settings |
| **LocalAI** | `http://127.0.0.1:8080` | `openai` | Supports OpenAI-compatible chat, tools, and embeddings |
| **Text Generation Inference (TGI)** | `http://127.0.0.1:8080` | `vllm` | Use the Messages API / OpenAI-compatible endpoint |
| **LiteLLM Proxy** | `http://127.0.0.1:4001` | `openai` | Set `api_key_env` if LiteLLM master key auth is enabled |

### Optional Hybrid Local + Cloud Fallback

Pair your local lane with cloud fallbacks while keeping budgets safe (`deny_cloud_allow_local` blocks paid cloud calls once caps hit, while local inference keeps running):

```yaml
lanes:
  local-gpu:
    driver: "llamacpp"
    base_url: "http://127.0.0.1:11434"
    max_concurrent: 1
    cache_prompt: true
    slot_affinity: true
    slot_count: 4
  openai-cloud:
    driver: "openai"
    base_url: "https://api.openai.com"
    api_key_env: "OPENAI_API_KEY"
    max_concurrent: 4
  anthropic-cloud:
    driver: "anthropic"
    base_url: "https://api.anthropic.com"
    api_key_env: "ANTHROPIC_API_KEY"
    max_concurrent: 4
  gemini-cloud:
    driver: "gemini"
    base_url: "https://generativelanguage.googleapis.com"
    api_key_env: "GEMINI_API_KEY"
    max_concurrent: 4
  openrouter:
    driver: "openai"
    base_url: "https://openrouter.ai/api"
    api_key_env: "OPENROUTER_API_KEY"
    max_concurrent: 4

routes:
  - alias: "default-code"
    match:
      requires_tools: true
    primary: "local-gpu/qwen3-coder-30b"
    fallbacks:
      - "anthropic-cloud/claude-sonnet-4-20250514"
      - "openai-cloud/gpt-4.1"

budgets:
  per_session_usd: 2.00
  daily_usd: 15.00
  monthly_usd: 120.00
  per_session_max_tokens: 500000
  on_exceed: "deny_cloud_allow_local"
```

---

## Web Search & Fetch Tools

`aid` includes optional built-in `web_search` and `web_fetch` tools that work across all local and cloud inference lanes. Both tools are disabled by default, execute in `aidd` (leaving `bwrap`/`docker` shell sandboxes network-isolated when `sandbox.allow_network: false`), classify under `tier: "network"` (`ask_user` by default, blocked in `plan-readonly`), require single-use per-call network grants, and scrub outbound queries/URLs and fetched content fail-closed.

```yaml
web_search:
  enabled: true
  provider: "searxng"                 # searxng | brave | tavily
  base_url: "http://127.0.0.1:8888"   # required for searxng; optional override for brave/tavily
  # api_key_env: "BRAVE_API_KEY"      # env var name only (defaults: BRAVE_API_KEY, TAVILY_API_KEY)
  max_results: 8                      # 1..20
  timeout: "10s"                      # up to 60s
  fetch_max_bytes: 131072             # up to 2097152 (2 MiB); >8 KiB spills to artifact_read
```

- **`web_fetch` SSRF hardening:** Rejects non-`http(s)` schemes, userinfo URLs, non-text binary responses, and private/loopback/CGNAT/link-local/metadata IPs (including after DNS resolution and redirects).
- **Policy override:** To auto-allow searches without prompting per session, add an explicit rule under `policy.rules` with `tier: "network"` (e.g., `{tool_pattern: "web_search", tier: "network", action: "allow"}`).

---

## Connecting Client Apps Through AI-d Proxy

When `aidd` is running, point any OpenAI-, Anthropic-, or Gemini-compatible tool at `http://127.0.0.1:4000`:

### OpenAI SDK, Codex, Aider, OpenCode

```bash
export OPENAI_BASE_URL="http://127.0.0.1:4000/v1"
export OPENAI_API_KEY="local"
```

### Claude Code / Anthropic SDK

```bash
export ANTHROPIC_BASE_URL="http://127.0.0.1:4000"
export ANTHROPIC_API_KEY="local"
```

### Gemini REST

```bash
curl -sS "http://127.0.0.1:4000/v1beta/models/default-code:streamGenerateContent?alt=sse" \
  -H "Content-Type: application/json" \
  -d '{"contents":[{"parts":[{"text":"Reply with OK"}]}]}'
```

### Optional AI-d Proxy Headers

| Header | Values | Purpose |
| :--- | :--- | :--- |
| `X-Aid-Client` | e.g. `claude-code`, `aider`, `my-app` | Tags trace caller in the Proxy inspector |
| `X-Aid-Mode` | `proxy` (default), `record`, `replay`, `shadow` | Controls cassette recording, replay, or shadow calls |
| `X-Aid-Shadow-Model` | `<alias>` or `<lane/model>` | Target model for shadow comparison runs |

### Quick Smoke Tests

```bash
curl -sS http://127.0.0.1:4000/v1/models
curl -sS http://127.0.0.1:4000/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model":"default-code","stream":false,"messages":[{"role":"user","content":"Reply with OK"}]}'
```

---

## TUI Controls Reference

### Keybinds & Mouse

| Input | Action |
| :--- | :--- |
| `Ctrl+O` (alias `Alt+E`) | Expand or condense model thoughts and tool turns |
| `Ctrl+T` | Toggle model thoughts independently |
| `Alt+[` / `Alt+]` | Switch between `Instances` and active `Agent` chat |
| `Alt+P` | Command palette |
| `Ctrl+M` | Select model |
| `Ctrl+N` | New instance |
| `Shift+Tab` | Cycle autonomy mode (`default-strict`, `auto-edit`, `plan-readonly`) |
| `Alt+M` | Cycle send mode (`queue`, `steer`, `interrupt`) while running |
| `Alt+C` / `Ctrl+Y` | Copy last reply |
| `Ctrl+V` | Paste clipboard into prompt |
| `Esc` | Stop active run (or clear draft / go back) |
| `Enter` (on `Proxy` page) | Open scrubbed request/response trace modal (`Tab` switches Request/Response, `Esc` closes) |
| `Alt+H` / `?` / `/help` | Toggle contextual help |
| `Ctrl+C` (x2) | Detach TUI (keeps `aidd` daemon running) |
| Click / Drag / Wheel | Navigate tabs, click `▲`/`▼` or track, drag scrollbar thumb (`█`), scroll lists |
| `Shift+Drag` (Ghostty) | Native terminal text selection (hover tracking `1003` is intentionally off) |

### Key Slash Commands

| Command | Purpose |
| :--- | :--- |
| `/view [compact\|expanded]`, `/expand`, `/collapse`, `/thoughts` | Switch transcript detail level |
| `/dirs`, `/context`, `/workspace`, `/cd <path>` | Manage primary workspace and extra context dirs |
| `/add-dir <path> [ro\|rw]`, `/rm-dir <path>` | Add or remove sandboxed context dirs live |
| `/config`, `/settings` | Open 4-tab Settings dialog (Appearance, Model & Context, MCP & JetBrains, Daemon Config incl. sandbox driver & Docker image) |
| `/export [path]` | Export scrubbed session JSON to a file (defaults to `<session>-export.json` in workspace) |
| `/mcp`, `/jetbrains` | Manage MCP servers and discover/connect JetBrains IDEs |
| `/compact [focus]`, `/autocompact [on\|off\|30%-95%]` | Compact conversation context |
| `/params`, `/set <param> <value>` | Tune sampling parameters (`temperature`, `top_p`, `top_k`, etc.) |
| `/rename [title\|auto]`, `/copy [code\|all\|draft]`, `/paste` | Session naming and clipboard helpers |

---

## Development & Verification

```bash
export PATH="$HOME/.asdf/shims:$PATH"
bazel build //... //dist:package
bazel test --test_timeout=60 //:check    # All 24 hermetic test targets
bazel test --test_timeout=60 //...        # Includes local bwrap_live_test
! bazel query 'deps(//backend/internal/gateway/...)' | grep -qi adk && echo "INV-1: PASS"

# Optional manual live eval matrix against running inference servers
AID_EVAL_MODELS="default-code" bazel test //evals:live_matrix
```

---

## For AI Agents: Automated Install & Inference Server Setup

This section provides deterministic, copy-ready steps for an AI coding agent to install AI-d, detect running personal inference servers, write a valid `~/.config/aid/config.yaml`, and verify end-to-end operation.

### Step 1: Preflight & Environment Detection

Run read-only probes first:

```bash
uname -s -m
export PATH="$HOME/.asdf/shims:$PATH"
command -v bazel && bazel --version
command -v git && git --version
command -v curl && curl --version | head -n 1
command -v jq || true
test -x /usr/bin/bwrap && echo "BWRAP=available" || echo "BWRAP=missing"
echo "CONFIG_PATH=${AID_CONFIG:-${XDG_CONFIG_HOME:-$HOME/.config}/aid/config.yaml}"
test -f "${AID_CONFIG:-${XDG_CONFIG_HOME:-$HOME/.config}/aid/config.yaml}" && echo "CONFIG_EXISTS=true" || echo "CONFIG_EXISTS=false"
```

Decision rules:
- If `BWRAP=available` on Linux, set `sandbox.mode: "strict"`.
- If `BWRAP=missing` or OS is not Linux, set `sandbox.mode: "policy-only"`.
- Do not overwrite an existing `config.yaml` without backing it up or asking the user first.

### Step 2: Auto-Discover Local Inference Servers

Probe common localhost ports without mutating any server state:

```bash
probe_url() {
  local label="$1" url="$2"
  local code
  code="$(curl -sS -m 2 -o /tmp/aid-probe.out -w '%{http_code}' "$url" 2>/dev/null || echo "000")"
  if [[ "$code" == "200" ]]; then
    echo "FOUND $label ($url)"
    head -c 300 /tmp/aid-probe.out; echo ""
  fi
}

# Distinguish Ollama (/api/tags) vs llama-swap (/running or /v1/models) on :11434
probe_url "ollama_api"       "http://127.0.0.1:11434/api/tags"
probe_url "port_11434_v1"    "http://127.0.0.1:11434/v1/models"
probe_url "llamaswap_status" "http://127.0.0.1:11434/running"

# Distinguish llama-server (/props) vs MLX-LM / LocalAI / TGI on :8080
probe_url "llamacpp_props"   "http://127.0.0.1:8080/props"
probe_url "port_8080_v1"     "http://127.0.0.1:8080/v1/models"

# Dedicated default ports
probe_url "vllm"             "http://127.0.0.1:8000/v1/models"
probe_url "sglang"           "http://127.0.0.1:30000/v1/models"
probe_url "lmstudio"         "http://127.0.0.1:1234/v1/models"
probe_url "tabbyapi"         "http://127.0.0.1:5000/v1/models"
probe_url "koboldcpp"        "http://127.0.0.1:5001/v1/models"
probe_url "jan"              "http://127.0.0.1:1337/v1/models"
rm -f /tmp/aid-probe.out
```

Map the detected service to `(driver, base_url, max_concurrent)`:

| Probe match | `driver` | `base_url` | `max_concurrent` |
| :--- | :--- | :--- | :--- |
| `ollama_api` returns 200 | `ollama` | `http://127.0.0.1:11434` | `1` |
| `llamaswap_status` returns 200 (or `port_11434_v1` without `ollama_api`) | `llamacpp` | `http://127.0.0.1:11434` | `1` |
| `llamacpp_props` returns 200 | `llamacpp` | `http://127.0.0.1:8080` | `1` (or match server `-np`) |
| `port_8080_v1` without `llamacpp_props` | `openai` | `http://127.0.0.1:8080` | `1` |
| `vllm` returns 200 | `vllm` | `http://127.0.0.1:8000` | `4` |
| `sglang` returns 200 | `vllm` | `http://127.0.0.1:30000` | `4` |
| `lmstudio` returns 200 | `openai` | `http://127.0.0.1:1234` | `1` |
| `tabbyapi` returns 200 | `openai` | `http://127.0.0.1:5000` | `1` |
| `koboldcpp` returns 200 | `openai` | `http://127.0.0.1:5001` | `1` |
| `jan` returns 200 | `openai` | `http://127.0.0.1:1337` | `1` |

Extract the first model ID from the chosen server (never invent a model name):

```bash
curl -sS "<BASE_URL>/v1/models" | jq -r '.data[0].id // empty'
```

*(For Ollama, if `/v1/models` is empty, check `curl -sS http://127.0.0.1:11434/api/tags | jq -r '.models[0].name // empty'`.)*

### Step 3: Build or Install AI-d

Option A (from source, full daemon + TUI):

```bash
git clone https://github.com/AndrewK4758/AI-d.git aid
cd aid
export PATH="$HOME/.asdf/shims:$PATH"
bazel build //backend/cmd/aidd //tui:aid_tui
bazel test --test_timeout=60 //backend/internal/config:config_test
```

Option B (self-contained Linux amd64 release via installer script, no Bazel or Node required):

```bash
curl -fsSL https://github.com/AndrewK4758/AI-d/releases/download/v0.2.1/install.sh | bash -s -- --version v0.2.1
# Installs to ~/.local/opt/aid and links ~/.local/bin/aid and ~/.local/bin/aidd
```

Option C (manual tarball download):

```bash
mkdir -p /tmp/aid-install && cd /tmp/aid-install
curl -fsSL -O https://github.com/AndrewK4758/AI-d/releases/download/v0.2.1/aid-0.2.1-linux-amd64.tar.gz
curl -fsSL -O https://github.com/AndrewK4758/AI-d/releases/download/v0.2.1/SHA256SUMS.txt
sha256sum -c SHA256SUMS.txt
tar -xzf aid-0.2.1-linux-amd64.tar.gz
# Launchers are at ./bin/aid and ./bin/aidd
```

### Step 4: Write Valid `~/.config/aid/config.yaml`

Schema contract (enforced by `backend/internal/config/config.go`):
- `lanes.<name>.driver` MUST be one of: `llamacpp`, `ollama`, `vllm`, `openai`, `anthropic`, `gemini`.
- `lanes.<name>.base_url` MUST NOT end with `/v1` (exception: OpenRouter uses `https://openrouter.ai/api`).
- Name the primary local lane `local-gpu` so `/v1/models` and default unprefixed routing select it first.
- `guardrails.secret_mode` MUST be one of: `redact`, `block`, `warn`.
- `sandbox.mode` MUST be `strict` (requires `/usr/bin/bwrap` or Docker) or `policy-only`.
- `sandbox.driver` is optional (`bwrap` default, or `docker` with optional `sandbox.docker_image`).
- `web_search` is optional (disabled by default); when `web_search.enabled: true`, `web_search.provider` MUST be `searxng`, `brave`, or `tavily`, `searxng` requires `web_search.base_url` (`http://` or `https://` without userinfo/whitespace), `web_search.api_key_env` MUST be an env var name matching `[A-Za-z_][A-Za-z0-9_]*`, `max_results <= 20`, `timeout <= 60s`, and `fetch_max_bytes <= 2097152`.
- `server.control_tcp` is optional; when set, `server.control_tcp_token_env` (or `AID_CONTROL_TCP_TOKEN`) MUST supply a non-empty bearer token with no whitespace.
- `budgets.on_exceed` MUST be one of: `deny`, `deny_cloud_allow_local`, `warn`.
- Never write raw secrets into YAML; use `api_key_env` and `control_tcp_token_env` only.

Template (replace `<SANDBOX_MODE>`, `<DRIVER>`, `<BASE_URL>`, `<MAX_CONCURRENT>`, `<MODEL_ID>`):

```yaml
server:
  proxy_listen: "127.0.0.1:4000"
  # control_tcp: "127.0.0.1:4100"
  # control_tcp_token_env: "AID_CONTROL_TCP_TOKEN"
  cassettes_dir: ""

guardrails:
  secret_mode: "redact"
  reversible_memory_map: true
  max_repair_buffer_bytes: 262144
  tag_lookahead_bytes: 32
  retry_on_malformed_tool: true

sandbox:
  mode: "<SANDBOX_MODE>"
  driver: "bwrap" # or "docker"
  bwrap_path: "/usr/bin/bwrap"
  # docker_image: "debian:bookworm-slim"
  allow_network: false
  extra_dirs: []

lanes:
  local-gpu:
    driver: "<DRIVER>"
    base_url: "<BASE_URL>"
    max_concurrent: <MAX_CONCURRENT>
    queue_timeout: "45s"
    sticky_model_window: "90s"
    switch_cooldown: "8s"
    cache_prompt: true
    slot_affinity: true
    slot_count: 4
    circuit_breaker:
      failure_threshold: 3
      open_duration: "30s"
      half_open_max_probes: 1
    retries:
      max_attempts: 2
      backoff_base: "250ms"

routes:
  - alias: "default-code"
    match:
      requires_tools: true
      max_context_tokens: 32768
    primary: "local-gpu/<MODEL_ID>"
  # Optional embeddings route predicate:
  # - alias: "*"
  #   match:
  #     endpoint: "/v1/embeddings"
  #   primary: "local-gpu/<EMBED_MODEL_ID>"

budgets:
  per_session_usd: 2.00
  daily_usd: 15.00
  monthly_usd: 120.00
  per_session_max_tokens: 500000
  on_exceed: "deny_cloud_allow_local"
```

### Step 5: Start, Validate & Smoke-Test

```bash
# 1. Inspect environment prerequisites and existing daemon state
bazel run //:daemon -- doctor

# 2. Start daemon (in a background session or separate terminal)
bazel run //:daemon -- serve --config "${AID_CONFIG:-$HOME/.config/aid/config.yaml}"

# 3. Verify daemon health
bazel run //:daemon -- status

# 4. Verify proxy model listing and non-streaming chat completion
curl -sfS http://127.0.0.1:4000/v1/models
curl -sfS http://127.0.0.1:4000/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model":"default-code","stream":false,"messages":[{"role":"user","content":"Reply with OK"}]}'

# 5. Verify headless agent run
bazel run //:daemon -- run --model default-code --json "Reply with OK"
```

### Step 6: Troubleshooting Matrix

| Symptom | Root cause | Fix |
| :--- | :--- | :--- |
| Proxy returns `404` on `/v1/models` or `/v1/chat/completions` | `base_url` ends with `/v1` (producing `/v1/v1/...`) | Strip trailing `/v1` from `lanes.*.base_url` (except OpenRouter `https://openrouter.ai/api`) |
| `sandbox` errors when invoking `shell_exec` | `/usr/bin/bwrap` missing or unprivileged user namespaces disabled | Install `bubblewrap` or set `sandbox.mode: "policy-only"` |
| Tool calls appear as raw text/XML with `llama.cpp` | `llama-server` launched without `--jinja` | Restart `llama-server` with `--jinja` (AI-d's repair FSM also recovers common DSL formats) |
| vLLM rejects requests with `tools` | Server launched without auto tool choice | Restart vLLM with `--enable-auto-tool-choice --tool-call-parser <parser>` |
| `daemon unreachable` or lock conflict | Stale process or socket at `$XDG_RUNTIME_DIR/aid/daemon.sock` | Run `aidd status` and check `pgrep -a aidd`; restart only if no active run should be preserved |
| `502 upstream_unreachable` | Inference server stopped or wrong port/auth env var | Re-run Step 2 probes and confirm `api_key_env` matches the exported environment variable |
