# TinyProxyAPI

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](./LICENSE)
[![Go Report Card](https://goreportcard.com/badge/github.com/gjj2828/TinyProxyAPI)](https://goreportcard.com/report/github.com/gjj2828/TinyProxyAPI)
[![CI](https://github.com/gjj2828/TinyProxyAPI/actions/workflows/ci.yml/badge.svg)](https://github.com/gjj2828/TinyProxyAPI/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/gjj2828/TinyProxyAPI)](https://github.com/gjj2828/TinyProxyAPI/releases)

[中文](./README.md) | Ultra-lightweight API routing proxy that forwards requests to the corresponding platform based on the model name in the request.

## Gemini native API

`POST /v1/models/{model}:{action}` and `v1beta` forward any valid action for the upstream to decide. Routing checks `[models.gemini]`, `[models]`, then the default platform. Platform aliases rewrite only the URL model segment; the body, including nested model names, is unchanged. Authenticate using either `x-goog-api-key` or the `key` query parameter, never both.

`GET /v1beta/models` and `GET /v1/models` with Gemini credentials list all configured models, paginated with `pageSize` and `pageToken`; inclusion does not guarantee Gemini or upstream support. Manually enabled raw request logs contain client credentials and bodies.

```sh
curl -X POST "http://localhost:3178/v1beta/models/fast:generateContent" -H "x-goog-api-key: local-key" -H "Content-Type: application/json" -d '{"contents":[]}'
curl -N -X POST "http://localhost:3178/v1beta/models/fast:streamGenerateContent?alt=sse" -H "x-goog-api-key: local-key" -H "Content-Type: application/json" -d '{"contents":[]}'
```

## Background

Different API proxy providers offer different model routing options at different rates: some offer `luna` forwarding but at higher multipliers, while others only have `terra`/`sol`/`astra` at lower rates. Requests routed through CPA proxies are often blocked or flagged by these services. TinyProxyAPI solves this by acting as a **pass-through** proxy — besides the Host and Authorization headers that must be replaced for routing, all other headers and the entire request body are forwarded unchanged, making forwarded requests appear nearly identical to direct ones and avoiding anti-fraud detection on the proxy services. You can aggregate multiple proxy providers and route different models to the most cost-effective provider by editing `config.toml`, with no changes needed on the Codex client side. (The one exception: when a platform declares [model aliases](#upstream-model-name-rewriting-model-aliases), the top-level `model` field of the request body is rewritten to the upstream real name; the rest of the body is still forwarded byte for byte.)

## Features

- **Pass-Through** - Uses `httputil.ReverseProxy`, forwarding Body unchanged while only modifying routing-required headers (Host and Authorization), with no content inspection; the only exception is the optional model name rewrite (see "Upstream Model Name Rewriting")
- **Multi-Protocol** - Supports `responses` (`/v1/responses`, `/v1/responses/input_tokens`, `/v1/alpha/search`), `openai` (`/v1/chat/completions`), `anthropic` (`/v1/messages`, `/v1/messages/count_tokens`), and native `gemini` model operations, forwarding each request unchanged to the same upstream endpoint
- **Flexible Routing** - Full model name matching via TOML configuration; per-protocol override lets the same model route to different platforms per protocol
- **Platform Abstraction** - Multiple models on the same platform share base_url and api_key
- **Model Aliases** - Optionally declare a "client model name -> upstream real model name" table per platform; the top-level `model` field of the request body is rewritten before forwarding while the client-visible name stays unchanged
- **Platform Rate Limit** - Optionally set `rpm` (requests per minute) per platform; excess requests queue inside the proxy instead of getting a 429
- **Hot Reload** - Changes to `config.toml` take effect on save (via cross-platform fsnotify); Linux can also trigger with SIGHUP
- **Auto-Initialization** - Automatically creates a default `config.toml` if missing. Windows opens an editor. Linux prints the path and exits
- **System Tray** - On Windows, hides the console window and manages the program via tray icon (show/hide log window, open config file, exit)
- **Log Window** - View program runtime logs, with optional auto-show on startup
- **Request Debug Log** - Optionally enabled from the tray menu; appends every incoming client request (headers + raw body) to a separate file, off by default and never remembered across restarts

> **Supported endpoints**: `/v1/responses`, `/v1/responses/input_tokens` (OpenAI Responses API, used by Codex), `/v1/alpha/search` (Codex standalone web search), `/v1/chat/completions` (OpenAI Chat Completions API), and `/v1/messages`, `/v1/messages/count_tokens` (Anthropic Messages API), plus `POST /v1/models/{model}:{action}` and `POST /v1beta/models/{model}:{action}` (Gemini native model operations). Requests are forwarded unchanged to the same upstream endpoint, with only Host and auth headers replaced (Anthropic uses `x-api-key` automatically); when a platform declares a model alias table, the original protocols rewrite the top-level `model` in the body and Gemini rewrites the model segment in the URL.

## Quick Start

See [Linux setup](#linux) or [Windows setup](#windows).

### Configuration File

```toml
# config.toml
allowed_keys = ["your-client-key-here"]

[server]
addr = "127.0.0.1:3178"

[default]
platform = "openai"

[platforms]
# To enable rate limiting, uncomment the example below and replace it with your own platform (do not reuse a platform name from above):
# "my-platform" = { base_url = "https://api.openai.com", api_key = "sk-your-key", rpm = 60 }
"openai" = { base_url = "https://api.openai.com", api_key = "sk-your-key" }
"anthropic" = { base_url = "https://api.anthropic.com", api_key = "sk-ant-your-key" }

[models]
# Generic mapping: model -> platform, used when no per-protocol override applies
"gpt-4o" = "openai"
"gpt-4o-mini" = "openai"
"claude-sonnet-4-20250514" = "anthropic"

# Optional: per-protocol override, takes precedence over [models]
# Protocol name is determined by the client endpoint: responses / openai / anthropic / gemini
# [models.responses]
# "gpt-4o" = "anthropic"
```

> **Protocol note**: the client endpoint determines the protocol, and the request is forwarded unchanged to the same upstream endpoint —
> `POST /v1/responses`, `POST /v1/responses/input_tokens`, `POST /v1/alpha/search` → `responses`, `POST /v1/chat/completions` → `openai`, `POST /v1/messages`, `POST /v1/messages/count_tokens` → `anthropic`, and `POST /v1/models/{model}:{action}` and `POST /v1beta/models/{model}:{action}` → `gemini`.
> Routing matches `(protocol, model) → platform`: first `[models.<protocol>]`, then `[models]`, then the `[default].platform` fallback.
> So the same model name can point to different platforms across protocols. When forwarding to an Anthropic upstream the proxy uses `x-api-key` (adding a default `anthropic-version` if missing) and never leaks client credentials.

> **Codex built-in web search**: `/v1/alpha/search` is the standalone search endpoint used by newer Codex CLI versions; both request and response bodies are forwarded unchanged, and model resolution follows the `responses` segment (`[models.responses]` → `[models]` → `[default].platform`). It requires the upstream platform to implement the endpoint itself — relays that only support `/v1/responses` will answer this request with 404, which is an upstream capability gap rather than a proxy issue.

### Ordered Multi-Platform Rotation

The mapping values in `[models]` and `[models.<protocol>]` accept two forms:

```toml
# A string = a single platform (exactly the same as legacy configs)
"agnes-3.0-flash" = "agnes"

# An array = rotate through multiple platforms in order
"agnes-3.0-flash" = ["agnes", "agnes-01", "agnes-02"]
```

- **Strict sequential cycling**: requests cycle through the array strictly in order — the 1st request goes to `agnes`, the 2nd to `agnes-01`, the 3rd to `agnes-02`, the 4th back to `agnes`, and so on. Each model, each protocol, and the generic mapping versus per-protocol mappings each keep their rotation position independently; none of them interfere with each other.
- **No retry, no failover**: whatever the upstream returns (including 5xx), the proxy neither retries nor fails over to the next platform — the upstream response is passed through to the client unchanged. After a failure, the next request simply continues the normal rotation with no compensation.
- **Auth failures do not advance the position**: a local auth failure (401) happens before the rotation choice and advances no position; once auth passes, the rotation position advances as usual — for example, hitting a platform id missing from `[platforms]` returns a local 404, but the position has already advanced, so the next request continues the rotation.
- **RPM queues on the selected platform**: the per-platform rate limit applies only to the platform selected for this request — when its quota is exhausted the request waits in the proxy's internal queue instead of skipping to the next platform.
- **Each rotating platform should stand for an independent upstream account/quota**: when several platform ids point at the same upstream API key they do **not** share a local rate-limit bucket (each id has its own bucket), so make sure every platform in a rotation array corresponds to a distinct account/quota.
- **Failure logging**: every non-2xx response (upstream 4xx/5xx and local 401/404/400 alike) is recorded in the regular runtime log with the protocol, model, platform and status code; successful requests are not logged. This failure log is independent of the "record requests to file" feature and does not copy request bodies. RPM rate-limiter internal errors return 503; when a client cancels while waiting, no HTTP response is written.
- **`owned_by` for `GET /v1/models`**: for a multi-platform model, `owned_by` returns all candidate platform IDs comma-separated in configured order (e.g. `agnes,agnes-01,agnes-02`); single-platform models are unchanged.

### Upstream Model Name Rewriting (Model Aliases)

The same client-side model name may map to different real model names on
different upstreams. A platform can declare an alias table
"client model name -> upstream real model name"; the proxy rewrites the
top-level `model` field of the request body before forwarding, so clients
(Codex CLI, SDKs, ...) keep using a stable name and never need to track
upstream renames.

```toml
[platforms.intern-ai]
base_url = "https://discovery-api.intern-ai.org.cn"
api_key = "your-intern-ai-key"

[platforms.intern-ai.model_aliases]
"deepseek-flash" = "deepseek-v4.1-flash-1017"

[models]
"deepseek-flash" = "intern-ai"
```

- **The alias table lives under the platform** and only affects requests routed to
  that platform. With round-robin, whichever platform is picked uses that
  platform's table.
- **Alias lookup is independent of the routing source**: protocol overrides
  (`[models.<protocol>]`), the generic map (`[models]`) and the default-platform
  fallback (`[default].platform`) all use the same per-platform table.
- **A miss is not an error**: if the model is not in the table, or the mapped name
  equals the original, the body is forwarded unchanged. Platforms without
  `model_aliases` behave exactly as before this feature existed.
- **Config validation**: an empty alias key or value makes config loading fail
  with an error instead of being silently ignored.
- **Only the top-level `model` field is rewritten**; every other byte of the body
  is preserved. It applies to the original endpoints (`/v1/responses`,
  `/v1/responses/input_tokens`, `/v1/alpha/search`, `/v1/chat/completions`,
  `/v1/messages`, `/v1/messages/count_tokens`).
- **The rewrite target follows the parsing rules**: the proxy resolves the client
  model name with the standard JSON rules, and the rewrite hits that very key
  (key names are matched case-insensitively; for duplicated keys the last
  effective value wins).
- **Responses are not rewritten**: the upstream `"model":"deepseek-v4.1-flash-1017"`
  reaches the client as-is. `GET /v1/models` also lists client-visible names and
  never exposes upstream names.
- **The request log records the original inbound body** (the name the client
  sent); the rewrite happens only on the outbound side.

> ⚠️ **TOML Gotcha**: `allowed_keys` is a top-level key and must be placed **before all `[table]` sections**.
> If placed after `[default]`, it gets grouped into the `[default]` table, but since the `DefaultConfig` struct has no `AllowedKeys` field, the value is **silently ignored**, causing all client keys to be rejected by the whitelist and the proxy returns 401 `invalid api key`.

### Platform Rate Limit (RPM)

Adding an optional `rpm` (requests per minute) to a platform makes the proxy queue excess requests locally, so that **no rolling 60-second window ever sends more than `rpm` requests upstream**—exactly how upstream account quotas are counted, so upstream 429s are avoided.

- **Platform-level quota**: every model routed to the platform and every client API key share the same quota (they all map to the same upstream API key).
- **Wait, never reject**: excess requests queue inside the proxy in FIFO order and are forwarded only once the window frees up. The proxy never returns 429 because of queueing.
- **No `rpm` means unlimited**: behavior is identical to not configuring it; `rpm = 0` is the same.
- **Only requests actually sent upstream count**: local auth failures (401), unconfigured models (404) and malformed bodies (400) never consume quota.
- **Client disconnects**: a request whose client disconnects while waiting leaves the queue without consuming quota.
- **Hot reload**: changes to `config.toml` take effect on save. Adjusting the limit never clears the already-used quota, so **lowering** it (but keeping it above 0) will not suddenly flood the upstream.
- ⚠️ **Removing `rpm` (or setting it to 0) immediately releases every queued request for that platform and disables the limit**—that is precisely the operation most likely to flood the upstream, so use it with care.

To enable the limit, add the `rpm` field to the platform configuration (see the example below); without it the platform is not limited at all:

```toml
[platforms]
# This platform shares a 60 requests/minute quota; excess requests queue inside the proxy
"openai" = { base_url = "https://api.openai.com", api_key = "sk-your-key", rpm = 60 }
```

> `rpm` must be a non-negative integer; a negative value makes config loading fail with an error dialog.

### Log Window and Log File

The log window opened from the tray menu ("Show log") keeps the **most recent 1000 log lines** by default. When that limit is exceeded, the oldest half is dropped so the window cannot grow without bound.

- **Scrollable and self-following**: the window has a vertical scrollbar; new lines are appended at the end and, while the viewport sits at the bottom, it follows the newest line automatically.
- **Scrolling up pauses following**: after you scroll up manually, new lines no longer steal the viewport (you can read old logs undisturbed); scrolling back to the bottom resumes auto-following.
- **Configurable**: the line limit is controlled by `[log].max_lines`; saving `config.toml` applies it **automatically** (the window is trimmed on the next UI refresh).

Logs are also written to disk, by default to `~/.tinyproxyapi/logs/tinyproxyapi.log`, and are **kept across restarts**. The file rotates by **size**: each file grows to at most 1MB by default, then rotates into a backup (`tinyproxyapi.log.1`, `.2`, ...), so **with the default settings** disk usage has a hard upper bound (`max_file_mb = 0` disables rotation by size — the file then only grows and there is no upper bound).

| Key | Default | Description |
|---|---|---|
| `max_lines` | `1000` | Maximum number of **hard lines** kept in the window (a log entry that contains embedded newlines counts as several lines); the oldest half is dropped when exceeded. `0` means unlimited |
| `log_to_file` | `true` | Whether logs are written to the log file; `false` writes to the window only |
| `max_file_mb` | `1` | Size limit of a single log file in MB; the file rotates when exceeded. `0` disables rotation by size |
| `keep_files` | `3` | Total number of log files kept (**including the current file**); the default means the current file plus 2 backups |

```toml
[log]
max_lines = 1000
log_to_file = true
max_file_mb = 1
keep_files = 3
```

- **Disk usage upper bound** ≈ `keep_files × max_file_mb` (about 3MB by default). `keep_files = 3` means the current file plus 2 historical backups, not 3 historical files. Rotation triggers when "current size + length of this write" exceeds the limit, so the current file may exceed `max_file_mb` by at most one log entry; with `max_file_mb = 0` there is no rotation and therefore no upper bound.
- **`keep_files = 0`** is normalized to **1** by the configuration layer, i.e. only the current file is kept and no backup is retained.
- **Negative values are a configuration error**: a negative `max_lines`, `max_file_mb` or `keep_files` makes config loading fail with an error dialog (same handling as a negative `rpm`).
- **Hot reload**: a change to `max_lines` takes effect automatically; `log_to_file = false` closes the file right away and no file is written afterwards; changes to `max_file_mb` and `keep_files` take effect **at the next rotation**.
- **Startup marker**: every start writes a line `===== TinyProxyAPI started 2026-11-05 12:00:00 =====` at the **beginning of the content written by that run**, making different runs easy to tell apart. The log file is opened in append mode and is kept across restarts, so the marker of the second start appears **after** the previous run's content, not at the very beginning of the file.
- **Graceful degradation**: if writing the log file fails (disk full, unwritable directory, ...), the program keeps **retrying**; only after **3 consecutive failures** does it fall back to window-only logging, and the proxy keeps running normally.
- **A failed rotation does not degrade anything**: when the rotation itself fails (for example the backup file is held open by another program), the current log entry has **already been written** to the current file, so file logging keeps working and only a warning is added to the window.

### Request Debug Log (Record Requests to File)

When you need to find out what a client actually sent, check the "Record requests to file" (记录请求到文件) item in the tray icon's right-click menu (it sits below "Show log on startup" (日志启动时显示) and above "Exit" (退出)).

- **Off by default, and the state is not remembered**: the program always starts with recording off; the toggle lives in the process only — it is not written to `state.json`, and there is no matching `config.toml` option.
- **Every incoming request is recorded**: **all** HTTP requests received by TinyProxyAPI are recorded — including `GET /v1/models`, unknown paths (404), authentication failures (401), malformed request bodies (400) and normal forwards; it makes no difference whether the request was forwarded successfully.
- **What is recorded**: the request method / path / HTTP version, **all request headers** and the **complete raw request body**. Sensitive fields such as `Authorization`, Cookie and `x-api-key` are kept **verbatim, without redaction**; the body is **not JSON-formatted, not truncated and has no size limit**, and is recorded as request-body payload bytes.
- **Format boundaries**: Go canonicalizes header names and writes them in lexical order, so the client's original casing and order cannot be recovered; chunked framing is not preserved, only the decoded payload bytes are recorded; an explicit `Content-Length: 0` cannot be distinguished from an omitted header.
- **File location**: `~/.tinyproxyapi/logs/requests.log` (using the same directory-resolution rules as `TINYPROXYAPI_HOME`).
- **Always appended**: the file is only appended to — it is **never rotated**, produces no backups and is never cleaned up automatically; after a restart, recording continues by appending to the existing content.
- **Turning it off stops it immediately**: unchecking the item stops recording at once and releases the file handle. To clean up old records, uncheck the item first and then delete `requests.log` manually.
- **Failures do not break other requests**: if the file cannot be opened or a write fails, a warning is shown in the log window while the current request and proxying continue as usual; if the file cannot be opened, the menu automatically returns to unchecked. If reading the request body is interrupted, the bytes already read and an error marker are written to `requests.log`, a warning is shown in the log window, and the original read error is passed unchanged to the downstream handler (**so that request may itself fail**), while the proxy keeps serving other requests normally.

> ⚠️ **Sensitive file**: the recording contains complete API keys, cookies and request contents. Treat it as a sensitive file — do not share it casually and do not commit it to the repository.

### Running

#### Linux

Use the `linux-amd64` archive for `x86_64` or `linux-arm64` for `aarch64` (check with `uname -m`). Extract the archive and enter its directory. The binary needs no desktop or Go runtime. Install the system CA certificates for HTTPS upstreams.

```bash
# Only when building from source (Go 1.26.5+)
CGO_ENABLED=0 go build -trimpath -o TinyProxyAPI .
```

Copy your existing Windows `config.toml` into the current directory. If the file is missing, run `./TinyProxyAPI` once to generate it and exit. Replace the sample `allowed_keys` and upstream `api_key` values and configure your models before starting.

```bash
chmod 600 config.toml
./TinyProxyAPI -config ./config.toml
```

Relative paths use the current working directory on Linux. The new template listens on `127.0.0.1:3178`. An existing `:3178` listens on all interfaces. Check the address before migrating. For remote access, restrict traffic with a firewall and use TLS.

Check the local model list in another terminal using a value from `allowed_keys`. This only tests local authentication and configuration.

```bash
curl -fsS http://127.0.0.1:3178/v1/models -H 'Authorization: Bearer your-client-key'
```

Linux logs to stderr and optionally to `~/.tinyproxyapi/logs/tinyproxyapi.log`. The tray, editor and log window are Windows features. The Linux flag `-request-log` enables unredacted headers and bodies in `requests.log` for this process. Leave it off unless debugging. Ctrl+C or SIGTERM allows up to 30 seconds for active requests to finish.

#### Optional systemd user service

Stop the foreground process first. Run these commands as the service user. For upgrades, keep any existing service configuration and restart the service after updating the binary.

```bash
install -Dm755 TinyProxyAPI ~/.local/bin/TinyProxyAPI
test -e ~/.config/tinyproxyapi/config.toml || install -Dm600 config.toml ~/.config/tinyproxyapi/config.toml
install -Dm644 deploy/tinyproxyapi.service ~/.config/systemd/user/tinyproxyapi.service
systemctl --user daemon-reload
systemctl --user enable --now tinyproxyapi
systemctl --user status tinyproxyapi
journalctl --user -u tinyproxyapi -f
```

Edit `~/.config/tinyproxyapi/config.toml` for the service. Save to reload or run `systemctl --user reload tinyproxyapi`. The unit starts at login. To start at boot and keep running after logout, an administrator can run `sudo loginctl enable-linger "$USER"` from the service account.

#### Windows

```powershell
# Windows build (hidden console window)
.\build.cmd

# Run
.\TinyProxyAPI.exe -config config.toml
```

> **Use `build.cmd`, not `build.ps1` directly.**
> `build.cmd` is a thin wrapper that runs `build.ps1` with `-ExecutionPolicy Bypass`.
> If your PowerShell execution policy is the default `RemoteSigned` and the `.ps1` file
> carries a Low mandatory integrity label (some sandboxed tooling labels a whole directory
> tree this way), PowerShell treats the file as not-local and demands an Authenticode
> signature — so a plain `.\build.ps1` fails with "not digitally signed".
> Batch files are not subject to the execution policy, so `build.cmd` loads fine.

> **Run the build from a normal PowerShell window.** `build.ps1` finishes with
> `icacls TinyProxyAPI.exe /setintegritylevel M`, which resets the executable's integrity
> label to Medium. Windows gives a process the *lower* of the caller's and the file's
> integrity level, so the exe inherits the workspace's Low label; a Low-IL process is
> restricted by UIPI and cannot send window messages to Explorer's notification area, so
> `Shell_NotifyIcon` always fails — the program exits with "failed to create tray icon".
> Building inside a Low-integrity environment makes the script warn; the resulting exe then
> cannot create its tray icon until you run
> `icacls TinyProxyAPI.exe /setintegritylevel M` from a normal PowerShell window.

> Or build manually: `go build -ldflags="-H windowsgui" -o TinyProxyAPI.exe .`
> On Windows, `go build -o name .` does not automatically append `.exe`, you must specify it explicitly.
> A manual build does **not** reset the integrity label, so the tray icon may fail to appear.

### Request Examples

**List Models:**
```bash
curl http://localhost:3178/v1/models
```

**Responses (OpenAI Responses API):**
```bash
curl -X POST http://localhost:3178/v1/responses \
  -H "Content-Type: application/json" \
  -d '{"model": "gpt-4o", "input": "Hello"}'
```

**Chat Completions (OpenAI Chat Completions API):**
```bash
curl -X POST http://localhost:3178/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-client-key" \
  -d '{"model": "gpt-4o", "messages": [{"role": "user", "content": "Hello"}]}'
```

**Messages (Anthropic Messages API):**
```bash
curl -X POST http://localhost:3178/v1/messages \
  -H "Content-Type: application/json" \
  -H "x-api-key: your-client-key" \
  -d '{"model": "claude-sonnet-4-20250514", "max_tokens": 1024, "messages": [{"role": "user", "content": "Hello"}]}'
```

**Token Counting (Anthropic Messages API):**
```bash
curl -X POST http://localhost:3178/v1/messages/count_tokens \
  -H "Content-Type: application/json" \
  -H "x-api-key: your-client-key" \
  -d '{"model": "claude-sonnet-4-20250514", "messages": [{"role": "user", "content": "Hello"}]}'
```

**Token Counting (OpenAI Responses API):**
```bash
curl -X POST http://localhost:3178/v1/responses/input_tokens \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-client-key" \
  -d '{"model": "gpt-4o", "input": "Hello"}'
```

## Configuration Hot Reload

**Auto-applies on save** - The program monitors the config file via fsnotify, cross-platform (Windows / Linux).

On Linux, set `PID` to the target process ID to reload manually. Restart to change the listening address.

```bash
kill -HUP "$PID"
```

## System Tray (Windows)

After startup, an icon appears in the system tray. Right-click menu provides:

| Menu Item | Function |
|-----------|----------|
| Show Log | Check to show the log viewer window |
| Show log on startup | Check to auto-show log window on next startup |
| Record requests to file (记录请求到文件) | Check to append received client requests to `requests.log` (off by default, state not remembered) |
| Start on boot (开机自启动) | Check to start automatically after Windows sign-in (state lives in the Windows registry, off by default) |
| Open Config File | Opens `config.toml` using the associated system editor (fallback to Notepad) |
| Exit | Close the program |

- Left-click the tray icon to toggle log window visibility (replaces the old double-click behavior)
- Clicking the minimize button hides the window to the tray

> **"Failed to create tray icon" on startup?** Run `icacls TinyProxyAPI.exe` first. If the
> output contains `Mandatory Label\Low Mandatory Level`, the exe inherited the workspace's
> Low integrity label; fix it with `icacls TinyProxyAPI.exe /setintegritylevel M` from a
> normal PowerShell window. See the comments in [build.ps1](./build.ps1) for the rationale.

### Screenshots

Right-click the system tray icon to show the log window, configure whether it is shown at startup, or exit the program:

![TinyProxyAPI tray menu](./docs/screenshots/tray-menu.png)

The log window displays server startup messages, configuration reloads, and runtime errors:

![TinyProxyAPI log window](./docs/screenshots/log-window.png)

### UI State

The "Show log on startup" setting is **not managed by `config.toml`**, but controlled via the tray menu and saved in `~/.tinyproxyapi/state.json` in the user's home directory, defaulting to show on startup.

`config.toml` is always read-only — the program never writes back to it, your comments and formatting are preserved.

### Start on boot

Checking "Start on boot" (开机自启动) in the tray menu registers the program in the current
user's Windows startup items, so it runs in the background automatically at the
next Windows sign-in, without having to double-click the exe by hand.

- The switch state is stored in the registry only; the program **never writes** to `config.toml`.
- Registry location: `HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Run`,
  value name `TinyProxyAPI`, whose content is the quoted absolute path of the exe.
- Using `HKEY_CURRENT_USER` (instead of `HKLM`) requires no administrator privileges and the
  change only affects the current user; you can see it and disable it manually at any time in
  the "Startup" tab of Task Manager.
- Unchecking the item deletes the value.
- If you point `-config` at a config file outside the exe's directory, the startup entry
  carries a `--config "<config file path>"` argument, so the program still loads the same
  config at boot.
- If the exe is moved or renamed, the startup entry is corrected back to the current path
  automatically on the next run.
- If the startup entry points at another exe that still exists (for example, one you edited
  by hand), the program does not rewrite it on its own — it only prints a single line in the
  log window.
- If `config.toml` is missing when starting automatically at boot, the program prompts and
  opens the config file exactly as before.

### Port already in use

At startup the program first binds the listening port from its configuration. If that port
is already in use (usually because the main instance is still running), it shows a modal
dialog titled 「启动失败」 (Start failed) reading 「端口 :3178 已被占用，程序可能已经在运行」
("Port :3178 is already in use; the program may already be running") and **exits**,
**leaving** no tray icon behind — avoiding the false "icon present but actually not
listening" running state.

### Regenerating the Icon

The tray icon is generated by `tools/genicon` and embedded into `rsrc_windows_amd64.syso`. Single-file distribution, no external icon files needed:

```bash
go run ./tools/genicon
rsrc -manifest TinyProxyAPI.exe.manifest -ico icon.ico -o rsrc_windows_amd64.syso
```

Both `icon.ico` and `rsrc_windows_amd64.syso` need to be committed.

> **Note**: The GROUP_ICON resource ID assigned by `rsrc` depends on the number of image entries in the ICO file, not a fixed value. If you modify `tools/genicon/` and the entry count changes, you must update the `iconResourceID` constant in `tray/tray.go` — after building the exe, run `go run ./tools/resid TinyProxyAPI.exe` to read the actual ID and verify.

## Project Structure

```
TinyProxyAPI/
├── main.go            # Shared proxy, hot reload and logging
├── main_linux.go      # Linux command line and shutdown
├── main_windows.go    # Windows GUI and tray
├── deploy/tinyproxyapi.service # systemd user service
├── main_autostart.go  # Start-on-boot wiring (tray menu ↔ registry)
├── main_listen.go     # Listening socket setup (fails fast when the port is taken)
├── config/
│   ├── loader.go      # Config loading (read-only, never writes back to config.toml)
│   └── template.go    # Default config template and auto-initialization
├── state/
│   └── state.go       # UI state read/write (state.json)
├── handler/
│   ├── proxy.go       # Request handling and forwarding
│   ├── failurelog.go  # Failure logging (protocol / model / platform / status code)
│   ├── gemini_path.go # Gemini endpoint parsing (model:action)
│   ├── gemini_auth.go # Gemini credential detection (x-goog-api-key / key query parameter)
│   └── gemini_models.go # Gemini model listing (paginated)
├── matcher/
│   └── matcher.go     # Route matching
├── routing/
│   └── routing.go     # Multi-platform rotation registry (positions survive hot reload)
├── modelalias/
│   └── modelalias.go  # Top-level `model` field rewriting (model aliases)
├── limiter/
│   ├── limiter.go     # Platform-level RPM limit (rolling window + FIFO queue)
│   └── registry.go    # Limiter registry (same quota reused across hot reloads)
├── requestlog/
│   ├── requestlog.go  # Request debug recording (writes requests.log)
│   └── middleware.go  # Request recording middleware
├── logfile/
│   └── logfile.go     # Rotating log file writer
├── signal/
│   ├── sighup.go      # SIGHUP signal handling (Linux)
│   └── watcher.go     # fsnotify file watching (cross-platform)
├── autostart/
│   └── autostart.go   # Start on boot (HKCU Run key read/write and command line)
├── tray/
│   ├── tray.go        # System tray management
│   ├── logwindow.go   # Log window
│   ├── logledger.go   # Line accounting and trimming for the log window
│   └── editwin.go     # Win32 edit-control primitives for the log window
├── tools/
│   ├── genicon/       # Generate icon.ico
│   └── resid/         # Read icon resource ID from exe
├── config.toml        # Config file (contains secrets, not committed)
├── config.toml.example  # Config template
├── icon.ico           # Icon resource, embedded in rsrc_windows_amd64.syso
├── rsrc_windows_amd64.syso # Embedded resources (icon + manifest), linked at build time
├── build.cmd          # Windows build entry point (recommended)
├── build.ps1          # Windows build script (invoked by build.cmd)
└── TinyProxyAPI.exe.manifest # Common Controls manifest
```

## Dependencies

- Go 1.26.5+
- github.com/pelletier/go-toml/v2
- github.com/fsnotify/fsnotify
- github.com/lxn/walk (system tray)
- github.com/lxn/win (Win32 control primitives)
- golang.org/x/sys (system calls)

## License

This project is licensed under the [MIT License](./LICENSE).
