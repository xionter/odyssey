#!/bin/sh
set -eu

[ "$#" -eq 1 ] || { echo 'Использование: sh build-commit.sh COMMIT' >&2; exit 1; }
commit=$(git rev-parse --verify --end-of-options "$1^{commit}")
mkdir -p ../bin/commits
build=../bin/commits/$commit
mkdir "$build"
build=$(realpath "$build")

trap 'git worktree remove --force "$build/source" 2>/dev/null || true' 0
trap 'exit 130' INT
trap 'exit 143' TERM
git worktree add --detach "$build/source" "$commit"
cmake -S "$build/source" -B "$build/build" -DCMAKE_BUILD_TYPE=Release
cmake --build "$build/build" -j 2
cp "$build/build/sources/odyssey" "$build/odyssey"
echo "Бинарник: $build/odyssey"
