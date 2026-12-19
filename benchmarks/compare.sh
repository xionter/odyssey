#!/bin/sh
set -eu

. ../bench.conf
read -r baseline < ../results/baseline/ids
read -r candidate < ../results/candidate/ids
../bin/baseline-analysis \
  -baseline "$baseline" -candidate "$candidate" \
  -threshold-percent "$THRESHOLD_PERCENT"
