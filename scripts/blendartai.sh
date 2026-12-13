#!/usr/bin/env bash
# Blendartai SSH menu. Run: sudo blendartai   (or: sudo blendartai info|restart|logs|update)
set -uo pipefail

REPO="sahand363/blendartai"
BIN=/usr/local/bin/blendartai-server
MENU=/usr/local/bin/blendartai
ETC=/etc/blendartai
ENVF=$ETC/blendartai.env
UNIT=/etc/systemd/system/blendartai.service
SVC=blendartai
SVC_USER=blendartai

c_ok=$'\e[32m'; c_warn=$'\e[33m'; c_err=$'\e[31m'; c_b=$'\e[1m'; c_d=$'\e[2m'; c_0=$'\e[0m'

[ "$(id -u)" = 0 ] || { echo "Run with sudo: sudo blendartai"; exit 1; }
[ -f "$ENVF" ] || { echo "Blendartai is not installed ($ENVF missing)."; exit 1; }

getenv() { grep -E "^$1=" "$ENVF" | tail -1 | cut -d= -f2-; }
setenv() {
  if grep -qE "^$1=" "$ENVF"; then sed -i "s|^$1=.*|$1=${2//|/\\|}|" "$ENVF"; else echo "$1=$2" >> "$ENVF"; fi
}
# srv runs the server binary as the service user, so files it writes
# (auth.json, the setup code) stay readable by the panel.
srv() {
  ( set -a; . "$ENVF"; set +a
    if id -u "$SVC_USER" >/dev/null 2>&1 && command -v setpriv >/dev/null; then
      exec setpriv --reuid="$SVC_USER" --regid="$SVC_USER" --init-groups "$BIN" "$@"
    fi
    exec "$BIN" "$@" )
}
datadir() { local d; d=$(getenv BLENDARTAI_DATA); echo "${d:-/var/lib/blendartai}"; }
fixown() { id -u "$SVC_USER" >/dev/null 2>&1 && chown -R "$SVC_USER:$SVC_USER" "$(datadir)"; }
pause() { read -r -p "Press Enter to go back…" _ </dev/tty || true; }
port_busy() { ss -Hltn "sport = :$1" 2>/dev/null | grep -q .; }
port_owner() { ss -Hltnp "sport = :$1" 2>/dev/null | sed -n 's/.*users:(("\([^"]*\)".*/\1/p' | head -1; }

panel_url() {
  local ssl port host bp scheme=http
  ssl=$(getenv BLENDARTAI_SSL); port=$(getenv BLENDARTAI_PORT); host=$(getenv BLENDARTAI_DOMAIN); bp=$(getenv BLENDARTAI_BASE_PATH)
  case "$ssl" in selfsigned|letsencrypt|files) scheme=https ;; esac
  if [ "$ssl" = proxy ]; then echo "behind your reverse proxy (local: http://127.0.0.1:$port$bp/)"; return; fi
  [ -n "$host" ] || host=$(curl -fsS4 --max-time 4 https://api.ipify.org 2>/dev/null || hostname -I | awk '{print $1}')
  echo "$scheme://$host:$port$bp/"
}

header() {
  clear 2>/dev/null || true
  local st ver
  if systemctl is-active --quiet $SVC; then st="${c_ok}running${c_0}"; else st="${c_err}stopped${c_0}"; fi
  ver=$("$BIN" version 2>/dev/null || echo "?")
  echo "${c_b}Blendartai${c_0} ${c_d}v$ver${c_0}   status: $st"
  echo "Panel: $(panel_url)"
  echo "SSL:   $(getenv BLENDARTAI_SSL)"
  local code; code=$(srv setup-code 2>/dev/null)
  if [ -n "$code" ]; then echo "${c_warn}No admin yet. Setup code: ${c_b}$code${c_0}"; fi
  echo "────────────────────────────────────────"
}

reset_pw() {
  local u p1 p2 cur; cur=$(srv info 2>/dev/null | sed -n 's/^Login user: *//p'); case "$cur" in none*|"") cur=admin ;; esac
  read -r -p "Username [$cur]: " u </dev/tty; u=${u:-$cur}
  read -r -s -p "New password (10+ characters): " p1 </dev/tty; echo
  read -r -s -p "Repeat password: " p2 </dev/tty; echo
  printf '%s\n%s\n%s\n' "$u" "$p1" "$p2" | srv reset-password >/dev/null && echo "${c_ok}Login set for $u. Everyone was logged out.${c_0}"
}

restart() { systemctl restart $SVC; sleep 1; systemctl is-active --quiet $SVC && echo "${c_ok}Restarted.${c_0}" || { echo "${c_err}It failed to start:${c_0}"; journalctl -u $SVC -n 20 --no-pager; }; }

change_port() {
  local p; read -r -p "New port: " p </dev/tty
  [[ "$p" =~ ^[0-9]+$ ]] && [ "$p" -ge 1 ] && [ "$p" -le 65535 ] || { echo "Not a valid port."; return; }
  [ "$p" = "$(getenv BLENDARTAI_PORT)" ] && { echo "That's already the port."; return; }
  if port_busy "$p"; then echo "${c_err}Port $p is used by $(port_owner "$p" || echo another program).${c_0}"; return; fi
  setenv BLENDARTAI_PORT "$p"; restart
  command -v ufw >/dev/null && ufw status | grep -q active && ufw allow "$p/tcp" >/dev/null && echo "Opened $p in ufw."
}

# port_unit prints the systemd service that owns a listening port (caddy.service…).
port_unit() {
  local pid u
  pid=$(ss -Hltnp "sport = :$1" 2>/dev/null | sed -n 's/.*pid=\([0-9]*\).*/\1/p' | head -1)
  [ -n "$pid" ] || return 1
  u=$(ps -o unit= -p "$pid" 2>/dev/null | tr -d ' ')
  case "$u" in *.service) echo "$u" ;; *) return 1 ;; esac
}

# borrow_port80_cert DOMAIN: port 80 is taken by another service. Ask before
# stopping it for about a minute, get a Let's Encrypt certificate with certbot
# (standalone), and always start the service again. Renewals stop and start it
# the same way through certbot hooks, so nothing has to be done by hand later.
borrow_port80_cert() {
  local d=$1 owner unit e a ip dip rc
  owner=$(port_owner 80 || echo "another program")
  unit=$(port_unit 80) || {
    echo "${c_warn}Port 80 belongs to $owner, which is not a systemd service, so I can't pause it safely.${c_0}"
    return 1; }
  ip=$(curl -fsS4 --max-time 4 https://api.ipify.org 2>/dev/null)
  dip=$(getent ahostsv4 "$d" 2>/dev/null | awk 'NR==1{print $1}')
  if [ -z "$dip" ]; then echo "${c_err}$d doesn't resolve yet. Point its A record at ${ip:-this server} first.${c_0}"; return 1; fi
  if [ -n "$ip" ] && [ "$dip" != "$ip" ]; then
    echo "${c_warn}$d points to $dip, but this server is $ip (fine only if a CDN proxy is off and that's really this box).${c_0}"
  fi
  echo "Port 80 belongs to ${c_b}$owner${c_0} ($unit)."
  echo "I can stop it for about a minute, get the certificate, and start it again."
  echo "${c_d}Sites served by $owner are down during that minute. Renewals (every ~60 days) pause it the same way, automatically.${c_0}"
  read -r -p "Stop $unit for a minute and get the certificate? [y/N]: " a </dev/tty
  [[ "$a" =~ ^[Yy] ]] || return 1
  if ! command -v certbot >/dev/null; then
    echo "Installing certbot…"
    { apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq certbot; } >/dev/null 2>&1 \
      || { echo "${c_err}Couldn't install certbot.${c_0}"; return 1; }
  fi
  read -r -p "Email for Let's Encrypt (optional): " e </dev/tty
  local mail=(--register-unsafely-without-email); [ -n "$e" ] && mail=(-m "$e")
  trap 'systemctl start "'"$unit"'" >/dev/null 2>&1' INT TERM
  echo "Stopping $unit…"
  systemctl stop "$unit"
  certbot certonly --standalone --non-interactive --agree-tos "${mail[@]}" -d "$d" \
    --pre-hook "systemctl stop $unit" --post-hook "systemctl start $unit" \
    --deploy-hook "systemctl restart $SVC"
  rc=$?
  systemctl start "$unit" && echo "${c_ok}$unit is running again.${c_0}" || echo "${c_err}$unit didn't start again: systemctl status $unit${c_0}"
  trap - INT TERM
  if [ $rc -ne 0 ] || [ ! -f "/etc/letsencrypt/live/$d/fullchain.pem" ]; then
    echo "${c_err}certbot couldn't get the certificate (DNS, firewall or cloud firewall on port 80?).${c_0}"
    return 1
  fi
  setenv BLENDARTAI_EMAIL "$e"
  echo "${c_ok}Certificate saved in /etc/letsencrypt/live/$d. It renews by itself.${c_0}"
}

ssl_menu() {
  echo "1) Domain with HTTPS (reuse a certificate on this server, or Let's Encrypt)"
  echo "2) Self-signed HTTPS (works on an IP, browser shows a warning)"
  echo "3) Behind a reverse proxy (nginx, Caddy): plain HTTP on 127.0.0.1"
  echo "4) Certificate files I give"
  echo "5) Off (plain HTTP)"
  echo "0) Back"
  local c d e crt key; read -r -p "Choose: " c </dev/tty
  case "$c" in
    1) read -r -p "Domain: " d </dev/tty; [ -n "$d" ] || return
       crt=""; key=""
       for dir in "/etc/letsencrypt/live/$d" "/root/cert/$d"; do
         [ -f "$dir/fullchain.pem" ] && [ -f "$dir/privkey.pem" ] && { crt="$dir/fullchain.pem"; key="$dir/privkey.pem"; break; }
       done
       setenv BLENDARTAI_DOMAIN "$d"; setenv BLENDARTAI_BIND ""
       if [ -n "$crt" ]; then
         echo "Found a certificate in $(dirname "$crt"), using it."
         setenv BLENDARTAI_SSL files; setenv BLENDARTAI_CERT "$crt"; setenv BLENDARTAI_KEY "$key"
       elif [ "$(getenv BLENDARTAI_PORT)" = 443 ] || ! port_busy 80; then
         read -r -p "Email for Let's Encrypt (optional): " e </dev/tty
         setenv BLENDARTAI_SSL letsencrypt; setenv BLENDARTAI_EMAIL "$e"
         echo "Let's Encrypt will issue the certificate on the first visit."
       elif borrow_port80_cert "$d"; then
         setenv BLENDARTAI_SSL files
         setenv BLENDARTAI_CERT "/etc/letsencrypt/live/$d/fullchain.pem"
         setenv BLENDARTAI_KEY "/etc/letsencrypt/live/$d/privkey.pem"
       else
         echo "No certificate. Other ways: option 3 (put the panel behind that program), option 4, or move the panel to 443."
         return
       fi ;;
    2) setenv BLENDARTAI_SSL selfsigned; setenv BLENDARTAI_BIND "" ;;
    3) setenv BLENDARTAI_SSL proxy; setenv BLENDARTAI_BIND 127.0.0.1
       read -r -p "URL path the proxy uses (empty for /): " d </dev/tty; setenv BLENDARTAI_BASE_PATH "$d"
       echo "Point your proxy at http://127.0.0.1:$(getenv BLENDARTAI_PORT)${d}/ and pass X-Forwarded-Proto." ;;
    4) read -r -p "Certificate (fullchain) path: " crt </dev/tty; read -r -p "Key path: " key </dev/tty
       [ -f "$crt" ] && [ -f "$key" ] || { echo "File not found."; return; }
       setenv BLENDARTAI_SSL files; setenv BLENDARTAI_CERT "$crt"; setenv BLENDARTAI_KEY "$key"; setenv BLENDARTAI_BIND "" ;;
    5) setenv BLENDARTAI_SSL off; setenv BLENDARTAI_BIND "" ;;
    *) return ;;
  esac
  restart
  echo "Panel: $(panel_url)"
}

# Backups are written and read as root, so any path works (/root, /tmp…).
do_backup() {
  local f="${1:-}" opts=()
  if [ -z "$f" ]; then
    f="/root/blendartai-backup-$(date +%Y%m%d-%H%M%S).zip"
    read -r -p "Save to [$f]: " a </dev/tty; f=${a:-$f}
    read -r -p "Include API keys and SSH secrets? [Y/n]: " a </dev/tty; [[ "$a" =~ ^[Nn] ]] && opts+=(--no-keys)
  fi
  ( set -a; . "$ENVF"; set +a; "$BIN" backup "$f" "${opts[@]}" ) || return
  chmod 600 "$f"
  echo "Copy it to the new server, for example:"
  echo "  scp $f root@NEW-SERVER:/root/"
  echo "then there: sudo blendartai restore /root/$(basename "$f")"
}

do_restore() {
  local f="${1:-}" opts=() a
  if [ -z "$f" ]; then read -r -p "Backup file (.zip): " f </dev/tty; fi
  [ -f "$f" ] || { echo "File not found: $f"; return; }
  shift 2>/dev/null || true
  if [ $# -gt 0 ]; then opts=("$@"); else
    read -r -p "Also replace settings (providers, keys, prompts, proxy)? [y/N]: " a </dev/tty; [[ "$a" =~ ^[Yy] ]] && opts+=(--settings)
    read -r -p "Replace files that already exist? [y/N]: " a </dev/tty; [[ "$a" =~ ^[Yy] ]] && opts+=(--overwrite)
  fi
  local was=0; systemctl is-active --quiet $SVC && was=1 && systemctl stop $SVC
  ( set -a; . "$ENVF"; set +a; "$BIN" restore "$f" "${opts[@]}" )
  fixown
  [ $was = 1 ] && systemctl start $SVC && echo "Panel started again."
}

backup_menu() {
  echo "1) Make a backup"
  echo "2) Restore a backup"
  echo "0) Back"
  local c; read -r -p "Choose: " c </dev/tty
  case "$c" in 1) do_backup ;; 2) do_restore ;; esac
}

update() {
  local tmp; tmp=$(mktemp)
  curl -fsSL -o "$tmp" "https://raw.githubusercontent.com/$REPO/main/scripts/install.sh" || { echo "Download failed."; rm -f "$tmp"; return; }
  bash "$tmp" --yes "$@"; rm -f "$tmp"
}

rollback() {
  [ -f "$BIN.prev" ] || { echo "No previous version saved."; return; }
  echo "Roll back from $("$BIN" version) to $("$BIN.prev" version)?"
  read -r -p "[y/N]: " a </dev/tty; [[ "$a" =~ ^[Yy] ]] || return
  cp -f "$BIN" "$BIN.next"; cp -f "$BIN.prev" "$BIN"; mv -f "$BIN.next" "$BIN.prev"
  [ -f "$MENU.prev" ] && { cp -f "$MENU" "$MENU.next"; cp -f "$MENU.prev" "$MENU"; mv -f "$MENU.next" "$MENU.prev"; }
  restart
}

uninstall() {
  echo "${c_err}This removes Blendartai from this server.${c_0}"
  read -r -p "Type REMOVE to continue: " a </dev/tty; [ "$a" = REMOVE ] || { echo "Cancelled."; return; }
  local data; data=$(getenv BLENDARTAI_DATA); data=${data:-/var/lib/blendartai}
  read -r -p "Also delete your images, providers and keys in $data? [y/N]: " d </dev/tty
  systemctl disable --now $SVC >/dev/null 2>&1
  rm -f "$UNIT" "$BIN" "$BIN.prev" "$MENU.prev"; systemctl daemon-reload
  if [[ "$d" =~ ^[Yy] ]]; then rm -rf "$data" "$ETC"; userdel "$SVC_USER" >/dev/null 2>&1; echo "Data deleted."; else echo "Data kept in $data."; fi
  rm -f "$MENU"; echo "Blendartai removed."; exit 0
}

info() {
  echo "Version:      $("$BIN" version)"
  echo "Panel:        $(panel_url)"
  srv info
  [ "$(getenv BLENDARTAI_SSL)" = selfsigned ] && echo "${c_d}Self-signed: your browser will warn once, that's expected.${c_0}"
}

case "${1:-}" in
  info) info; exit ;;
  start|stop|restart|status) systemctl "$1" $SVC; exit ;;
  logs) journalctl -u $SVC -f; exit ;;
  update) shift; update "$@"; exit ;;
  rollback) rollback; exit ;;
  reset-password) reset_pw; exit ;;
  backup) shift; do_backup "$@"; exit ;;
  restore) shift; do_restore "$@"; exit ;;
  version) "$BIN" version; exit ;;
  "") ;;
  *) echo "usage: sudo blendartai [info|start|stop|restart|status|logs|update|rollback|reset-password|backup [FILE]|restore FILE [--settings] [--overwrite]|version]"; exit 1 ;;
esac

while true; do
  header
  cat <<M
  1) Start
  2) Stop
  3) Restart
  4) Panel login info
  5) Reset admin password
  6) Change port
  7) SSL / domain
  8) Live logs
  9) Update
 10) Roll back
 11) Uninstall
 12) Backup / restore
  0) Exit
M
  read -r -p "Choose: " c </dev/tty || exit 0
  echo
  case "$c" in
    1) systemctl start $SVC && echo "Started." ;;
    2) systemctl stop $SVC && echo "Stopped." ;;
    3) restart ;;
    4) info ;;
    5) reset_pw ;;
    6) change_port ;;
    7) ssl_menu ;;
    8) echo "Ctrl+C to go back."; journalctl -u $SVC -f -n 50 || true ;;
    9) update ;;
    10) rollback ;;
    11) uninstall ;;
    12) backup_menu ;;
    0|q) exit 0 ;;
    *) continue ;;
  esac
  pause
done
