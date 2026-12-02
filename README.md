# CUHK Gemini Enterprise → Pi (`gemini-web2api-cuhk`)

A local macOS gateway that bridges the **CUHK Gemini Enterprise Web Portal** into an OpenAI-compatible API tailored for **[Pi](https://github.com/earendil-works/pi-coding-agent)**, built on top of [`gemini-web2api-go`](https://github.com/zexadev/gemini-web2api-go).

## Key Features

- **One-Command Global CLI (`cuhk-gemini`)**: Automatically starts the local gateway, checks/waits for CUHK SSO login, syncs models with a 1M context window budget, and launches `pi`.
- **Advanced Enterprise Models**: Discovers and exposes actual models available on your CUHK account (e.g., `cuhk-gemini-4-neon`, `cuhk-gemini-4-hydrogen`, `cuhk-gemini-4-carbon`, `cuhk-auto`).
- **Native Thinking Levels**: Maps Pi's thinking controls directly to Google's native `generationSpec.thinkingConfig.thinkingLevel` (`low`, `medium`, `high`). *(Note: the CUHK portal currently rejects `xhigh`.)*
- **1:1 Persistent Session Affinity**: Each Pi session ID binds to a dedicated Google Enterprise conversation tab. The first turn sends the full context; subsequent turns only send incremental messages and tool results, persisting across gateway restarts (`.local/sessions/`).
- **Multimodal Image Input**: Supports terminal image attachments (`image_url` / `input_image` / Pi `read` image tool & clipboard paste) by injecting files directly into the CUHK Enterprise web composer.
- **1,000,000 Context Budget**: Configures Pi with a 1M token client budget (16 MiB prompt / 32 MiB HTTP payload allowance, 600s timeout).
- **Strict Local Privacy**: Listens strictly on `127.0.0.1` (loopback). All binaries, API keys, Chrome profiles, session cursors, and logs live inside git-ignored `.local/` with `0600`/`0700` permissions. No cookies or tokens are ever exported.

---

## One-Click Agent Installation Prompt

Copy and paste the block below to your coding agent (e.g., Pi / Claude Code / Codex) to install and wire up everything automatically:

```text
Please install https://github.com/JoeSun-421/gemini-web2api-cuhk and integrate it with my local Pi setup.

1. Clone the repository into a clean working directory. Check for Go (1.26+), Google Chrome, Pi, and Python 3.9+; install only missing dependencies.
2. Read docs/CUHK.md and build the binary:
   go build -o .local/bin/gemini-web2api-cuhk .
3. Use the CUHK Gemini Enterprise portal URL I provide (ask me for it if not in context), then run:
   python3 scripts/cuhk-local.py install --portal-url '<YOUR_CUHK_PORTAL_URL>'
   python3 scripts/cuhk-local.py start
4. Ensure ~/.local/bin is on my shell PATH (e.g. in ~/.zshrc) so the global `cuhk-gemini` CLI command installed at ~/.local/bin/cuhk-gemini works from any directory.
5. If university SSO login is required, open the dedicated Chrome window via `cuhk-gemini login` (or `python3 scripts/cuhk-local.py login`) and ask me to complete CUHK SSO. Never ask for, print, or export passwords, cookies, or tokens.
6. Confirm `cuhk-gemini status` shows `browser.ready=true`, then sync models:
   cuhk-gemini sync
7. Verify `cuhk-gemini` (which launches Pi with `--provider cuhk-web --model cuhk-gemini-4-neon --thinking high`), test a tool call, and confirm two consecutive turns in the same Pi session reuse the same Google conversation URL.
8. Keep all private portal URLs, app IDs, personal paths, API keys, browser profiles, and runtime files strictly inside the git-ignored `.local/` directory. Never write them into README, example configs, commits, or public logs. Preserve my existing Pi configuration.

When finished, show me the launch commands and verification summary without outputting any credentials.
```

---

## Manual Installation

### Prerequisites
- **macOS** (uses `launchctl` LaunchAgent for background service management)
- **Go 1.26.8+**, **Python 3.9+** (standard library only), **Google Chrome**, and **Pi**

### Step-by-Step Setup

```sh
# 1. Clone and build into .local/bin/
git clone https://github.com/JoeSun-421/gemini-web2api-cuhk.git
cd gemini-web2api-cuhk
go build -o .local/bin/gemini-web2api-cuhk .

# 2. Install config, macOS LaunchAgent, Pi provider, and ~/.local/bin/cuhk-gemini CLI
python3 scripts/cuhk-local.py install --portal-url 'https://...'

# 3. Ensure ~/.local/bin is in your PATH (if not already in ~/.zshrc)
export PATH="$HOME/.local/bin:$PATH"
```

---

## The `cuhk-gemini` Simplified CLI Command

During `install` (or via `python3 scripts/cuhk-local.py install-cli`), an executable wrapper is installed at **`~/.local/bin/cuhk-gemini`**.

Instead of manually starting the service, checking SSO status, syncing models, and typing long `pi --provider ...` flags every time, **you only need one command from any directory**:

```sh
cuhk-gemini
```

### What `cuhk-gemini` Does Automatically Behind the Scenes
When you run `cuhk-gemini` (with or without extra Pi arguments), it executes a 4-stage pipeline:
1. **Auto-Start Gateway**: Checks if the local gateway (`127.0.0.1:8766`) is reachable; if not, boots the macOS LaunchAgent (`local.pi.cuhk-gemini`) and waits until `/health` responds.
2. **Auto-Check & Wait for CUHK SSO Login**: Queries `/v1/cuhk/status` for `browser.ready`. If your university session expired or hasn't logged in yet (`ready: false`), it automatically pops open the dedicated Chrome profile for CUHK SSO login and polls every 2 seconds until login completes.
3. **Auto-Sync Models (1M Context)**: Fetches your account's live model list from the portal and updates `~/.pi/agent/models.json` under the `cuhk-web` provider with a `1000000` token context window and session-affinity headers enabled.
4. **Launch Pi**: Replaces the process with:
   ```sh
   pi --provider cuhk-web --model cuhk-gemini-4-neon --thinking high [your-extra-args...]
   ```

### Overriding Defaults & Passing Pi Arguments
Any flags or arguments not matching a management subcommand are forwarded directly to `pi`. If you pass `--model`, `--thinking`, or `--provider`, your explicit flags override the defaults:

```sh
# Launch with default Neon model + high thinking
cuhk-gemini

# Override model or thinking level
cuhk-gemini --model cuhk-gemini-4-hydrogen --thinking medium
cuhk-gemini --model cuhk-gemini-4-carbon --thinking low

# Forward any other Pi CLI flags (e.g. resume session or pass a prompt)
cuhk-gemini --continue
```

Inside Pi:
- Run `/model` to switch between `CUHK Gemini 4 Neon`, `Hydrogen`, `Carbon`, or `Auto`.
- Press `Shift+Tab` to cycle Thinking effort (`low` / `medium` / `high`).

### `cuhk-gemini` Management Subcommands

You can also use `cuhk-gemini` to manage the background gateway directly from anywhere:

| Command | Description |
| :--- | :--- |
| `cuhk-gemini` | Run full pipeline (start $\rightarrow$ SSO check $\rightarrow$ model sync $\rightarrow$ launch `pi`) |
| `cuhk-gemini status` | Ensure gateway is started and print JSON status (`browser.ready`, active model, thinking level) |
| `cuhk-gemini login` | Open the dedicated Chrome window for CUHK SSO login, wait until ready, and sync models |
| `cuhk-gemini sync` | Ensure gateway & login are ready, then sync discovered models into `~/.pi/agent/models.json` (1M context) |
| `cuhk-gemini models` | Print the raw `/v1/models` JSON discovered from your CUHK enterprise portal |
| `cuhk-gemini start` | Start the macOS LaunchAgent (`local.pi.cuhk-gemini`) |
| `cuhk-gemini stop` | Stop the macOS LaunchAgent (retains `.local/` profile and sessions) |
| `cuhk-gemini restart` | Stop and restart the local gateway service |
| `cuhk-gemini --help` | Display CLI usage and examples |

*(If you ever move the repository or need to regenerate the `~/.local/bin/cuhk-gemini` wrapper, run `python3 scripts/cuhk-local.py install-cli` from the repo root.)*

---

## Architecture & Maintenance

See [docs/CUHK.md](docs/CUHK.md) for detailed notes on session affinity, thinking level protocol, privacy boundaries, and test suites.

## License

MIT License (following upstream [`gemini-web2api-go`](https://github.com/zexadev/gemini-web2api-go)). Shadow DOM extractor attribution and license notices are preserved in [`third_party/`](third_party/).
