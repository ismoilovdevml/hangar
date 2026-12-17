#!/usr/bin/env bash
# Hangar on Apache Ozone: starts an Ozone cluster (three datanodes and the
# S3 Gateway, docker-compose.yaml next to this script), then runs
# test/e2e/run-docker.sh with the server's blob store in an Ozone bucket and
# the S3 blob store conformance test against the gateway.
#
#   test/e2e/ozone/run.sh                    # the default selection below
#   test/e2e/ozone/run.sh -run 'TestNpm'     # extra arguments go to go test
#
#   OZONE_IMAGE     Ozone image (default apache/ozone:2.2.1)
#   OZONE_S3_PORT   S3 Gateway port on 127.0.0.1 (default 59878)
#   KEEP=1          leave the Ozone cluster running afterwards
#
# The other variables of run-docker.sh (E2E_PORT, E2E_PG_PORT, ...) apply.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
export OZONE_S3_PORT=${OZONE_S3_PORT:-59878}
project=hangar-e2e-ozone
compose=(docker compose -p "$project" -f "$here/docker-compose.yaml")
bucket=hangar

cleanup() {
  local rc=$?
  if [[ $rc -ne 0 ]]; then
    echo "--- ozone s3g logs (tail)"
    "${compose[@]}" logs --tail 100 s3g 2>&1 || true
  fi
  if [[ "${KEEP:-0}" != 1 ]]; then
    "${compose[@]}" down -v >/dev/null 2>&1 || true
  fi
  exit "$rc"
}
trap cleanup EXIT

"${compose[@]}" down -v >/dev/null 2>&1 || true
"${compose[@]}" up -d

# Writes fail until SCM leaves safe mode: all three datanodes registered
# and a replicated pipeline open.
for i in $(seq 1 120); do
  if "${compose[@]}" exec -T scm ozone admin safemode status 2>/dev/null | grep -q 'out of safe mode'; then
    break
  fi
  if [[ $i -eq 120 ]]; then
    echo "Ozone SCM did not leave safe mode" >&2
    exit 1
  fi
  sleep 3
done
# S3 buckets live in the s3v volume.
"${compose[@]}" exec -T s3g ozone sh bucket create "/s3v/$bucket"

endpoint="http://127.0.0.1:$OZONE_S3_PORT"
# Without Kerberos the gateway takes any access key and does not check
# signatures; a secured cluster issues keys with `ozone s3 getsecret`.
export E2E_S3_ENDPOINT=$endpoint E2E_S3_BUCKET=$bucket
export E2E_S3_ACCESS_KEY=hangar E2E_S3_SECRET_KEY=hangar-secret
export HANGAR_E2E_SERVER_STORAGE_KIND=s3
export HANGAR_E2E_SERVER_STORAGE_S3_ENDPOINT=$endpoint
export HANGAR_E2E_SERVER_STORAGE_S3_BUCKET=$bucket
export HANGAR_E2E_SERVER_STORAGE_S3_PREFIX=registry
export HANGAR_E2E_SERVER_STORAGE_S3_USE_PATH_STYLE=true
export HANGAR_E2E_SERVER_STORAGE_S3_ACCESS_KEY_ID=hangar
export HANGAR_E2E_SERVER_STORAGE_S3_SECRET_ACCESS_KEY=hangar-secret

if [[ $# -eq 0 ]]; then
  # Large layers and models (multipart), proxies, uploads and deletes.
  set -- -run 'TestSmoke|TestDocker$|TestOCI$|TestPyPI|TestMaven|TestNPM$|TestHuggingFace|TestMLflow|TestRawE2E|TestBundle'
fi
"$here/../run-docker.sh" "$@"
