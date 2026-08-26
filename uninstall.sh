#!/bin/bash
# Removes the daemon, binary, and hosts entry. Leaves ~/.config/golinks alone.
set -euo pipefail

PLIST=/Library/LaunchDaemons/com.golinks.plist

if [ "$(id -u)" -ne 0 ]; then exec sudo "$0" "$@"; fi

launchctl bootout system "$PLIST" 2>/dev/null || true
rm -f "$PLIST" /usr/local/bin/golinks /var/log/golinks.log

if grep -qE '^[[:space:]]*127\.0\.0\.1[[:space:]]+go[[:space:]]*$' /etc/hosts; then
  cp /etc/hosts /etc/hosts.golinks.bak
  grep -vE '^[[:space:]]*127\.0\.0\.1[[:space:]]+go[[:space:]]*$|^# golinks$' /etc/hosts.golinks.bak > /etc/hosts
  echo "removed hosts entry (backup at /etc/hosts.golinks.bak)"
fi

dscacheutil -flushcache 2>/dev/null || true
killall -HUP mDNSResponder 2>/dev/null || true
echo "uninstalled. your links are still at ~/.config/golinks/links.json"
