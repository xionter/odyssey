#!/bin/sh
set -eu
mkdir -p ../bin
cd worker
go build -o ../../bin/worker .
go build -o ../../bin/baseline-analysis ./cmd/baseline-analysis
