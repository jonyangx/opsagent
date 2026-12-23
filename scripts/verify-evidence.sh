#!/bin/bash
# 正常套件两次、变体套件一次，各用独立目录，绝不从旧 eval/out 或 golden 更新生成验收证据。
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d "${TMPDIR:-/tmp}/opsagent-verify.XXXXXX")
trap 'rm -rf "$work"' EXIT

# 顶层 replay 只跑应通过的用例。独立执行三个必须判红的用例，
# 每例由 TestVariants 检查分类、错误和未发布状态，防止其他失败掩盖误判。
go test -count=1 -v -run '^TestVariants$' ./internal/eval/harness | tee "$work/variants.log"
for variant in budget tool-error legal-ref; do
  grep -Fq -- "--- PASS: TestVariants/variant-$variant (" "$work/variants.log" || {
    echo "missing variant: $variant" >&2
    exit 1
  }
done

go test -count=1 ./internal/evidence ./internal/rca ./internal/store
for pkg in ./internal/eval ./internal/eval/harness; do
  go test -count=1 -cover "$pkg" | tee "$work/coverage"
  awk '/coverage:/ {for(i=1;i<NF;i++) if($i=="coverage:" && $(i+1)+0>=85) ok=1}
       END {exit !ok}' "$work/coverage" || { echo "$pkg coverage <85% or missing" >&2; exit 1; }
done

go build -o "$work/opsagent" ./cmd/opsagent
for run in first second variants; do
  dir="$work/$run"
  mkdir -p "$dir/eval"
  cp -R eval/cases eval/fixtures "$dir/eval/"
  cp -R runbooks "$dir/"
  if [ "$run" != variants ]; then
    (cd "$dir" && "$work/opsagent" replay --root . eval/cases)
    continue
  fi

  # 独立验证 CLI：套件非零不足以证明每例都被拒绝。
  rc=0
  (cd "$dir" && "$work/opsagent" replay --root . eval/cases/variants) >"$work/cli.log" 2>&1 || rc=$?
  echo "variants: expecting three individual FAIL results (exit 1)"
  cat "$work/cli.log"
  [ "$rc" -eq 1 ] && [ ! -e "$dir/eval/out/report.json" ] || exit 1
  for variant in budget tool-error legal-ref; do
    grep -Eq "^\[FAIL\] variant-$variant steps=1 chain=[0-9a-f]{12}$" "$work/cli.log" || exit 1
  done
done
diff -ru "$work/first/eval/out" "$work/second/eval/out"
echo "verify-evidence: GREEN (3 variants rejected, report + traces + audits byte-identical)"
