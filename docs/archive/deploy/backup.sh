#!/usr/bin/env bash
# Run under a host timer with an age recipient and an rclone remote.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
: "${BACKUP_RECIPIENT:?set age public recipient}" "${BACKUP_REMOTE:?set remote:path}"
directory=${BACKUP_DIR:-/var/backups/assistant}
mkdir -p "$directory"
exec 9>"$directory/.backup.lock"
flock -n 9 || exit 75
name="assistant-$(date -u +%Y%m%dT%H%M%SZ).dump.age"
docker compose -f compose.db.yaml --profile maintenance run --rm --no-deps -T dump |
    age --encrypt --recipient "$BACKUP_RECIPIENT" -o "$directory/$name.partial"
mv "$directory/$name.partial" "$directory/$name"
cd "$directory"
sha256sum "$name" >"$name.sha256"
rclone copyto "$name" "$BACKUP_REMOTE/$name" --immutable
rclone copyto "$name.sha256" "$BACKUP_REMOTE/$name.sha256" --immutable
rclone cat "$BACKUP_REMOTE/$name" | sha256sum | cut -d ' ' -f1 | cmp - <(cut -d ' ' -f1 "$name.sha256")
touch .verified
