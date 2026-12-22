#!/bin/sh
set -eu

. ../bench.conf
export RESULTS_DATABASE_URL
series=../results/$1
mkdir "$series"
cp "$ODYSSEY_CONFIG" "$series/odyssey.conf"

for i in 1 2 3 4 5 6; do
  echo "$i/6"
  ../bin/worker \
    -agents "$AGENTS" -host "$ODYSSEY_HOST" -port "${ODYSSEY_PORT:-6432}" \
    -db benchmark -user benchmark -clients "$CLIENTS" -duration "$DURATION" -progress 5 \
    -stand "$STAND" -commit-hash "$ODYSSEY_COMMIT" \
    -odyssey-config "$series/odyssey.conf" -postgres-config postgres.conf \
    -artifacts-dir "$series/$i" > "$series/$i.log" 2>&1
  ls "$series/$i" >> "$series/groups"
done
paste -sd, "$series/groups" > "$series/ids"
