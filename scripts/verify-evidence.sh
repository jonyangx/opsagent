#!/bin/bash
# 两个独立工作目录，绝不从旧 eval/out 或 golden 更新生成验收证据。
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d "${TMPDIR:-/tmp}/opsagent-verify.XXXXXX")
trap 'rm -rf "$work"' EXIT

go test -count=1 ./internal/evidence ./internal/rca ./internal/store
for pkg in ./internal/eval ./internal/eval/harness; do
  go test -count=1 -cover "$pkg" | tee "$work/coverage"
  awk '/coverage:/ {for(i=1;i<NF;i++) if($i=="coverage:" && $(i+1)+0>=85) ok=1}
       END {exit !ok}' "$work/coverage" || { echo "$pkg coverage <85% or missing" >&2; exit 1; }
done

go build -o "$work/opsagent" ./cmd/opsagent
for run in first second; do
  dir="$work/$run"
  mkdir -p "$dir/eval"
  cp -R eval/cases eval/fixtures "$dir/eval/"
  cp -R runbooks "$dir/"
  (cd "$dir" && "$work/opsagent" replay --root . eval/cases)
done
diff -ru "$work/first/eval/out" "$work/second/eval/out"
echo "verify-evidence: GREEN (report + traces byte-identical)"
