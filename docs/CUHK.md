# Architecture & Local Maintenance (`docs/CUHK.md`)

Requires **Go 1.26.8+** (build time), **Google Chrome**, **Pi**, and **Python 3.9+** (standard library only).
See [README.md](../README.md) for installation instructions.

---

## Global CLI (`cuhk-gemini`) vs. Local Script (`scripts/cuhk-local.py`)

Running `python3 scripts/cuhk-local.py install --portal-url '...'` (or `python3 scripts/cuhk-local.py install-cli`) installs a global wrapper script at **`~/.local/bin/cuhk-gemini`**.

### Global CLI Commands (`cuhk-gemini`)

```sh
cuhk-gemini           # Full pipeline: start gateway -> check/wait for SSO login -> sync 1M models -> launch Pi
cuhk-gemini status    # Check gateway health & university SSO readiness (browser.ready)
cuhk-gemini login     # Open dedicated Chrome for CUHK SSO login, wait until ready, and sync models
cuhk-gemini models    # List live models discovered from the CUHK enterprise portal
cuhk-gemini sync      # Sync discovered models into ~/.pi/agent/models.json (1,000,000 context window)
cuhk-gemini start     # Start the macOS LaunchAgent service
cuhk-gemini restart   # Restart the macOS LaunchAgent service
cuhk-gemini stop      # Stop the macOS LaunchAgent service
cuhk-gemini --help    # Show usage and examples
```

### Direct Script Commands (`scripts/cuhk-local.py`)

```sh
python3 scripts/cuhk-local.py install --portal-url 'https://...'
python3 scripts/cuhk-local.py install-cli
python3 scripts/cuhk-local.py start
python3 scripts/cuhk-local.py status
python3 scripts/cuhk-local.py models
python3 scripts/cuhk-local.py sync-models --context-window 1000000
python3 scripts/cuhk-local.py login
python3 scripts/cuhk-local.py restart
python3 scripts/cuhk-local.py stop
```

`status` must report `browser.ready=true` before chat requests can succeed.
The login entry point uses the official CUHK workforce identity provider (`cuhklogin/cuhksts`) documented at [CUHK EdTech Help](https://help.edtech.cuhk.edu.hk/docs/ai-services-for-teaching-and-learning).

---

## Pi Integration & Session Affinity

```sh
cuhk-gemini
# Equivalent to:
pi --provider cuhk-web --model cuhk-gemini-4-neon --thinking high
```

Inside Pi:
- `/model` reloads and switches models.
- `Shift+Tab` cycles the Thinking level (`low`, `medium`, `high`).
- Models come directly from your account's live portal menu; explicit model selection errors out if unavailable rather than silently falling back to `Auto`.

### How Session Affinity Works
1. Installation enables Pi's session-affinity headers (`sendSessionAffinityHeaders: true`, `sessionAffinityFormat: "openai"`).
2. Each Pi session ID binds to one persistent Google Enterprise conversation.
3. **Turn 1** sends the full prompt context; **Turn 2+** sends only incremental new messages and tool results.
4. Identical retries reuse the cached response from the last turn.
5. Conversation URLs and context cursors are stored in `.local/sessions/` and automatically recover across service restarts (keeping up to 8 active browser tabs).
6. Starting a new Pi session creates a new Google conversation; editing or compacting history sends a context checkpoint in the existing conversation (compacting Pi history does not delete older messages stored on Google's side).
7. Other OpenAI-compatible clients can pass a `session_id` header or JSON field; requests without a `session_id` run in isolated one-off tabs.
8. Do not set Pi's `cacheRetention=none`, as that disables native session affinity headers.

---

## Thinking Levels & Context Capacity

- **Native Thinking Config**: Thinking effort maps directly to Google's native `generationSpec.thinkingConfig.thinkingLevel`, not prompt injection. The CUHK portal accepts `LOW`, `MEDIUM`, and `HIGH` (and rejects `XHIGH`, which is disabled in the Pi model map). Omitting the level preserves the portal's default behavior. Raw internal chain-of-thought tokens are not exposed by the enterprise portal.
- **1,000,000 Context Budget**: `1000000` is configured as Pi's client-side context budget. The local gateway allows 16 MiB prompts, 32 MiB HTTP payloads, and a 600-second timeout. Tested and verified with ~1.8 MB long inputs (head, middle, and tail marker verification), though the portal's exact server-side token cap depends on CUHK's enterprise tier.
- **Capabilities & Limits**: Official [Gemini 4 Neon specifications](https://docs.cloud.google.com/gemini-enterprise-agent-platform/models/gemini/4-neon) differ from what the university web UI exposes. `max_tokens` and sampling parameters have no verifiable web mapping. Tool calls are translated via structured text protocols; SSE streams stable Markdown blocks, and token usage values are estimates. Supports text prompts, image attachments (`image_url` / `input_image`, injected into the portal composer via `input[type="file"]` / `DataTransfer`), and client tool results.

---

## Paths, Security & Privacy

- All runtime artifacts live inside git-ignored **`.local/`**: compiled binary, private `config.json`, `api-key`, dedicated `chrome-profile/`, SQLite DB, logs, session cursors (`sessions/`), and Pi config backups (`backups/`).
- File permissions are enforced at `0600` for keys/configs/sessions and `0700` for browser/session directories.
- The service binds strictly to `127.0.0.1` (loopback), never exports cookies, and never falls back to anonymous consumer Gemini.
- External files touched during `install`:
  - `~/.pi/agent/models.json` (backed up to `.local/backups/` before modification)
  - `~/Library/LaunchAgents/local.pi.cuhk-gemini.plist`
  - `~/.local/bin/cuhk-gemini`
- **Never** commit or log real portal URLs/CIDs, personal paths, passwords, tokens, browser profiles, or runtime logs.
- **Uninstalling**: Run `cuhk-gemini stop`, remove `~/Library/LaunchAgents/local.pi.cuhk-gemini.plist`, `~/.local/bin/cuhk-gemini`, and the `cuhk-web` provider entry in `~/.pi/agent/models.json`, then delete `.local/` in this repository. Do not touch other Chrome profiles or shared caches.

---

## Verification & Testing

```sh
go test ./...
CUHK_TEST_CHROME='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' \
  go test ./internal/app -run TestCUHK -count=1
```

Unit and integration tests cover incremental session turns, retry deduplication, session isolation and recovery, tool call translation, authentication, and real Chrome DOM extraction.

 MIT License (upstream [`gemini-web2api-go`](https://github.com/zexadev/gemini-web2api-go)). The Shadow DOM extractor is adapted from [`lalalalahu/gemini-ent-web-proxy`](https://github.com/lalalalahu/gemini-ent-web-proxy), with license notice preserved in `third_party/gemini-ent-web-proxy-LICENSE`.
