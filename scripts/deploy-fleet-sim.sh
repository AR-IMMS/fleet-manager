#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

HOST=""
SSH_KEY=""
SSH_PORT="22"
COUNT="10"
CORE_URL="http://127.0.0.1:18080"
CORE_IDENTIFIER="it-admin@example.test"
CORE_PASSWORD="${FLEET_SIM_CORE_PASSWORD:-}"
PROFILE_PRESET="mixed"
CLEANUP_ON_EXIT="true"
BOOTSTRAP_CONFIG="$REPO_ROOT/cmd/fleet-sim/configs/host-metrics-default.yaml"
CONFIG_DUMP_DIR="/var/lib/fleet-sim/configs"
SKIP_BUILD="false"
RESTART_ONLY="false"
UNINSTALL="false"

usage() {
  cat <<'EOF'
Usage: deploy-fleet-sim.sh --host <user@host> [options]

Cross-compiles fleet-sim (linux/amd64), uploads it to a remote Coolify/Docker
server, installs/configures fleet-sim.service (systemd), and verifies status.

Required:
  --host <user@host>           Remote SSH target (e.g. ubuntu@139.99.106.198)

Options:
  --ssh-key <path>             SSH private key path (-i)
  --ssh-port <port>            SSH port (default: 22)
  --count <N>                  Number of simulated agents (default: 10)
  --core-url <url>             Core backend URL on remote host (default: http://127.0.0.1:18080)
  --core-identifier <email>    Core login identifier (default: it-admin@example.test)
  --core-password <password>   Core login password (or set FLEET_SIM_CORE_PASSWORD env)
  --profile-preset <preset>    Profile preset: mixed, linux-only, policy-conflict (default: mixed)
  --bootstrap-config <path>    Local Collector YAML uploaded & deployed via Core REST (default: cmd/fleet-sim/configs/host-metrics-default.yaml)
  --no-bootstrap-config        Disable server-driven bootstrap config
  --config-dump-dir <dir>      Remote directory for <dir>/<host.name>/config.yaml dumps (default: /var/lib/fleet-sim/configs)
  --no-config-dump             Disable remote config dump directory
  --no-cleanup-on-exit         Do not pass --cleanup-on-exit to fleet-sim
  --skip-build                 Reuse existing bin/fleet-sim-linux without running go build
  --restart-only               Skip build/upload/config and only restart fleet-sim.service
  --uninstall                  Stop, disable, and remove fleet-sim systemd service & files
  -h, --help                   Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --host)
      HOST="${2:-}"
      shift 2
      ;;
    --ssh-key)
      SSH_KEY="${2:-}"
      shift 2
      ;;
    --ssh-port)
      SSH_PORT="${2:-}"
      shift 2
      ;;
    --count)
      COUNT="${2:-}"
      shift 2
      ;;
    --core-url)
      CORE_URL="${2:-}"
      shift 2
      ;;
    --core-identifier)
      CORE_IDENTIFIER="${2:-}"
      shift 2
      ;;
    --core-password)
      CORE_PASSWORD="${2:-}"
      shift 2
      ;;
    --profile-preset)
      PROFILE_PRESET="${2:-}"
      shift 2
      ;;
    --bootstrap-config)
      BOOTSTRAP_CONFIG="${2:-}"
      shift 2
      ;;
    --no-bootstrap-config)
      BOOTSTRAP_CONFIG=""
      shift
      ;;
    --config-dump-dir)
      CONFIG_DUMP_DIR="${2:-}"
      shift 2
      ;;
    --no-config-dump)
      CONFIG_DUMP_DIR=""
      shift
      ;;
    --no-cleanup-on-exit)
      CLEANUP_ON_EXIT="false"
      shift
      ;;
    --skip-build)
      SKIP_BUILD="true"
      shift
      ;;
    --restart-only)
      RESTART_ONLY="true"
      shift
      ;;
    --uninstall)
      UNINSTALL="true"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ -z "$HOST" ]]; then
  echo "Error: --host is required." >&2
  usage >&2
  exit 2
fi

if ! [[ "$COUNT" =~ ^[1-9][0-9]*$ ]]; then
  echo "Error: --count must be a positive integer (got: '$COUNT')." >&2
  exit 2
fi

if ! [[ "$SSH_PORT" =~ ^[1-9][0-9]*$ ]]; then
  echo "Error: --ssh-port must be a positive integer (got: '$SSH_PORT')." >&2
  exit 2
fi

case "$PROFILE_PRESET" in
  mixed|linux-only|policy-conflict) ;;
  *)
    echo "Error: --profile-preset must be mixed, linux-only, or policy-conflict (got: '$PROFILE_PRESET')." >&2
    exit 2
    ;;
esac

if [[ "$RESTART_ONLY" == "true" && "$UNINSTALL" == "true" ]]; then
  echo "Error: --restart-only and --uninstall cannot be used together." >&2
  exit 2
fi

if [[ "$UNINSTALL" != "true" && "$RESTART_ONLY" != "true" && -n "$BOOTSTRAP_CONFIG" ]]; then
  if [[ ! -f "$BOOTSTRAP_CONFIG" || ! -s "$BOOTSTRAP_CONFIG" ]]; then
    echo "Error: --bootstrap-config file does not exist or is empty: '$BOOTSTRAP_CONFIG'." >&2
    exit 2
  fi
fi

if [[ -n "$CONFIG_DUMP_DIR" ]]; then
  if [[ "$CONFIG_DUMP_DIR" != /* || "$CONFIG_DUMP_DIR" == "/" || "$CONFIG_DUMP_DIR" == "/." || "$CONFIG_DUMP_DIR" == "/.." || "$CONFIG_DUMP_DIR" == *"/../"* || "$CONFIG_DUMP_DIR" == *"/.." ]]; then
    echo "Error: --config-dump-dir must be a safe non-root absolute path (got: '$CONFIG_DUMP_DIR')." >&2
    exit 2
  fi
fi

SSH_OPTS=(-p "$SSH_PORT")
SCP_OPTS=(-P "$SSH_PORT")
if [[ -n "$SSH_KEY" ]]; then
  SSH_OPTS+=(-i "$SSH_KEY")
  SCP_OPTS+=(-i "$SSH_KEY")
fi

if [[ "$UNINSTALL" == "true" ]]; then
  echo "==> Uninstalling fleet-sim from $HOST..."
  ssh "${SSH_OPTS[@]}" "$HOST" 'sudo bash -s' <<'EOF'
set -euo pipefail
systemctl stop fleet-sim 2>/dev/null || true
systemctl disable fleet-sim 2>/dev/null || true
if [[ -f /etc/fleet-sim.env ]]; then
  DUMP_DIR=$(sed -n 's/^CONFIG_DUMP_DIR=//p' /etc/fleet-sim.env | head -n1 || true)
  if [[ -n "$DUMP_DIR" && "$DUMP_DIR" == /* && "$DUMP_DIR" != "/" && "$DUMP_DIR" != "/." && "$DUMP_DIR" != "/.." && "$DUMP_DIR" != *".."* ]]; then
    rm -rf "$DUMP_DIR"
  fi
fi
rm -f /etc/systemd/system/fleet-sim.service
rm -f /usr/local/bin/fleet-sim-wrapper.sh
rm -f /etc/fleet-sim.env
rm -f /etc/fleet-sim-bootstrap.yaml
rm -rf /var/lib/fleet-sim/configs
rm -f /usr/local/bin/fleet-sim
systemctl daemon-reload
echo "Uninstalled fleet-sim systemd service and files."
EOF
  exit 0
fi

verify_remote() {
  echo "==> Waiting 5s for fleet-sim to bootstrap..."
  sleep 5
  ssh "${SSH_OPTS[@]}" "$HOST" 'sudo bash -s' <<'EOF'
set -euo pipefail
systemctl status fleet-sim --no-pager || true
echo "--- Recent logs ---"
journalctl -u fleet-sim -n 20 --no-pager || true

if [[ -f /etc/fleet-sim.env ]]; then
  echo "--- Core Fleet Agents Summary ---"
  CORE_URL=$(sed -n 's/^CORE_URL=//p' /etc/fleet-sim.env | head -n1)
  TOKEN=$(python3 - <<'PYEOF'
import json, urllib.request

env = {}
with open("/etc/fleet-sim.env", "r", encoding="utf-8") as f:
    for raw in f:
        line = raw.rstrip("\r\n")
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        env[k] = v

url = env["CORE_URL"].rstrip("/") + "/api/v1/auth/login"
payload = json.dumps({
    "identifier": env["CORE_IDENTIFIER"],
    "password": env["CORE_PASSWORD"],
}).encode("utf-8")
req = urllib.request.Request(
    url,
    data=payload,
    headers={"Content-Type": "application/json"},
    method="POST",
)
with urllib.request.urlopen(req, timeout=10) as resp:
    body = json.load(resp)
print((body.get("data") or body).get("access_token", ""))
PYEOF
  )
  if [[ -n "$TOKEN" && -n "$CORE_URL" ]]; then
    curl -sS "${CORE_URL%/}/api/v1/fleet/agents/summary" \
      -H "Authorization: Bearer $TOKEN" | python3 -m json.tool
  else
    echo "Warning: could not fetch Core token for summary verification." >&2
  fi
  DUMP_DIR=$(sed -n 's/^CONFIG_DUMP_DIR=//p' /etc/fleet-sim.env | head -n1 || true)
  if [[ -n "$DUMP_DIR" && -d "$DUMP_DIR" ]]; then
    echo "--- Dumped agent configs ($DUMP_DIR) ---"
    find "$DUMP_DIR" -maxdepth 2 -name config.yaml 2>/dev/null | sort || true
  fi
fi
EOF
}

if [[ "$RESTART_ONLY" == "true" ]]; then
  echo "==> Restarting fleet-sim.service on $HOST..."
  ssh "${SSH_OPTS[@]}" "$HOST" 'sudo systemctl restart fleet-sim'
  verify_remote
  exit 0
fi

if [[ -z "$CORE_PASSWORD" ]]; then
  read -rsp "Enter Core password for ${CORE_IDENTIFIER}: " CORE_PASSWORD
  echo
  if [[ -z "$CORE_PASSWORD" ]]; then
    echo "Error: Core password is required (--core-password or FLEET_SIM_CORE_PASSWORD)." >&2
    exit 2
  fi
fi

BIN_PATH="$REPO_ROOT/bin/fleet-sim-linux"
if [[ "$SKIP_BUILD" != "true" ]]; then
  echo "==> Cross-compiling fleet-sim (linux/amd64)..."
  mkdir -p "$REPO_ROOT/bin"
  (
    cd "$REPO_ROOT"
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o "$BIN_PATH" ./cmd/fleet-sim
  )
else
  if [[ ! -f "$BIN_PATH" ]]; then
    echo "Error: --skip-build set, but $BIN_PATH does not exist." >&2
    exit 1
  fi
  echo "==> Reusing existing binary at $BIN_PATH"
fi

echo "==> Uploading binary to ${HOST}:/tmp/fleet-sim..."
scp "${SCP_OPTS[@]}" "$BIN_PATH" "${HOST}:/tmp/fleet-sim"

REMOTE_BOOTSTRAP_CONFIG=""
if [[ -n "$BOOTSTRAP_CONFIG" ]]; then
  echo "==> Uploading bootstrap config to ${HOST}:/tmp/fleet-sim-bootstrap.yaml..."
  scp "${SCP_OPTS[@]}" "$BOOTSTRAP_CONFIG" "${HOST}:/tmp/fleet-sim-bootstrap.yaml"
  REMOTE_BOOTSTRAP_CONFIG="/etc/fleet-sim-bootstrap.yaml"
fi

CLEANUP_FLAG=""
if [[ "$CLEANUP_ON_EXIT" == "true" ]]; then
  CLEANUP_FLAG="--cleanup-on-exit"
fi

ENV_DELIM="__FLEET_SIM_ENV_EOF_$(date +%s)_$$__"
for val in "$CORE_URL" "$CORE_IDENTIFIER" "$CORE_PASSWORD" "$COUNT" "$PROFILE_PRESET" "$CLEANUP_FLAG" "$REMOTE_BOOTSTRAP_CONFIG" "$CONFIG_DUMP_DIR"; do
  if [[ "$val" == *$'\n'* || "$val" == *$'\r'* ]]; then
    echo "Error: configuration values must not contain newline characters." >&2
    exit 2
  fi
done

echo "==> Installing binary, wrapper, and systemd service on $HOST..."
{
  cat <<'REMOTE_HEADER'
set -euo pipefail
systemctl stop fleet-sim 2>/dev/null || true
mv /tmp/fleet-sim /usr/local/bin/fleet-sim
chmod 755 /usr/local/bin/fleet-sim
REMOTE_HEADER

  if [[ -n "$REMOTE_BOOTSTRAP_CONFIG" ]]; then
    printf 'mv /tmp/fleet-sim-bootstrap.yaml %s\n' "$REMOTE_BOOTSTRAP_CONFIG"
    printf 'chmod 600 %s\n' "$REMOTE_BOOTSTRAP_CONFIG"
  else
    printf 'rm -f /etc/fleet-sim-bootstrap.yaml\n'
  fi

  printf "cat <<'%s' > /etc/fleet-sim.env\n" "$ENV_DELIM"
  printf 'CORE_URL=%s\n' "${CORE_URL%/}"
  printf 'CORE_IDENTIFIER=%s\n' "$CORE_IDENTIFIER"
  printf 'CORE_PASSWORD=%s\n' "$CORE_PASSWORD"
  printf 'SIM_COUNT=%s\n' "$COUNT"
  printf 'PROFILE_PRESET=%s\n' "$PROFILE_PRESET"
  printf 'CLEANUP_FLAG=%s\n' "$CLEANUP_FLAG"
  printf 'BOOTSTRAP_CONFIG=%s\n' "$REMOTE_BOOTSTRAP_CONFIG"
  printf 'CONFIG_DUMP_DIR=%s\n' "$CONFIG_DUMP_DIR"
  printf '%s\n' "$ENV_DELIM"

  cat <<'REMOTE_FOOTER'
chmod 600 /etc/fleet-sim.env

cat <<'WRAPPER_EOF' > /usr/local/bin/fleet-sim-wrapper.sh
#!/usr/bin/env bash
set -euo pipefail

FLEET_CID=$(docker ps -q --filter "name=fleet-manager" | head -n1)
if [[ -z "$FLEET_CID" ]]; then
  echo "fleet-manager container not running" >&2
  exit 1
fi

FLEET_IP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$FLEET_CID")
if [[ -z "$FLEET_IP" ]]; then
  echo "cannot resolve fleet-manager IP" >&2
  exit 1
fi

LOGIN_PAYLOAD=$(python3 -c 'import json,os; print(json.dumps({"identifier": os.environ["CORE_IDENTIFIER"], "password": os.environ["CORE_PASSWORD"]}))')
export FLEET_SIM_CORE_TOKEN
FLEET_SIM_CORE_TOKEN=$(curl -sS -X POST "${CORE_URL%/}/api/v1/auth/login" \
  -H "Content-Type: application/json" \
  -d "$LOGIN_PAYLOAD" \
  | python3 -c "import sys,json; d=json.load(sys.stdin); print((d.get('data') or d).get('access_token',''))")

if [[ -z "$FLEET_SIM_CORE_TOKEN" ]]; then
  echo "failed to obtain core access_token" >&2
  exit 1
fi

EXTRA_ARGS=()
if [[ -n "${CLEANUP_FLAG:-}" ]]; then
  EXTRA_ARGS+=("${CLEANUP_FLAG}")
fi
if [[ -n "${BOOTSTRAP_CONFIG:-}" ]]; then
  EXTRA_ARGS+=(--bootstrap-config "${BOOTSTRAP_CONFIG}")
fi
if [[ -n "${CONFIG_DUMP_DIR:-}" ]]; then
  mkdir -p "${CONFIG_DUMP_DIR}"
  EXTRA_ARGS+=(--config-dump-dir "${CONFIG_DUMP_DIR}")
fi

exec /usr/local/bin/fleet-sim \
  --count "${SIM_COUNT:-10}" \
  --bootstrap-mode core \
  --core-url "${CORE_URL%/}" \
  --fleet-http-url "https://${FLEET_IP}:18081" \
  --opamp-url-override "wss://${FLEET_IP}:18082/v1/opamp" \
  --profile-preset "${PROFILE_PRESET:-mixed}" \
  --insecure-tls \
  --otlp-endpoint "" \
  "${EXTRA_ARGS[@]}"
WRAPPER_EOF
chmod 755 /usr/local/bin/fleet-sim-wrapper.sh

cat <<'SERVICE_EOF' > /etc/systemd/system/fleet-sim.service
[Unit]
Description=AR-IMMS Fleet Simulator Daemon
After=network-online.target docker.service
Wants=network-online.target

[Service]
Type=simple
EnvironmentFile=/etc/fleet-sim.env
ExecStart=/usr/local/bin/fleet-sim-wrapper.sh
KillSignal=SIGINT
TimeoutStopSec=30
Restart=on-failure
RestartSec=10

[Install]
WantedBy=multi-user.target
SERVICE_EOF

systemctl daemon-reload
systemctl enable --now fleet-sim
REMOTE_FOOTER
} | ssh "${SSH_OPTS[@]}" "$HOST" 'sudo bash -s'

verify_remote
