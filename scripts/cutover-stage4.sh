#!/usr/bin/env sh
# MediaHub-Go v2.0.0 Stage 4 Production Cutover Script (NAS Host)
# Defaults to --dry-run (safe read-only preflight). Pass --confirm-prod-cutover to execute.
# Uses built-in pure-Go `mediahub backup-db` (zero external image pulls) and auto-rollbacks via trap on failure.
set -eu

BASE_DIR="${BASE_DIR:-/opt/mediahub-go}"
LEGACY_DIR="${LEGACY_DIR:-/opt/mediahub}"
PROD_DATA="${BASE_DIR}/prod-data"
BACKUP_TAG="$(date -u +%Y%m%dT%H%M%SZ)"
EXECUTE=0
LEGACY_STOPPED=0

for arg in "$@"; do
  case "$arg" in
    --confirm-prod-cutover) EXECUTE=1 ;;
    --dry-run) EXECUTE=0 ;;
    *)
      echo "Unknown option: $arg" >&2
      echo "Usage: $0 [--dry-run | --confirm-prod-cutover]" >&2
      exit 2
      ;;
  esac
done

on_error() {
  rc=$?
  if [ "$LEGACY_STOPPED" -eq 1 ]; then
    echo "[Cutover] ERROR (exit=${rc}) after stopping legacy stack — triggering automatic rollback..." >&2
    "${BASE_DIR}/scripts/rollback-stage4.sh" || true
  fi
  exit "$rc"
}

echo "[Stage 4 Cutover] mode=$([ "$EXECUTE" -eq 1 ] && echo LIVE || echo DRY-RUN) tag=${BACKUP_TAG}"

# 1. Preflight checks
for f in "${BASE_DIR}/mediahub-linux-amd64" "${BASE_DIR}/Dockerfile.shadow" "${BASE_DIR}/docker-compose.prod.yml" "${BASE_DIR}/routing/routes.yaml" "${BASE_DIR}/.env.prod" "${BASE_DIR}/frontend/CHANGELOG.md" "${BASE_DIR}/scripts/rollback-stage4.sh"; do
  if [ ! -e "$f" ]; then
    echo "PREFLIGHT FAIL: missing required file: $f" >&2
    exit 1
  fi
done

ENV_MODE="$(stat -c '%a' "${BASE_DIR}/.env.prod")"
if [ "$ENV_MODE" != "600" ]; then
  echo "PREFLIGHT FAIL: .env.prod permissions must be 600, got ${ENV_MODE}" >&2
  exit 1
fi

echo "[Preflight] OK: binary, Dockerfile.shadow, compose, routes.yaml, CHANGELOG.md, rollback script, and .env.prod (0600) verified."

if [ "$EXECUTE" -eq 0 ]; then
  echo "[Dry-Run] Would perform:"
  echo "  1. Build mediahub-go:v2.0.0 offline (docker build --pull=false) — ZERO downtime"
  echo "  2. Online consistent pre-stop backup via built-in Go 'mediahub backup-db' (no python image!) -> ${PROD_DATA}/backups/mediahub.pre-cutover-${BACKUP_TAG}.db + PRAGMA quick_check=ok"
  echo "  3. Arm auto-rollback trap, stop legacy containers (docker stop mediahub mediahub-edge mediahub-webhook-bridge; NO rm)"
  echo "  4. Final consistent delta backup via built-in Go 'mediahub backup-db' -> ${PROD_DATA}/mediahub.db"
  echo "  5. Start mediahub-go (4-in-1: :10307, 127.0.0.1:10308, 127.0.0.2:19298, 127.0.0.1:10309)"
  echo "  6. Verify /healthz, /readyz, /api/go/status (schema=0004, cms/115/quark configured), Portal 404 isolation, Webhook 405 — auto-rollback on ANY failure"
  exit 0
fi

# 2. Build production image offline BEFORE touching running containers
cd "${BASE_DIR}"
docker build --pull=false -f Dockerfile.shadow -t mediahub-go:v2.0.0 .

# 3. Online consistent pre-stop backup using our own offline Go image (ZERO external image pull!)
mkdir -p "${PROD_DATA}/backups"
echo "[Cutover] Running online consistent pre-stop SQLite backup via mediahub-go:v2.0.0 backup-db..."
docker run --rm --user 0:0 \
  -v "${LEGACY_DIR}/data:/src:ro" \
  -v "${PROD_DATA}:/dst" \
  mediahub-go:v2.0.0 backup-db \
  --src /src/mediahub.db \
  --dst /dst/mediahub.db \
  --copy "/dst/backups/mediahub.pre-cutover-${BACKUP_TAG}.db"

# 4. Arm auto-rollback trap BEFORE stopping legacy containers
trap on_error EXIT

echo "[Cutover] Stopping legacy Python containers (preserving containers intact for <5s rollback)..."
LEGACY_STOPPED=1
docker stop mediahub mediahub-edge mediahub-webhook-bridge

# 5. Fast final consistent snapshot after quiesce so zero tail writes are lost
docker run --rm --user 0:0 \
  -v "${LEGACY_DIR}/data:/src:ro" \
  -v "${PROD_DATA}:/dst" \
  mediahub-go:v2.0.0 backup-db \
  --src /src/mediahub.db \
  --dst /dst/mediahub.db

# 6. Start mediahub-go production 4-in-1 container
docker compose -f docker-compose.prod.yml up -d --force-recreate
sleep 3

# 7. Post-cutover health, credentials, and boundary verification (any failure triggers automatic rollback via trap)
curl -fsS http://127.0.0.1:10307/healthz
echo ""
curl -fsS http://127.0.0.1:10307/readyz
echo ""
curl -fsS http://127.0.0.1:10307/api/go/status | python3 -c "
import sys, json
d = json.load(sys.stdin)
assert d.get('databases',{}).get('mediahub',{}).get('schema_version') == '0004', 'bad mh schema'
assert d.get('stage2',{}).get('cms_configured') is True, 'cms not configured'
assert d.get('stage2',{}).get('cms_auth_ok') is True, f\"cms live auth probe failed: {d.get('stage2',{}).get('cms_error')}\"
assert d.get('stage2',{}).get('cloud115_configured') is True, '115 not configured'
assert d.get('stage3',{}).get('quark_configured') is True, 'quark not configured'
print('POST-CHECK status/schema/live-cms-auth/credentials OK')
"
PORTAL_CODE="$(curl -sS -o /dev/null -w '%{http_code}' -H 'X-Forwarded-Proto: https' http://127.0.0.1:10308/api/plugins)"
if [ "$PORTAL_CODE" != "404" ]; then
  echo "POST-CHECK FAIL: portal /api/plugins returned ${PORTAL_CODE}, expected 404!" >&2
  exit 1
fi
BRIDGE_CODE="$(curl -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:10309/api/v1/webhook)"
if [ "$BRIDGE_CODE" != "405" ]; then
  echo "POST-CHECK FAIL: webhook bridge GET returned ${BRIDGE_CODE}, expected 405!" >&2
  exit 1
fi

# Disarm auto-rollback trap on clean success
LEGACY_STOPPED=0
trap - EXIT
echo "[Cutover] SUCCESS: mediahub-go v2.0.0 is live on :10307/:10308/:19298/:10309."
