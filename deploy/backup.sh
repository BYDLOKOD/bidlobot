#!/usr/bin/env bash
# Host-side backup for the dockerized bot.
#
# Strategy: flock -> stop -> cp -> sync -> mv -> start (with EXIT trap).
# bbolt holds an exclusive flock while the bot is running, so for a
# guaranteed-consistent snapshot we stop the bot, copy the DB file, and
# always restart the bot in the EXIT trap even on error.
#
# Cron example:
#     17 3 * * * cd /home/veschin/bidlobot && BIDLOBOT_COMPOSE_DIR=/home/veschin/bidlobot ./deploy/backup.sh >>/var/log/bidlobot-backup.log 2>&1

set -euo pipefail

CONTAINER="${BIDLOBOT_CONTAINER:-bidlobot}"
COMPOSE_DIR="${BIDLOBOT_COMPOSE_DIR:-/opt/bidlobot}"
BACKUP_DIR="${BIDLOBOT_BACKUP_DIR:-/var/backups/bidlobot}"
KEEP="${BIDLOBOT_BACKUP_KEEP:-7}"
LOCK_FILE="${BIDLOBOT_BACKUP_LOCK:-${BACKUP_DIR}/.backup.lock}"

case "${KEEP}" in
    ''|*[!0-9]*)
        echo "$(date -u +%FT%TZ) ERROR: BIDLOBOT_BACKUP_KEEP must be a positive integer (got '${KEEP}')" >&2
        exit 1
        ;;
esac
if [ "${KEEP}" -lt 1 ]; then
    echo "$(date -u +%FT%TZ) ERROR: BIDLOBOT_BACKUP_KEEP must be >= 1" >&2
    exit 1
fi

mkdir -p "${BACKUP_DIR}"

exec 9>"${LOCK_FILE}"
if ! flock -n 9; then
    echo "$(date -u +%FT%TZ) another backup is already running (${LOCK_FILE}), exiting" >&2
    exit 1
fi

if [ "$(docker inspect -f '{{.State.Running}}' "${CONTAINER}" 2>/dev/null || true)" != "true" ]; then
    echo "$(date -u +%FT%TZ) container ${CONTAINER} not running, skipping (cron will alert via nonzero exit)" >&2
    exit 1
fi

STAMP="$(date -u +%Y%m%d-%H%M%S)"
DEST="${BACKUP_DIR}/bidlobot-${STAMP}.db"
PART="${DEST}.part"
BOT_STOPPED=0

cleanup() {
    rc=$?
    rm -f "${PART}"
    if [ "${BOT_STOPPED}" -eq 1 ]; then
        echo "$(date -u +%FT%TZ) restarting ${CONTAINER}"
        docker compose -f "${COMPOSE_DIR}/docker-compose.yml" start bot || true
        BOT_STOPPED=0
    fi
    exit "${rc}"
}
trap cleanup EXIT

echo "$(date -u +%FT%TZ) stopping ${CONTAINER} for consistent snapshot"
docker compose -f "${COMPOSE_DIR}/docker-compose.yml" stop bot
BOT_STOPPED=1

# bbolt source path resolves through the docker volume to the host disk.
VOL_PATH="$(docker volume inspect -f '{{.Mountpoint}}' bidlobot-data)"
SRC="${VOL_PATH}/bidlobot.db"

if [ ! -f "${SRC}" ]; then
    echo "$(date -u +%FT%TZ) ERROR: ${SRC} missing; restarting bot then aborting" >&2
    exit 2
fi

cp -- "${SRC}" "${PART}"
sync "${PART}" 2>/dev/null || sync
mv -- "${PART}" "${DEST}"

echo "$(date -u +%FT%TZ) restarting ${CONTAINER}"
docker compose -f "${COMPOSE_DIR}/docker-compose.yml" start bot
BOT_STOPPED=0

# Retain only the last $KEEP backups by mtime (null-delimited, space-safe).
mapfile -d '' -t old_files < <(
    find "${BACKUP_DIR}" -maxdepth 1 -name 'bidlobot-*.db' -type f -printf '%T@\t%p\0' \
        | sort -z -n \
        | head -z -n "-${KEEP}" \
        | cut -z -f2-
)
if [ "${#old_files[@]}" -gt 0 ]; then
    rm -f -- "${old_files[@]}"
fi

echo "$(date -u +%FT%TZ) backup complete: ${DEST}"
