#!/usr/bin/env sh
# MediaHub-Go v2.0.0 Stage 4 Instant Rollback Script (<5s recovery to legacy 3 Python containers)
set -eu

BASE_DIR="${BASE_DIR:-/opt/mediahub-go}"

echo "[Rollback] Stopping mediahub-go production container..."
cd "${BASE_DIR}"
docker compose -f docker-compose.prod.yml down || docker stop mediahub-go || true

echo "[Rollback] Starting legacy Python containers..."
docker start mediahub mediahub-edge mediahub-webhook-bridge
sleep 3

docker ps --filter name=mediahub --format "table {{.Names}}\t{{.Image}}\t{{.Status}}"
curl -fsS -o /dev/null -w "[Rollback] Legacy :10307 /api/auth/settings -> HTTP %{http_code}\n" http://127.0.0.1:10307/api/auth/settings
echo "[Rollback] Legacy MediaHub restored."
