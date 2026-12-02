#!/usr/bin/env python3
"""Install and control this checkout's local CUHK gateway. Standard library only."""
import argparse
import datetime
import json
import os
import plistlib
import secrets
import shlex
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.request
import urllib.parse
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
LOCAL = ROOT / ".local"
CONFIG = LOCAL / "config.json"
KEY = LOCAL / "api-key"
BINARY = LOCAL / "bin/gemini-web2api-cuhk"
LABEL = "local.pi.cuhk-gemini"
DOMAIN = "gui/" + str(os.getuid())
PLIST = Path.home() / "Library/LaunchAgents" / (LABEL + ".plist")
MODELS = Path.home() / ".pi/agent/models.json"
CLI_LINK = Path.home() / ".local/bin/cuhk-gemini"
PROVIDER = "cuhk-web"
DEFAULT_MODEL = "cuhk-gemini-4-neon"
DEFAULT_THINKING = "high"
DEFAULT_CONTEXT_WINDOW = 1000000


def pi_model(model, context_window):
    levels = model.get("thinking_levels") or []
    result = {"id": model["id"], "name": "CUHK " + model["portal_label"],
              "input": ["text", "image"], "reasoning": bool(levels),
              "contextWindow": context_window, "maxTokens": 8192,
              "compat": {"sendSessionAffinityHeaders": True,
                         "sessionAffinityFormat": "openai", "promptCacheKeyMode": "enabled"}}
    if levels:
        result["thinkingLevelMap"] = {level: level if level in levels else None
                                      for level in ["off", "minimal", "low", "medium", "high", "xhigh", "max"]}
        result["compat"]["supportsReasoningEffort"] = True
    return result


def atomic_write(path, data, mode=0o600):
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = path.with_name(path.name + ".tmp-" + str(os.getpid()))
    try:
        fd = os.open(str(temporary), os.O_WRONLY | os.O_CREAT | os.O_EXCL, mode)
        with os.fdopen(fd, "wb") as target:
            target.write(data)
        os.replace(str(temporary), str(path))
    finally:
        temporary.unlink(missing_ok=True)


def install(portal, port, context_window):
    if not BINARY.is_file():
        raise SystemExit("Build first: go build -o .local/bin/gemini-web2api-cuhk .")
    chrome = Path("/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
    if not chrome.is_file():
        raise SystemExit("Install Google Chrome before configuring this macOS setup.")
    LOCAL.mkdir(mode=0o700, exist_ok=True)
    LOCAL.chmod(0o700)
    for name in ["data", "logs", "backups"]:
        (LOCAL / name).mkdir(mode=0o700, exist_ok=True)
    if not KEY.exists():
        atomic_write(KEY, (secrets.token_urlsafe(32) + "\n").encode())
    KEY.chmod(0o600)
    parts = urllib.parse.urlsplit(portal)
    query = [(key, value) for key, value in urllib.parse.parse_qsl(parts.query) if key != "csesidx"]
    portal = urllib.parse.urlunsplit(parts._replace(query=urllib.parse.urlencode(query)))
    config = {
        "host": "127.0.0.1", "port": port, "admin_enabled": False,
        "db_path": str(LOCAL / "data/gemini.db"),
        "default_model": "cuhk-auto", "max_prompt_bytes": 16 * 1024 * 1024,
        "log_requests": False,
        "cuhk": {
            "enabled": True, "portal_url": portal,
            "workforce_provider": "locations/global/workforcePools/cuhklogin/providers/cuhksts",
            "profile_dir": str(LOCAL / "chrome-profile"),
            "chrome_path": str(chrome), "api_key_file": str(KEY),
            "headless": True, "timeout_sec": 600, "quiet_period_ms": 3500,
        },
    }
    atomic_write(CONFIG, (json.dumps(config, indent=2) + "\n").encode())
    model_config = json.loads(MODELS.read_text()) if MODELS.exists() else {}
    providers = model_config.setdefault("providers", {})
    base_url = "http://127.0.0.1:" + str(port) + "/v1"
    previous = providers.get(PROVIDER)
    if previous is not None and previous.get("baseUrl") != base_url:
        raise SystemExit("Existing cuhk-web provider points elsewhere; it was preserved.")
    if MODELS.exists():
        stamp = datetime.datetime.now().strftime("%Y%m%d-%H%M%S-%f")
        backup = LOCAL / "backups" / ("pi-models-" + stamp + ".json")
        atomic_write(backup, MODELS.read_bytes())
    providers[PROVIDER] = {
        "name": "CUHK Gemini Enterprise",
        "baseUrl": base_url, "api": "openai-completions",
        "apiKey": "!" + shlex.join(["cat", str(KEY)]),
        "authHeader": True,
        "models": [{"id": "cuhk-auto", "name": "CUHK Enterprise (portal default)",
                    "input": ["text", "image"], "reasoning": False,
                    "contextWindow": context_window, "maxTokens": 8192}],
    }
    atomic_write(MODELS, (json.dumps(model_config, indent=2) + "\n").encode())
    plist = {
        "Label": LABEL,
        "ProgramArguments": [str(BINARY), "--config", str(CONFIG)],
        "WorkingDirectory": str(ROOT), "RunAtLoad": True,
        "KeepAlive": True, "ThrottleInterval": 10, "ExitTimeOut": 20,
        "StandardOutPath": str(LOCAL / "logs/gateway.log"),
        "StandardErrorPath": str(LOCAL / "logs/gateway.log"),
    }
    if PLIST.exists():
        existing = plistlib.loads(PLIST.read_bytes())
        if existing.get("ProgramArguments", [None])[0] != str(BINARY):
            raise SystemExit("Existing launch agent belongs to another checkout; preserved.")
    atomic_write(PLIST, plistlib.dumps(plist))
    cli_installed = install_cli()
    print(json.dumps({"source": str(ROOT), "runtime": str(LOCAL),
                      "pi_provider": PROVIDER, "base_url": base_url,
                      "cli": str(CLI_LINK) if cli_installed else None,
                      "login_required": not (LOCAL / "chrome-profile/.cuhk-authenticated").exists()}))


def install_cli():
    script_path = Path(__file__).resolve()
    py_exe = os.path.abspath(sys.executable)
    wrapper = f"""#!/usr/bin/env bash
set -euo pipefail
SCRIPT="{script_path}"
PY="{py_exe}"

case "${{1:-}}" in
  -h|--help|help)
    cat <<'EOF'
Usage:
  cuhk-gemini [pi-args...]       Ensure gateway is running, check SSO login, sync models, and launch Pi
  cuhk-gemini start              Start the local CUHK gateway service
  cuhk-gemini stop               Stop the local CUHK gateway service
  cuhk-gemini restart            Restart the local CUHK gateway service
  cuhk-gemini status             Check gateway & university SSO readiness
  cuhk-gemini login              Open dedicated Chrome for university SSO login and wait until ready
  cuhk-gemini models             List available models from the gateway
  cuhk-gemini sync               Sync discovered models into ~/.pi/agent/models.json (1M context)
  cuhk-gemini --help | -h        Show this help message
EOF
    exit 0
    ;;
  install|start|stop|restart|status|login|models|sync|sync-models|install-cli)
    exec "$PY" "$SCRIPT" "$@"
    ;;
  *)
    exec "$PY" "$SCRIPT" run "$@"
    ;;
esac
"""
    CLI_LINK.parent.mkdir(parents=True, exist_ok=True)
    if CLI_LINK.exists() and not CLI_LINK.is_symlink():
        try:
            existing_text = CLI_LINK.read_text(errors="ignore")
        except OSError:
            existing_text = ""
        if "cuhk-local.py" not in existing_text and "gemini-web2api-cuhk" not in existing_text:
            return False
    atomic_write(CLI_LINK, wrapper.encode(), mode=0o755)
    CLI_LINK.chmod(0o755)
    return True


def start():
    if not PLIST.is_file():
        raise SystemExit("Run install first.")
    loaded = subprocess.run(["launchctl", "print", DOMAIN + "/" + LABEL],
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    command = ["launchctl", "kickstart", DOMAIN + "/" + LABEL] if loaded.returncode == 0 else ["launchctl", "bootstrap", DOMAIN, str(PLIST)]
    subprocess.run(command, check=True)
    config = json.loads(CONFIG.read_text())
    for _ in range(150):
        try:
            with urllib.request.urlopen("http://127.0.0.1:" + str(config["port"]) + "/health", timeout=1) as response:
                status = json.load(response)
            if status.get("service") == "gemini-web2api-cuhk":
                print("CUHK gateway is listening. Use status to check university login readiness.")
                return
        except (urllib.error.URLError, TimeoutError):
            pass
        time.sleep(0.1)
    raise SystemExit("Launch agent did not start listening; inspect .local/logs/gateway.log.")


def stop():
    process = subprocess.run(["launchctl", "list", LABEL], capture_output=True, text=True)
    pid = None
    for line in process.stdout.splitlines():
        if '"PID"' in line:
            pid = int(line.split("=")[1].strip(" ;"))
    result = subprocess.run(["launchctl", "bootout", DOMAIN + "/" + LABEL],
                            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
    if result.returncode and "No such process" not in result.stderr and "Could not find service" not in result.stderr:
        raise SystemExit(result.stderr.strip())
    for _ in range(250):
        loaded = subprocess.run(["launchctl", "print", DOMAIN + "/" + LABEL],
                                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        alive = False
        if pid:
            try:
                os.kill(pid, 0)
                alive = True
            except ProcessLookupError:
                pass
        if loaded.returncode != 0 and not alive:
            break
        time.sleep(0.1)
    else:
        raise SystemExit("Previous service is still stopping; no new service was started.")
    print("CUHK gateway stopped; local configuration and profile retained.")


def call(action, context_window=None, quiet=False):
    config = json.loads(CONFIG.read_text())
    base = "http://127.0.0.1:" + str(config["port"])
    path = "/v1/cuhk/login" if action == "login" else "/v1/models" if action in ("models", "sync-models") else "/v1/cuhk/status"
    request = urllib.request.Request(base + path, data=b"{}" if action == "login" else None,
                                     headers={"Authorization": "Bearer " + KEY.read_text().strip(),
                                              "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(request, timeout=10) as response:
            result = json.load(response)
        if action == "sync-models":
            current = json.loads(MODELS.read_text())
            provider = current["providers"][PROVIDER]
            if provider["baseUrl"] != base + "/v1":
                raise SystemExit("CUHK provider belongs to another endpoint; preserved.")
            previous = {model["id"]: model for model in provider.get("models", [])}
            default_context = next(iter(previous.values()), {}).get("contextWindow", 32768)
            provider["models"] = [
                pi_model(model, context_window or previous.get(model["id"], {}).get("contextWindow", default_context))
                for model in result["data"]
            ]
            atomic_write(MODELS, (json.dumps(current, ensure_ascii=False, indent=2) + "\n").encode())
            if not quiet:
                print(json.dumps({"pi_models": [model["id"] for model in result["data"]]}))
        elif not quiet:
            print(json.dumps(result, ensure_ascii=False, indent=2))
        return result
    except urllib.error.URLError as error:
        if quiet:
            return None
        raise SystemExit("Gateway is not reachable: " + str(error.reason))


def ensure_ready(sync=True):
    if not CONFIG.is_file():
        raise SystemExit("Run install first.")
    status = call("status", quiet=True)
    if status is None:
        print("[cuhk-gemini] Starting local CUHK Gemini gateway...")
        start()
        status = call("status", quiet=True) or {}
    if not status.get("browser", {}).get("ready"):
        print("[cuhk-gemini] University SSO login required. Launching dedicated Chrome window...")
        call("login", quiet=True)
        print("[cuhk-gemini] Waiting for university SSO login to complete in Chrome (Ctrl+C to cancel)...")
        for _ in range(150):
            time.sleep(2)
            status = call("status", quiet=True) or {}
            if status.get("browser", {}).get("ready"):
                print("[cuhk-gemini] University SSO login ready!")
                break
        else:
            raise SystemExit("[cuhk-gemini] Timed out waiting for SSO login. Run 'cuhk-gemini login' and try again.")
    if sync:
        call("sync-models", context_window=DEFAULT_CONTEXT_WINDOW, quiet=True)


def run_pi(extra_args):
    ensure_ready(sync=True)
    pi_bin = shutil.which("pi") or str(Path.home() / ".local/bin/pi")
    has_provider = any(a == "--provider" or a.startswith("--provider=") for a in extra_args)
    has_model = any(a == "--model" or a.startswith("--model=") for a in extra_args)
    has_thinking = any(a == "--thinking" or a.startswith("--thinking=") for a in extra_args)
    cmd = [pi_bin]
    if not has_provider:
        cmd.extend(["--provider", DEFAULT_PROVIDER if "DEFAULT_PROVIDER" in globals() else PROVIDER])
    if not has_model:
        cmd.extend(["--model", DEFAULT_MODEL])
    if not has_thinking:
        cmd.extend(["--thinking", DEFAULT_THINKING])
    cmd.extend(extra_args)
    os.execvp(cmd[0], cmd)


def main():
    if len(sys.argv) > 1 and sys.argv[1] == "run":
        run_pi(sys.argv[2:])
        return
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="action", required=True)
    setup = sub.add_parser("install")
    setup.add_argument("--portal-url", required=True)
    setup.add_argument("--port", type=int, default=8766)
    setup.add_argument("--context-window", type=int, default=1000000,
                       help="Pi client budget, not a verified portal capacity")
    sync = sub.add_parser("sync-models")
    sync.add_argument("--context-window", type=int,
                      help="Set the Pi client budget for discovered models; otherwise preserve it")
    for action in ["start", "stop", "restart", "status", "login", "models", "sync", "install-cli"]:
        sub.add_parser(action)
    args = parser.parse_args()
    if getattr(args, "context_window", None) is not None and args.context_window < 8192:
        raise SystemExit("context-window must be at least 8192 tokens")
    if args.action == "install": install(args.portal_url, args.port, args.context_window)
    elif args.action == "install-cli":
        installed = install_cli()
        print(json.dumps({"cli": str(CLI_LINK) if installed else None}))
    elif args.action == "start": start()
    elif args.action == "stop": stop()
    elif args.action == "restart":
        stop()
        start()
    elif args.action == "sync":
        ensure_ready(sync=False)
        call("sync-models", DEFAULT_CONTEXT_WINDOW)
    else: call(args.action, getattr(args, "context_window", None))


if __name__ == "__main__":
    main()
