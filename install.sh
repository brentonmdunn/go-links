#!/bin/bash
# Installs golinks: builds the binary, adds the `go` hosts entry, and registers
# a LaunchDaemon so it starts at boot. Run as yourself — it re-runs itself with
# sudo for the privileged half, so the Go build cache stays out of root's home.
set -euo pipefail

SRC="$(cd "$(dirname "$0")" && pwd)"
BIN=/usr/local/bin/golinks
PLIST=/Library/LaunchDaemons/com.golinks.plist
LABEL=com.golinks

if [ "$(id -u)" -ne 0 ]; then
  command -v go >/dev/null || { echo "go is not installed (brew install go)"; exit 1; }
  echo "==> building"
  (cd "$SRC" && go build -trimpath -ldflags="-s -w" -o "$SRC/golinks" .)
  echo "==> the rest needs sudo (port 80, /etc/hosts, LaunchDaemon)"
  exec sudo REAL_USER="$(id -un)" REAL_HOME="$HOME" "$0" "$@"
fi

: "${REAL_USER:?run this without sudo; it will escalate on its own}"
CONF="$REAL_HOME/.config/golinks"
LINKS="$CONF/links.json"

echo "==> installing $BIN"
install -m 755 "$SRC/golinks" "$BIN"

echo "==> config at $LINKS"
mkdir -p "$CONF"
if [ ! -f "$LINKS" ]; then
  if [ -f "$SRC/links.json" ]; then cp "$SRC/links.json" "$LINKS"; else echo '{}' > "$LINKS"; fi
fi
chown -R "$REAL_USER" "$CONF"
# 0644, not 0666: the chown above is what keeps links.json editable by you.
# World-write additionally let any account on the machine rewrite the link
# table that the root daemon serves.
chmod 644 "$LINKS"

if grep -qE '^[[:space:]]*127\.0\.0\.1[[:space:]]+go[[:space:]]*$' /etc/hosts; then
  echo "==> /etc/hosts already has go"
else
  echo "==> adding go to /etc/hosts"
  printf '\n# golinks\n127.0.0.1\tgo\n' >> /etc/hosts
fi
dscacheutil -flushcache 2>/dev/null || true
killall -HUP mDNSResponder 2>/dev/null || true

echo "==> writing $PLIST"
cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
    <string>$BIN</string>
    <string>-addr</string><string>127.0.0.1:80</string>
    <string>-links</string><string>$LINKS</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>/var/log/golinks.log</string>
  <key>StandardErrorPath</key><string>/var/log/golinks.log</string>
</dict>
</plist>
EOF
chown root:wheel "$PLIST"
chmod 644 "$PLIST"

echo "==> (re)starting daemon"
launchctl bootout system "$PLIST" 2>/dev/null || true
launchctl bootstrap system "$PLIST"
sleep 1

if curl -fsS --max-time 3 http://127.0.0.1/_health >/dev/null 2>&1; then
  echo "==> up. open http://go/ to manage links"
else
  echo "!! not responding — check /var/log/golinks.log"
  exit 1
fi
