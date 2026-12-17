#!/bin/sh
set -eu
umask 077

. "${BENCH_CONFIG:-../bench.conf}"
export RESULTS_DATABASE_URL

case "${1:-}" in
  baseline|candidate) series=../results/$1 ;;
  run) series=${SERIES_DIR:?Не задан SERIES_DIR} ;;
  *) echo 'Использование: sh bench.sh baseline|candidate|run' >&2; exit 1 ;;
esac

: "${ODYSSEY_COMMIT:?Не задан ODYSSEY_COMMIT}"
mkdir -p ../results
mkdir "$series"
cp "$ODYSSEY_CONFIG" "$series/odyssey.conf"
psql "$RESULTS_DATABASE_URL" -X -v ON_ERROR_STOP=1 -c \
  'COPY (SELECT name, setting, unit FROM pg_settings ORDER BY name) TO STDOUT WITH CSV HEADER' > "$series/postgres.csv"

for number in 1 2 3; do
  echo "$number/3"
  ../bin/worker \
    -agents "$AGENTS" -host "$ODYSSEY_HOST" -port "${ODYSSEY_PORT:-6432}" \
    -db benchmark -user benchmark \
    -clients "$CLIENTS" -duration "$DURATION" -progress 5 \
    -stand "$STAND" -commit-hash "$ODYSSEY_COMMIT" \
    -odyssey-config "$series/odyssey.conf" \
    -postgres-config "$series/postgres.csv" \
    -artifacts-dir "$series/$number" > "$series/$number.log" 2>&1 || {
      cat "$series/$number.log"
      exit 1
    }
  cat "$series/$number.log"
  set -- "$series/$number"/*
  [ "$#" -eq 1 ] && [ -d "$1" ] || {
    echo 'Не найдена группа' >&2
    exit 1
  }
  basename "$1" >> "$series/groups"
done

paste -sd, "$series/groups" > "$series/ids"
touch "$series/complete"
echo "Серия: $series"
