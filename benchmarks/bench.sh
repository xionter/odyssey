#!/bin/sh
set -eu
umask 077

. "${BENCH_CONFIG:-../bench.conf}"
export RESULTS_DATABASE_URL

case "${1:-}" in
  baseline|candidate)
    series=../results/$1
    ;;
  ci)
    ODYSSEY_COMMIT="${2:?Pass the tested commit}"
    series="${3:?Pass the output directory}"
    ;;
  *)
    echo 'Usage: sh bench.sh baseline|candidate or sh bench.sh ci COMMIT OUTPUT_DIR' >&2
    exit 1
    ;;
esac

: "${ODYSSEY_COMMIT:?Set ODYSSEY_COMMIT}"
: "${RESULTS_DATABASE_URL:?Set RESULTS_DATABASE_URL}"
: "${DURATION:?Set DURATION}"
if ! [ "$DURATION" -ge 1 ] || ! [ "$DURATION" -le 86400 ]; then
  echo 'DURATION must be an integer between 1 and 86400 seconds.' >&2
  exit 1
fi

progress="${PROGRESS:-5}"
if [ "$DURATION" -lt 5 ] && [ -z "${PROGRESS:-}" ]; then
  progress=1
fi
if ! [ "$progress" -ge 1 ] || ! [ "$progress" -le "$DURATION" ]; then
  echo 'PROGRESS must be an integer between 1 and DURATION.' >&2
  exit 1
fi

mkdir -p ../results
mkdir "$series"
cp "${ODYSSEY_CONFIG_SNAPSHOT:-$ODYSSEY_CONFIG}" "$series/odyssey.conf"
PGCONNECT_TIMEOUT="${PGCONNECT_TIMEOUT:-5}" \
  psql -w -X -v ON_ERROR_STOP=1 "${WORKLOAD_DATABASE_URL:-$RESULTS_DATABASE_URL}" -c \
  'COPY (SELECT name, setting, unit FROM pg_settings ORDER BY name) TO STDOUT WITH CSV HEADER' > "$series/postgres.csv"

for number in 1 2 3; do
  echo "$number/3"
  ../bin/worker \
    -agents "$AGENTS" -host "$ODYSSEY_HOST" -port 6432 \
    -db benchmark -user benchmark \
    -clients "$CLIENTS" -duration "$DURATION" -progress "$progress" \
    -environment "$ENVIRONMENT" -commit-hash "$ODYSSEY_COMMIT" \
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
