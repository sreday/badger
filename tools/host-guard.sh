#!/usr/bin/env bash
# Keeps the 1 GB server reachable when snout uses too much memory
# (postmortem 2026-12-01: the box froze, web and SSH both, until a reset).
# tools/deploy.sh runs this on the server before every restart; it only
# changes what is missing, so running it again does nothing.
#
#  - a 2 GB swap file: a spike makes the box slow instead of frozen;
#  - a memory cap on the badger-scan service: above MemoryHigh the kernel
#    reclaims hard, at MemoryMax it stops snout, and systemd starts it again
#    (Restart=always). SSH, Caddy and the guest agent keep their room.
set -euo pipefail

changed=0

if ! grep -q '^/swapfile ' /etc/fstab; then
	if [ ! -f /swapfile ]; then
		fallocate -l 2G /swapfile
		chmod 600 /swapfile
		/sbin/mkswap /swapfile >/dev/null
	fi
	echo '/swapfile none swap sw 0 0' >>/etc/fstab
	changed=1
fi
/sbin/swapon --show=NAME --noheadings | grep -q '^/swapfile$' || /sbin/swapon /swapfile

dropin=/etc/systemd/system/badger-scan.service.d/memory.conf
want='[Service]
MemoryHigh=550M
MemoryMax=700M
'
if [ "$(cat "$dropin" 2>/dev/null)" != "$want" ]; then
	mkdir -p "$(dirname "$dropin")"
	printf '%s' "$want" >"$dropin"
	systemctl daemon-reload
	changed=1
fi

echo "host guard: swap $(/sbin/swapon --show=SIZE --noheadings | head -1 | tr -d ' '), memory cap on, changed=$changed"
