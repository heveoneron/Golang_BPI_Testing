#!/usr/bin/env bash
set -euo pipefail

# Creates a compressed pg_dump backup of bpi_middleware_live via bpi-postgres-live
# and removes backup files older than RETENTION_DAYS (default: 7).

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LIVE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
BACKUP_DIR="${LIVE_DIR}/backups"
ENV_FILE="${LIVE_DIR}/.env"

CONTAINER_NAME="${CONTAINER_NAME:-bpi-postgres-live}"
PG_USER="postgres"
PG_DB="bpi_middleware_live"
RETENTION_DAYS="${1:-7}"

if [ -f "${ENV_FILE}" ]; then
    while IFS='=' read -r k v; do
        k="${k// /}"
        [[ -z "$k" || "$k" == \#* ]] && continue
        v="${v%\"}"
        v="${v#\"}"
        v="${v%\'}"
        v="${v#\'}"
        case "$k" in
            POSTGRES_USER) [ -n "$v" ] && PG_USER="$v" ;;
            POSTGRES_DB)   [ -n "$v" ] && PG_DB="$v" ;;
        esac
    done < "${ENV_FILE}"
fi

mkdir -p "${BACKUP_DIR}"

TIMESTAMP="$(date +%Y%m%d_%H%M%S)"
FILENAME="${PG_DB}_${TIMESTAMP}.dump"
HOST_PATH="${BACKUP_DIR}/${FILENAME}"
CONT_PATH="/backups/${FILENAME}"

echo "[BACKUP] Dumping ${PG_DB} from container ${CONTAINER_NAME} -> ${HOST_PATH}..."
docker exec "${CONTAINER_NAME}" pg_dump -U "${PG_USER}" -d "${PG_DB}" -Fc -Z 6 -f "${CONT_PATH}"

if [ ! -s "${HOST_PATH}" ]; then
    echo "[ERROR] Backup file was not created or is empty: ${HOST_PATH}" >&2
    exit 1
fi

echo "[BACKUP] Created ${FILENAME} ($(du -h "${HOST_PATH}" | cut -f1))"

if [ "${RETENTION_DAYS}" -gt 0 ] 2>/dev/null; then
    find "${BACKUP_DIR}" -maxdepth 1 -type f -name "${PG_DB}_*.dump" -mtime "+${RETENTION_DAYS}" -print -delete
fi

echo "[DONE] Backup completed successfully."
