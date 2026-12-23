#!/bin/sh
set -eu

. ../bench.conf
export RESULTS_DATABASE_URL
psql "$RESULTS_DATABASE_URL" -X -c \
  'COPY (SELECT name, setting, unit FROM pg_settings ORDER BY name) TO STDOUT WITH CSV HEADER' \
  > postgres.conf
../bin/worker -agents "$AGENTS" -host "$ODYSSEY_HOST" -port "${ODYSSEY_PORT:-6432}" \
  -db benchmark -user benchmark -clients "$CLIENTS" -duration "${WARMUP:-30}" -progress 1 \
  -stand "$STAND-warmup" -commit-hash "$ODYSSEY_COMMIT" \
  -odyssey-config "$ODYSSEY_CONFIG" -postgres-config postgres.conf \
  -artifacts-dir warmup
sh bench.sh "$ODYSSEY_COMMIT"
read -r candidate < "../results/$ODYSSEY_COMMIT/ids"
../bin/baseline-analysis -candidate "$candidate" \
  -threshold-percent "$THRESHOLD_PERCENT"
