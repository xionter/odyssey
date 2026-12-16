#!/bin/sh
set -eu
umask 077
. ../bench.conf
export RESULTS_DATABASE_URL

[ -f ../results/baseline/complete ] && [ -f ../results/candidate/complete ] || {
  echo 'Нет готовых baseline и candidate.' >&2
  exit 1
}
read -r baseline < ../results/baseline/ids
read -r candidate < ../results/candidate/ids
report=../results/comparison.json
[ ! -e "$report" ] || { echo "Отчёт существует: $report" >&2; exit 1; }
code=0
../bin/baseline-analysis \
  -baseline "$baseline" -candidate "$candidate" \
  -threshold-percent "$THRESHOLD_PERCENT" -output "$report" || code=$?

if [ -f "$report" ]; then
  python3 -m json.tool "$report"
fi
exit "$code"
