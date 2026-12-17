#!/bin/sh
set -eu
umask 077

set -a
. ../bench.conf
set +a

: "${ODYSSEY_COMMIT:?Не задан ODYSSEY_COMMIT}"
mkdir -p ../results
run=$(mktemp -d "../results/commit-$ODYSSEY_COMMIT-XXXXXX")
echo "Результат в $run"

psql "$RESULTS_DATABASE_URL" -X -v ON_ERROR_STOP=1 -c \
  'COPY (SELECT name, setting, unit FROM pg_settings ORDER BY name) TO STDOUT WITH CSV HEADER' > "$run/postgres.csv"
../bin/worker -agents "$AGENTS" -host "$ODYSSEY_HOST" -port "${ODYSSEY_PORT:-6432}" \
  -db benchmark -user benchmark -clients "$CLIENTS" -duration "${WARMUP:-30}" -progress 1 \
  -stand "$STAND-warmup" -commit-hash "$ODYSSEY_COMMIT" \
  -odyssey-config "$ODYSSEY_CONFIG" -postgres-config "$run/postgres.csv" \
  -artifacts-dir "$run/warmup" > "$run/warmup.log" 2>&1

BENCH_CONFIG=/dev/null SERIES_DIR="$run/measurements" sh bench.sh run
read -r candidate < "$run/measurements/ids"
code=0
../bin/baseline-analysis -candidate "$candidate" \
  -threshold-percent "$THRESHOLD_PERCENT" -output "$run/comparison.json" || code=$?
if [ -f "$run/comparison.json" ]; then
  python3 -m json.tool "$run/comparison.json"
fi
exit "$code"
