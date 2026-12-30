#!/usr/bin/env bash
set -euo pipefail

# Syncs middleware/ and middleware-panel/ (including vendor/) into live-service/app/,
# strictly excluding .env, .env.* (except .env.example), logs/, *.exe, .git/, tmp/.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LIVE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REPO_ROOT="$(cd "${LIVE_DIR}/.." && pwd)"
APP_DIR="${LIVE_DIR}/app"

for target in middleware middleware-panel; do
    SRC="${REPO_ROOT}/${target}"
    DST="${APP_DIR}/${target}"

    if [ ! -d "${SRC}" ]; then
        echo "[ERROR] Source directory not found: ${SRC}" >&2
        exit 1
    fi

    echo "[SYNC] Syncing ${target} -> live-service/app/${target}..."
    rm -rf "${DST}"
    mkdir -p "${DST}"

    if command -v rsync >/dev/null 2>&1; then
        rsync -a \
            --include='.env.example' \
            --exclude='.env' \
            --exclude='.env.*' \
            --exclude='.git/' \
            --exclude='logs/' \
            --exclude='tmp/' \
            --exclude='bin/' \
            --exclude='obj/' \
            --exclude='node_modules/' \
            --exclude='*.exe' \
            --exclude='*.log' \
            --exclude='*.zip' \
            --exclude='cookies.txt' \
            "${SRC}/" "${DST}/"
    else
        cp -a "${SRC}/." "${DST}/"
        rm -rf "${DST}/.git" "${DST}/logs" "${DST}/tmp" "${DST}/bin" "${DST}/obj" "${DST}/node_modules"
        find "${DST}" -type f \( -name '*.exe' -o -name '*.log' -o -name '*.zip' -o -name 'cookies.txt' \) -delete
        find "${DST}" -type f -name '.env*' ! -name '.env.example' -delete
    fi
done

echo "[DONE] live-service/app/ is synced and ready for docker compose or server transfer."
