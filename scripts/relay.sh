#!/usr/bin/env bash
# Blendartai relay: run this on a server abroad so the panel's AI calls go
# out from that server's IP. The panel (Settings, Outbound connection,
# Foreign server) shows the exact command with your connect code, like:
#   curl -fsSL https://raw.githubusercontent.com/sahand363/blendartai/main/scripts/relay.sh | bash -s -- install --token CODE --port 443
# Remove it again with:
#   curl -fsSL https://raw.githubusercontent.com/sahand363/blendartai/main/scripts/relay.sh | bash -s -- uninstall
set -euo pipefail

REPO="sahand363/blendartai"
BIN=/usr/local/bin/blendartai-relay
ENVF=/etc/blendartai-relay.env
DATA=/var/lib/blendartai-relay
UNIT=/etc/systemd/system/blendartai-relay.service
SVC=blendartai-relay
SVC_USER=blendartai-relay

c_ok=$'\e[32m'; c_warn=$'\e[33m'; c_err=$'\e[31m'; c_b=$'\e[1m'; c_0=$'\e[0m'
say()  { echo "${c_b}==>${c_0} $*"; }
warn() { echo "${c_warn}!!${c_0} $*"; }
die()  { echo "${c_err}xx${c_0} $*" >&2; exit 1; }

ACTION="${1:-}"; [ $# -gt 0 ] && shift
TOKEN=""; PORT=443; VERSION=""
while [ $# -gt 0 ]; do
  case "$1" in
    --token) TOKEN="${2:-}"; shift 2 ;;
    --port) PORT="${2:-}"; shift 2 ;;
    --version) VERSION="${2:-}"; shift 2 ;;
    *) die "unknown option $1" ;;
  esac
done

[ "$(id -u)" = 0 ] || die "run this as root (type: sudo -i, then paste the command again)"
command -v systemctl >/dev/null || die "systemd is required"

fw_open() {
  if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q "Status: active"; then
    ufw allow "$1/tcp" >/dev/null && say "Opened port $1 in ufw"
  fi
  if command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
    firewall-cmd -q --permanent --add-port="$1/tcp" && firewall-cmd -q --reload && say "Opened port $1 in firewalld"
  fi
}
fw_close() {
  if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q "Status: active"; then
    ufw delete allow "$1/tcp" >/dev/null 2>&1 || true
  fi
  if command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
    firewall-cmd -q --permanent --remove-port="$1/tcp" 2>/dev/null && firewall-cmd -q --reload || true
  fi
}

uninstall() {
  local old=""
  [ -f "$ENVF" ] && old=$(grep -E '^BLENDARTAI_RELAY_PORT=' "$ENVF" | cut -d= -f2 || true)
  systemctl disable --now "$SVC" >/dev/null 2>&1 || true
  rm -f "$UNIT" "$ENVF" "$BIN"
  rm -rf "$DATA"
  systemctl daemon-reload
  id -u "$SVC_USER" >/dev/null 2>&1 && userdel "$SVC_USER" 2>/dev/null || true
  [ -n "$old" ] && fw_close "$old"
  echo "${c_ok}The Blendartai relay is removed from this server.${c_0}"
}

install_relay() {
  [[ "$TOKEN" =~ ^[A-Za-z0-9_-]{32,128}$ ]] || die "the connect code is missing or broken: copy the whole command from the panel again"
  [[ "$PORT" =~ ^[0-9]+$ ]] && [ "$PORT" -ge 1 ] && [ "$PORT" -le 65535 ] || die "bad port $PORT"
  for t in curl sha256sum; do command -v $t >/dev/null || die "$t is required (apt install $t)"; done
  case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) die "unsupported CPU $(uname -m) (amd64 and arm64 only)" ;;
  esac

  # The port must be free, or already ours (running the command again).
  if ss -Hltn "sport = :$PORT" 2>/dev/null | grep -q .; then
    owner=$(ss -Hltnp "sport = :$PORT" 2>/dev/null | sed -n 's/.*users:(("\([^"]*\)".*/\1/p' | head -1)
    if [ "$owner" != "blendartai-rela" ] && [ "$owner" != "blendartai-relay" ]; then
      die "port $PORT is already used by ${owner:-another program} on this server. In the panel, change the port (for example 8443 or 2053) and copy the new command."
    fi
  fi

  if [ -z "$VERSION" ]; then
    VERSION=$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" | grep -m1 '"tag_name"' | cut -d'"' -f4) || true
    [ -n "$VERSION" ] || die "could not find the latest release on GitHub"
  fi
  URL="https://github.com/$REPO/releases/download/$VERSION"
  TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
  say "Downloading Blendartai $VERSION ($ARCH)"
  curl -fsSL -o "$TMP/blendartai-linux-$ARCH" "$URL/blendartai-linux-$ARCH" || die "download failed: can this server reach github.com?"
  curl -fsSL -o "$TMP/SHA256SUMS" "$URL/SHA256SUMS"
  ( cd "$TMP" && grep -E " blendartai-linux-$ARCH\$" SHA256SUMS | sha256sum -c --quiet - ) || die "checksum mismatch, aborting"
  "$TMP/blendartai-linux-$ARCH" help 2>/dev/null | grep -q relay || die "release $VERSION has no relay mode; update the panel first"

  local old=""
  [ -f "$ENVF" ] && old=$(grep -E '^BLENDARTAI_RELAY_PORT=' "$ENVF" | cut -d= -f2 || true)

  if ! id -u "$SVC_USER" >/dev/null 2>&1; then
    useradd --system --home-dir "$DATA" --no-create-home --shell /usr/sbin/nologin "$SVC_USER" || die "could not create the $SVC_USER user"
  fi
  mkdir -p "$DATA"; chmod 700 "$DATA"; chown -R "$SVC_USER:$SVC_USER" "$DATA"
  install -m 755 "$TMP/blendartai-linux-$ARCH" "$BIN"
  umask 077
  cat > "$ENVF" <<ENV
# Blendartai relay. Made by relay.sh; run the panel's command again to change it.
BLENDARTAI_RELAY_TOKEN=$TOKEN
BLENDARTAI_RELAY_PORT=$PORT
BLENDARTAI_RELAY_DIR=$DATA
ENV
  chmod 600 "$ENVF"
  cat > "$UNIT" <<UNIT
[Unit]
Description=Blendartai relay (outbound route for a Blendartai panel)
After=network-online.target
Wants=network-online.target

[Service]
EnvironmentFile=$ENVF
ExecStart=$BIN relay
User=$SVC_USER
Group=$SVC_USER
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
Restart=always
RestartSec=3
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
ReadWritePaths=$DATA
UMask=0077
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable "$SVC" >/dev/null 2>&1
  systemctl restart "$SVC"
  sleep 2
  systemctl is-active --quiet "$SVC" || { journalctl -u "$SVC" -n 30 --no-pager; die "the relay did not start"; }
  [ -n "$old" ] && [ "$old" != "$PORT" ] && fw_close "$old"
  fw_open "$PORT"

  IP=$(curl -fsS4 --max-time 8 https://api.ipify.org 2>/dev/null || true)
  echo
  echo "${c_ok}The relay is running on port $PORT${IP:+ of $IP}.${c_0}"
  echo "Go back to the panel: it connects by itself within a few seconds."
  echo "If it doesn't, check that port $PORT is open in your provider's firewall (cloud panel)."
}

case "$ACTION" in
  install) install_relay ;;
  uninstall|remove) uninstall ;;
  status) systemctl status "$SVC" --no-pager || true ;;
  *) die "usage: relay.sh install --token CODE [--port 443] [--version vX.Y.Z] | uninstall | status" ;;
esac
