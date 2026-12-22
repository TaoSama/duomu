<p align="center"><picture><source media="(prefers-color-scheme: dark)" srcset="web/icon-dark.svg"><img src="web/icon.svg" width="72" alt="Duomu"></picture></p>

<h1 align="center">Duomu</h1>

<p align="center"><b>Control your coding agents from your phone or desktop</b><br>
Claude Code · Codex · Antigravity · Built-in assistant: Duomu</p>

<p align="center">
<a href="#quick-start">Quick Start</a> ·
<a href="#android-companion">Android Companion</a> ·
<a href="#automation-extensions--marketplace">Extensions</a> ·
<a href="https://github.com/TaoSama/duomu/releases">Releases</a> ·
<a href="#license--attribution">License</a> ·
<b>English</b> | <a href="README.zh-CN.md">中文</a>
</p>

Duomu lets you continue Claude Code, Codex, and Antigravity sessions running on your computers straight from your phone or browser — check progress, handle terminal confirmations, and review deliveries without sitting at a terminal. Or hand goals directly to **Duomu**'s built-in super-agent (the Router) so it picks the right machine and agent, runs parallel workers, tracks long-running tasks, and brings back concise briefs and tap-ready decisions in one conversation.

<p align="center"><img src="docs/img/demo.webp" alt="Choosing a computer and reasoning effort in Duomu, sending a task to Duomu, reviewing worker reports, and replying with one tap" width="900"></p>

## Highlights

- **Connect multiple computers, no open ports on nodes** — Run one `hub` on an always-on macOS or Linux computer (listens on `0.0.0.0:7788` by default and must be reachable by your browsers and nodes) and join other machines with `duomu node` over outbound `yamux` tunnels (nodes need no open inbound ports or SSH, work behind NAT, and reconnect automatically). Monitor online status, agent counts, CPU, memory, network, tokens, and disk in *Devices → Computers*, update nodes from the UI, and federate multiple isolated hubs into one sidebar.
- **One Web UI & PWA across phone and desktop** — Single Go binary with an embedded zero-CDN frontend. Add to Home Screen on mobile (requires HTTPS) or install as a standalone desktop app via a node's local `http://127.0.0.1:17788` proxy. Includes 4 built-in appearance themes, light/dark modes, cross-device synced read markers, collapsible delivery receipts, and Web Push alerts (requires a secure context: HTTPS, or a node's local `127.0.0.1` loopback) that jump straight to pending decision cards.
- **Task supervision & delivery tracking** — Dock or pin the active Task Panel beside or above the main chat, inspect linked GitHub PRs side by side, and let Duomu track long-running workers with evidence-backed follow-up checks (`duomu task`) and stall detection across Router restarts.
- **Rich text, diagrams, HTML cards & built-in reader** — Render callouts, `kpi` and `timeline` blocks, offline `mermaid` diagrams (with clickable `@note` annotations, pan/zoom, and SVG download), sanitized `svg` graphics, sandboxed `html-card` previews, collapsible `<details>`, and TSV/Markdown table copy. Open linked files and folders in the built-in reader with directory navigation, an image gallery, offline caching, and text-selection quoting into the composer.
- **Direct agent control & external session takeover** — Launch agents or terminals on any machine, switch between Chat, Live Screen, and Logs, change models in place for idle Codex (0.164+) and Antigravity sessions, use `/` command and skill completion, answer terminal prompts as tap-ready cards, and take over sessions running in other terminals or desktop apps inside `herdr`.
- **Built-in extensions, custom schedules & marketplace** — Includes Feishu/Lark (as yourself), WeChat (iLink), Workbench, and Subscription Usage out of the box, plus custom multi-time schedules (`daily 09:00,18:00`, `weekdays`, `weekly`, `every`, `in`, `at`), webhooks, and a GitHub-backed extension marketplace.
- **Android Companion (Android 16+)** — Native Android app that pairs over HTTPS with a single link, summarizes pending decisions, running tasks, and inbox items, supports in-app decision replies, a home-screen widget, ongoing status notifications, background SSE sync, and built-in official release updates.

## Screenshots

<table>
<tr>
<td width="62%"><img src="docs/img/hero-light.webp" alt="Project-grouped sidebar, Duomu dispatch picker, and worker reports"><br><sub><b>Chat with Duomu</b>: find sessions by project, configure per-message dispatch, and review worker reports.</sub></td>
<td width="19%"><img src="docs/img/phone-list.webp" alt="Pending confirmation sessions in the mobile list"><br><sub><b>Mobile list</b>: jump to Needs You items or filter by computer and agent.</sub></td>
<td width="19%"><img src="docs/img/phone-ask.webp" alt="Tap-ready decision card on mobile"><br><sub><b>Decision cards</b>: inspect a pending command and reply in one tap.</sub></td>
</tr>
<tr>
<td colspan="3"><img src="docs/img/agent.webp" alt="Codex conversation showing model, context usage, and tool steps"><br><sub><b>Agent chat</b>: inspect model, thinking effort, context usage, and structured tool steps.</sub></td>
</tr>
</table>

More screenshots: [Session Menu](docs/img/hero-dark.webp) · [Device Monitoring](docs/img/devices.webp) · [Live Screen](docs/img/screen.webp) · [Automation & Memory](docs/img/memory.webp)

## Quick Start

Duomu supports **macOS** and **Linux** (`amd64` / `arm64`). For seamless upgrades, the CLI binary remains `duomu` and its data directory remains `~/.duomu`. The installer downloads the release binary to `~/.local/bin/duomu`, verifies SHA-256 checksums when published, installs and starts `herdr` along with agent integrations for tools present on the machine, and registers a background service (`launchd` on macOS, `systemd --user` on Linux).

### 1. Start the hub

Run on an always-on computer:

```bash
curl -fsSL https://duomu.taoai.site/install.sh | sh -s -- hub
```

Open the URL printed by the installer and sign in for the first time with the master token stored in `~/.duomu/token`. To set the public or LAN address used in QR codes, pairing links, and signed file download links, append `--url https://your-host.example.com` (or `http://<lan-ip>:7788`). On Linux, run `loginctl enable-linger` once so the user service keeps running after logout.

### 2. Pair your phone or browser

Run `duomu pair` on the hub, or open *Devices → Connect* in a logged-in browser. Scan the QR code, enter the one-time 8-character pairing code (valid for 10 minutes), or copy the pairing link. Installing as a mobile PWA (Add to Home Screen with service worker) and enabling Web Push from a phone or remote browser require accessing the hub over **HTTPS** (configured via `--url https://…` behind an HTTPS reverse proxy or tunnel; desktop access via a node's local `127.0.0.1` loopback also qualifies as a secure context).

### 3. Join other computers

**First-time install (with background service):** Open *Devices → Connect* and click **Generate join command**, then run the installer script on the computer you want to join:

```bash
curl -fsSL https://duomu.taoai.site/install.sh | sh -s -- node --hub http://192.168.1.20:7788 --code YOUR_CODE
```

Paired through the installer script, the node saves its connection settings in `~/.duomu/node.json` and runs as a background service (`launchd` on macOS, `systemd --user` on Linux).

**If `duomu` is already installed:** Run `duomu pair --computer` on the hub, then run the printed `duomu node --hub … --code …` command directly on that computer (running `duomu node` directly saves `~/.duomu/node.json` and runs in the foreground without registering a background service).

Every paired phone, browser, or computer gets its own revocable token in *Devices*. For cross-network access, place the hub behind Tailscale, a VPN, or an HTTPS reverse proxy.

### 4. Install as a desktop app (optional)

Any computer running `duomu node` also serves the same web UI locally at `http://127.0.0.1:17788`. Open it in Chrome, sign in, and use the browser's **Install Duomu** action to create a standalone desktop app. Change the bind address with `--ui` or disable it with `--ui off`.

### Updating

Expand **Details** on any computer card in *Devices → Computers* and click **Update to vX** when a newer version is available, or re-run the installer on that machine. Updating a `node` only requires passing `node` (no re-pairing needed); keep any custom flags such as `--url` when updating `hub`.

To install `duomu` without registering a background service (the script still checks `herdr`, may start an already-installed `herdr` server, and installs missing `herdr` or agent integrations unless opted out; for a standalone binary only, download the platform artifact directly from [Releases](https://github.com/TaoSama/duomu/releases)):

```bash
curl -fsSL https://duomu.taoai.site/install.sh | sh
```

Use `DUOMU_VERSION` to pin a release version and `DUOMU_BIN_DIR` to override the install directory.

## Daily Workflows

- **Chat with Duomu & dispatch workers** — Describe your goal directly in main chat. Use the composer's dispatch selector to override target computer, agent kind, launch alias, model, and thinking effort for a specific message. The header displays Duomu's model, thinking effort, context usage (when available), and host computer in multi-machine setups. Read state syncs across devices: tap the unread button to jump to the unread divider, then tap again to jump to the latest message and mark read. Select any passage in chat to quote and annotate it directly into the composer, and collapse delivery receipts to keep the timeline clean.
- **Task panel, supervision & deliveries** — Open **Active Tasks** from the main chat header and dock or pin the Task Panel beside or above the composer. Open a task card's **Deliveries** view to review linked GitHub PRs side by side: automatic linking works when the worker's machine can read the repo via `gh` and Duomu uniquely verifies the current run's push, branch, and PR HEAD commit (if multiple PRs match or verification is inconclusive, auto-linking is skipped; click the PR icon to paste a link manually). Duomu tracks long-running tasks with `duomu task`, schedules follow-up checks, and flags stalls with verified evidence. Ongoing work is grouped by **Topics & Goals**, with a topic bar above the composer and a goals view in the task panel.
- **Rich text, diagrams, HTML cards & file reader** — Messages support callouts (`> [!NOTE]` / `TIP` / `IMPORTANT` / `WARNING` / `CAUTION`), task lists, entity pills, `kpi` and `timeline` blocks, offline `mermaid` charts (flowchart, sequence, state, ER, class, Gantt, pie with clickable `@note` annotations, zoom/pan, and SVG download), sanitized `svg` graphics, sandboxed `html-card` previews, collapsible `<details>`, long-code folding, diff stats, and one-click `TSV` / `MD` table copy (details in [docs/design/rich-text.md](docs/design/rich-text.md)). Clicking file or folder links opens the built-in reader with breadcrumb directory browsing, offline caching, and a swipeable image gallery; attach files from any computer in main chat with `duomu reply --file machine:/path/report.md "Review report"` (`machine` accepts a joined computer's ID or name).
- **Direct session control & sidebar organization** — Click `+` in the sidebar to start an agent or terminal on any computer and directory, optionally with a name and initial task. Switch freely between Chat, Screen, and Logs. Idle Codex (0.164+) and Antigravity sessions support in-place model switching. Type `/` at the start of a line or after a space for machine- and directory-aware built-in commands, skills, and custom commands (`$name` for Codex skills). Browse sessions in **All** or **Computer** views (grouped by project), use **Status** to surface *Needs You*, *Active*, and *Unread*, filter by agent kind, multi-select sessions to mark them read or unread, pin or archive them together, keep an offline computer's projects in place (read-only, also after a reload), inspect **Stopped** / **Archived** history, and optionally enable delayed auto-archive after stop (off by default, 24h default delay) under *Automation → Settings*.
- **Decision cards & notifications** — Recognizable terminal confirmation prompts appear as interactive decision cards with a **View Terminal** toggle for raw screen verification. Browser Web Push (requires a secure context: HTTPS for remote/mobile access, or a node's local `127.0.0.1` loopback on desktop), Feishu, and webhook alerts never include raw terminal output: terminal confirmation alerts carry the task/session title and choices, while Duomu `--opt` / `--check` prompts can also include the first line of the question. Browser notifications jump straight to the card (`#/d/...`), and Feishu and webhook alerts include that direct link when the hub has a usable address (`--url` or a recorded browser URL). Direct reply buttons in system notifications are available when the browser supports notification actions and can fit all choices (up to two options in Chrome; iOS/Safari opens the page when tapped). Customize light/dark mode, 4 appearance themes, font size, send key, default view, and browser notifications in **Preferences**.
- **Take over sessions from other terminals** — Supported sessions running outside `herdr` appear in the sidebar (enable *Show read-only sessions from other terminals* in Preferences to include read-only ones). Click **Take over in herdr** to stop the original process and resume the exact same conversation inside `herdr`, preserving the original shell alias when applicable.

## Android Companion

Duomu ships a native Android companion app (**requires Android 16+ / API 36**) published under independent `android-v*` tags on [GitHub Releases](https://github.com/TaoSama/duomu/releases) (signed APK with `SHA256SUMS` verification).

- **Prerequisites & one-link pairing** — Configure a reachable **HTTPS** address on your hub first (`--url https://…`), then open *Devices → Connect* in a logged-in browser, copy the HTTPS pairing link under *Connect phone or tablet*, paste it into the app, confirm the device name, and tap **Pair**. Credentials are protected by Android Keystore and can be revoked anytime from the hub's *Devices* page.
- **Home overview & quick decisions** — View pending decisions, running tasks, tasks completed today, inbox items, computers, and timers at a glance. Acknowledge items or choose from up to 3 options directly in the app, and jump via deep link into the Duomu PWA (with an active hub login session in your browser) for full thread replies or task deliveries.
- **Widget, ongoing notifications & self-check** — Add resizable **Pending Inbox** home-screen widgets with per-widget filters, enable Live Updates and background SSE keepalive sync, run the built-in **Self-Check** screen to verify notification channels and battery settings, and check for signed official releases from inside the app.

## Automation, Extensions & Marketplace

### Events, custom schedules & memory

- Inspect incoming events and threads in *Automation → Events*, configure Duomu's engine and default dispatch options in *Automation → Settings* (restarting Duomu consolidates memory first and syncs memory when switching machines), and review or refresh saved preferences, project notes, and tasks in *Automation → Memory*.
- Create, inline-edit, and pause/resume schedules in *Automation → Timers*, or manage them via the CLI (`duomu timer add`, `duomu timer ls`, `duomu timer pause`, `duomu timer resume`, `duomu timer rm`). Supports recurring intervals (`every 2h`), single or multi-time daily/weekday/weekly schedules (`daily 09:00,18:00`, `weekdays 09:00,18:00`, `weekly mon,thu 09:00,18:00`), and one-shot schedules (`in 30m`, `at 2026-11-18 09:00`), with optional routing to a worker, thread, or enabled inbox chat.
- Copy GitHub (`application/json`), Feishu, or generic webhook URLs in *Automation → Integrations*. Generic webhooks accept JSON payloads containing `text`, `thread`, `from`, and `id`, plus `X-Idempotency-Key` for deduplication.
- Message Duomu from any terminal with `duomu say` (use a single-quoted heredoc whenever the text contains backticks or `$`):

  ```sh
  duomu say <<'EOF'
  Please check the result of `go test ./...`.
  EOF
  ```

### Built-in extensions

Built-in extensions are managed in *Automation → Integrations*. Subscription Usage and Shortcut Buttons are **on by default**. Messaging and workspace extensions are off by default.

| Extension | What it does |
| --- | --- |
| **Feishu / Lark (as yourself)** (`larkx`) | Sign in via QR code to bring chats into *Automation → Inbox*. Messages you send starting with the trigger word (default `/ai`) in any chat are routed to Duomu or a per-chat dedicated agent with a working indicator and configurable reply footer (`{agent}`, `{model}`, `{effort}`, `{elapsed}`, etc.). Supports image sending, reactions, thread replies, and optional read-back sync. |
| **WeChat** (`wechat`) | Built-in iLink bot via QR sign-in. Direct messages from your bound account go straight to Duomu and reply back in WeChat without a footer. |
| **Workbench** (`workbench`) | Pin frequently used web pages (auto-probed iframe embed or new tab, plus optional hub-managed shared login via `--wb-domain`), Duomu views, and extension views under `#/wb` (the grid icon at the bottom of the sidebar). Choose per-module agent access: `off`, `read` (`duomu wb read`), or `keep` (daily snapshots distilled into memory). Includes Today / Yesterday / Tomorrow briefings; sensitive modules are blocked in external chats. See [docs/workbench/workbench.md](docs/workbench/workbench.md). |
| **Shortcut Buttons** (`prompt-buttons`, on by default) | Configurable shortcut buttons across composer docks, AI message footers, text selections, code blocks, inbox chips, and the `Ctrl+.` / `⌘+.` finder (managed under *Automation → Integrations → Shortcut Buttons* with 16 built-in defaults, custom buttons, Pro starters, and JSON import/export). Read-only previews route to the Router model or the Small Model extension (with automatic fallback to Router). Saved prompts and colon shortcuts remain available when the extension is off. |
| **Subscription Usage** (`usage`, on by default) | Aggregates logged-in Claude Code, Codex, and Antigravity subscription quotas across online computers (deduplicated by account with local read-only credentials) and displays remaining quota, reset times, and today's usage in the session header status slot and drawer. |

### Extension Marketplace

The marketplace lists extensions published in GitHub repositories so you can browse, install, and update them inside Duomu. Duomu ships with the public marketplace [TaoSama/duomu-extensions](https://github.com/TaoSama/duomu-extensions) (`main` branch, no token required).

1. Open *Automation → Integrations → Marketplace*, pick an extension, and click **Install**.
2. Return to *Integrations*, enable the extension, and finish its setup or sign-in. Click **Refresh** in the marketplace to check for new versions.

You can **Disable** a marketplace source to pause index reads and updates, or **Remove** it from the list (your choice persists across upgrades while keeping already-installed extensions working).

#### Adding your own marketplace

To distribute private or team-only extensions, create a GitHub repository with a root `duomu-marketplace.json` index referencing either in-repo `extensions/<id>/` directories (`path`) or compiled `.tar.gz` release archives (`package` with SHA-256 and size), each containing a `duomu-extension.json` manifest.

In *Automation → Integrations → Marketplace → Add Marketplace*, enter `owner/name` and an optional branch or tag. For private repositories, generate a fine-grained GitHub Personal Access Token scoped only to that repository with `Contents: Read-only` permission. The token is stored only on the hub (`0600`) — nodes running extensions do not need it.

Full extension protocol, manifest schema, and packaging guide: [extensions/README.md](extensions/README.md).

## Architecture

```text
Browser / PWA / Android ──HTTP + SSE──▶ duomu hub (single Go binary, embedded web/) ──NDJSON──▶ herdr.sock
                                           ├─ Native JSONL session parser & live xterm.js screen
                                           ├─ Super-Agent: Trigger Inbox → Router → Workers (SQLite WAL)
                                           ├─ Built-in extensions, Marketplace host & Workbench
                                           └─ Outbound yamux tunnel ◀── duomu node + herdr (macOS / Linux)
```

- **Hub & nodes** — One hub runs on an always-on machine; additional computers run `duomu node` and connect outbound to the hub over `yamux`, forwarding local `herdr` events, pane APIs, and node-hosted extensions. Agents live inside `herdr`, so closing your browser never interrupts running work.
- **Router & workers** — Chats, webhooks, timers, extension messages, and worker reports enter the Trigger Inbox, pass through per-source policies (`respond` / `candidate` / `ignore`), and dispatch to the Router or a thread-subscribed worker. Payloads longer than 700 characters are previewed inline and retrievable in full via `duomu show <id>`.
- **Persistence** — All operational state lives in SQLite (`~/.duomu/herd.db`), while long-term notes, task files, and nightly distilled memory live under `~/.duomu/router/memory/`, so the Router can be restarted or moved between machines cleanly.

## Advanced & Reference

<details>
<summary><b>Connecting multiple hubs</b></summary>

When machines live in separate networks that cannot reach each other, run one hub per network. In your primary hub, open *Devices → Connect → Other hubs* and paste a phone pairing link from another hub. Its sessions merge into the same sidebar with source labels, and each hub's Duomu dispatches to the computers connected to that hub. Only your browser needs network access to each hub; an HTTPS page requires HTTPS URLs for remote hubs.

</details>

<details>
<summary><b>CLI reference</b></summary>

The Router, workers, and terminal users share the same `duomu` binary (on joined nodes, CLI commands automatically talk to the hub using `~/.duomu/node.json`):

```bash
duomu reply [--re ID] [--opt "choice"]... [--check] [--file PATH]... "…"  # Router → human
duomu spawn [-kind claude|codex|antigravity] [-machine NAME] [-cwd DIR] \
             [-model ID] [-effort LEVEL] [-alias ALIAS] [-name NAME] \
             [-thread T] [-subscribe] [-resume WORKER] "task"              # launch a worker
duomu send <worker> "follow-up"                                           # message a running worker
duomu report "summary or BLOCKED: question"                               # worker → Router (via HERDR_PANE_ID)
duomu answer <worker> <choice>                                            # answer a worker's terminal prompt
duomu subscribe [--off] <worker> <thread>                                 # route a thread straight to a worker
duomu stop [--force] <worker>                                        # stop a worker (--force skips the post-report drain wait)
duomu show <id>                                                           # retrieve spilled trigger/thread content
duomu list                                                                # list workers, computers, threads, timers
duomu search [--scope S] [--limit 10] [--thread T] [--json] <query>       # search chat, workers, topics, memory, files
duomu task list | start|progress|review|wait|resolve|close <slug> [flags] # evidence-backed task follow-up
duomu timer add [--thread T] [--to WORKER] "<spec>" "text"                # schedule recurring or one-shot triggers
duomu timer ls | rm <id>                                                  # list or remove timers
duomu thread rm <id>...                                                   # delete event threads (chat:main protected)
duomu wb ls | read <module>                                               # read enabled Workbench modules
duomu ext list | do <ext> <action> [--arg k=v | --json '{…}'] [--raw]     # invoke extension actions
duomu say "…"                                                             # send a message to Duomu as yourself
duomu hook <source> "…"                                                   # inject a test external event
duomu pair [--computer]                                                   # generate phone QR or computer join command
duomu node [--hub URL --code CODE] [--name NAME] [--ui ADDR|off]          # join this computer to a hub
duomu version                                                             # print version
```

</details>

<details>
<summary><b>Flags, environment variables &amp; <code>~/.duomu</code> layout</b></summary>

Running `duomu` (or `duomu serve`) starts the hub with all web assets embedded in the binary:

| Flag | Environment variable | Default | Purpose |
| --- | --- | --- | --- |
| `-addr` | `DUOMU_ADDR` | `0.0.0.0:7788` | Hub listen address |
| `-socket` | `HERDR_SOCKET_PATH` | `~/.config/herdr/herdr.sock` | Local `herdr` Unix socket |
| `-token` | `DUOMU_TOKEN` | Auto-generated in `~/.duomu/token` | Master access token |
| `-url` | `DUOMU_URL` | Auto-detected LAN addresses | External URL for QR codes, pairing links, and download links |
| `-wb-domain` | `DUOMU_WB_DOMAIN` | Off | Base domain for hub-managed Workbench login proxy (`<host>.<domain>`) |
| — | `DUOMU_HOME` | `~/.duomu` | Duomu data directory |
| `node -ui` | `DUOMU_UI` | `127.0.0.1:17788` | Local web UI proxy on a node (`off` to disable) |

> Keep the master token private; pair every other browser, phone, and computer individually so each device receives its own revocable token.

| Path inside `~/.duomu` | Purpose |
| --- | --- |
| `herd.db` | SQLite (WAL): events, threads, workers, chat history, timers, settings, paired device token hashes |
| `node.json` | Node only: hub URL, machine ID, name, and node token |
| `token` / `addr` | Master access token and active listen address for local CLI discovery |
| `router/` | Generated Router manuals (`ROUTER.md` / `CLAUDE.md` / `AGENTS.md` / `GEMINI.md`), `memory/`, and `wb/` snapshots |
| `ext/` | Per-extension packages, `data/`, and local `secrets.json` / `config-secrets.json` (`0600`) |
| `market/` | Downloaded marketplace packages and hub-only `secrets.json` (`0600`) |
| `wb/` | Workbench feed secrets (`secrets.json`) and optional hub-managed cookie jars (`jar/`, `0600`) |

</details>

<details>
<summary><b>Build from source &amp; repository layout</b></summary>

Requires **Go 1.25+**:

```bash
git clone https://github.com/TaoSama/duomu.git
cd duomu
go build -o bin/duomu .
DUOMU_HOME="$PWD/.duomu-dev" ./bin/duomu --addr 127.0.0.1:17789
```

Useful scripts:

- `sh scripts/check.sh` — Go build, `vet`, unit tests, and frontend syntax & test suite
- `sh docs/install.sh hub` / `sh docs/install.sh node --hub URL --code CODE` — build from local checkout and install as a service
- `sh scripts/demo.sh` — rebuild `docs/demo/` from the real frontend and mock data
- `sh scripts/release.sh v2026.1124.1 --dry` — cross-compile 4-platform release artifacts and checksums into `dist/`

`--publish` first synchronizes tags from `origin`, resolves the previous `vYYYY.MMDD.N` tag with `scripts/release-notes.mjs`, and then runs `scripts/release-copy.mjs` over the non-merge `feat`/`fix` commits in that range. The generator calls the **locally installed Claude CLI** (`claude`, already authenticated; tested with Claude Code 2.1.337) with a strict JSON schema and rewrites the subjects into aligned Chinese and English, user-facing bullets; override the executable with `DUOMU_RELEASE_CLAUDE_BIN`. The result is wrapped in `<!-- duomu-release:zh -->`, `<!-- duomu-release:en -->`, and `<!-- duomu-release:end -->` markers and placed before the install instructions. That bilingual marker block is the sole structured Release data source parsed by the changelog page; raw Conventional Commit subjects are input material only, never an output fallback.

By default, the chain is fail-closed: a missing Claude CLI, a CLI failure, bad JSON, missing or unequal `zh`/`en` arrays, kind mismatches, over-long copy, descriptions over two sentences, or internal content (commit SHA, file paths, branch names, explicit machine references) aborts the release instead of falling back to raw commit titles. An empty `feat`/`fix` range emits no marker block and keeps only the install instructions. A tag synchronization failure, a missing `release-notes.mjs` or `release-copy.mjs`, a missing previous tag, or an invalid git range also stops the release. Use clear `feat` / `fix` subjects so the rewrite covers every user-visible change.

If the content scanner rejects legitimate copy, a maintainer can explicitly set `DUOMU_RELEASE_COPY_SKIP_SCAN=1` after reviewing the generated text. This escape hatch skips only the content scan, prints a warning to stderr, and leaves CLI, JSON, bilingual-structure, length, and sentence-count failures closed. The final clean-tree, HEAD, checksum, build-metadata, and signing checks run after copy generation, immediately before tagging and upload.

The automated desktop release generates bilingual notes before it publishes on GitHub Actions. It uses the OpenAI Responses API with `gpt-6-luna` and the repository secret `DUOMU_RELEASE_OPENAI_API_KEY`. Review flags major factual errors and can request up to two revisions. Transient API errors are retried. The workflow publishes the latest locally validated draft when review fails, or a short bilingual Git summary when generation cannot produce usable copy.

Use the **Publish desktop release** workflow on `main` with space-separated release tags to backfill historical installation-only bodies. It preserves maintainer-written notes. During rollout, disable the devbox `duomu-release-notes.timer` after the GitHub workflow is active.

Preview the generated copy without publishing (this invokes the local Claude CLI but touches no release or network endpoint of this repository):

```bash
node scripts/release-copy.mjs --from v2026.1210.10 --to HEAD
```

```text
main.go              Entrypoint: version string + duomu.Main
internal/duomu/     Hub, node, fleet routing, super-agent, CLI, extensions host, Workbench, Web Push
internal/extproto/   Extension JSON-line RPC protocol
extensions/          Built-in extension manifests and implementations
web/                 Zero-build vanilla HTML/CSS/JS frontend embedded via go:embed
android/             Native Android companion app
scripts/             Checks, demo builder, and cross-platform release scripts
docs/                Design docs, workbench & pitfall guides, installer, demo, and screenshots
```

For developer guidelines, architecture conventions, and pitfall notes, see [CLAUDE.md](CLAUDE.md) and [docs/README.md](docs/README.md).

</details>

## License & Attribution

Duomu is forked from and built upon [lihuanyu0w0/collie](https://github.com/lihuanyu0w0/collie) (MIT License, Copyright (c) 2026 lihuanyu0w0).

Released under the [MIT License](LICENSE).

## Acknowledgments

Duomu's knowledge base, machine monitoring, and token usage display features were inspired by [nwverse/persona](https://github.com/nwverse/persona).
