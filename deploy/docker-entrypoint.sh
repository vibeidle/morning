#!/bin/sh
# morning container entrypoint: set the time zone and PUID/PGID identity, then drop privileges to run morning.
# Change ownership only for the service HOME and its immediate subdirectories, never recursively for existing data.
set -eu

if [ -n "${TZ:-}" ]; then
	if [ -f "/usr/share/zoneinfo/$TZ" ]; then
		ln -snf "/usr/share/zoneinfo/$TZ" /etc/localtime
		printf '%s\n' "$TZ" >/etc/timezone
	else
		echo "[morning] unknown TZ '$TZ'; keeping the image default timezone" >&2
	fi
fi

PUID="${PUID:-1000}"
PGID="${PGID:-1000}"

# PUID=0 explicitly runs as root without changing ownership.
if [ "$PUID" = "0" ]; then
	echo "[morning] running as root; skipping ownership setup" >&2
	exec "$@"
fi

if [ "$(id -u morning)" != "$PUID" ] || [ "$(id -g morning)" != "$PGID" ]; then
	echo "[morning] syncing morning user to UID $PUID, GID $PGID" >&2
	# -o permits IDs already used by system accounts in the image, e.g. a host UID for a bind mount.
	groupmod -o -g "$PGID" morning
	usermod -o -u "$PUID" morning
fi

# Top-level directories are HOME and its immediate subdirectories (db, logs, files, etc.); deeper bind-mounted data keeps its ownership.
HOME_DIR="${MORNING_HOME:-/data}"
for dir in "$HOME_DIR" "$HOME_DIR"/*; do
	[ -d "$dir" ] || continue
	if [ "$(stat -c '%u:%g' "$dir")" != "$PUID:$PGID" ]; then
		echo "[morning] chown $dir to $PUID:$PGID (top level only)" >&2
		chown "$PUID:$PGID" "$dir"
	fi
done

if [ "${1:-}" = "morning" ]; then
	echo "[morning] starting as UID $PUID, GID $PGID: $*" >&2
	exec gosu "$PUID:$PGID" "$@"
fi

exec "$@"
