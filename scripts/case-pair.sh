#!/bin/bash
# case-pair.sh — 评测伴随门禁（README §3：Runbook/Prompt 变更必须随附脱敏回放用例）。
# 规则：相对 merge-base 与 main 的 diff 中，runbooks/** 或 prompt/** 有变更时，
# eval/cases/** 必须也有变更；否则退出 1。
# 豁免：提交信息含 `case-pair-exempt: <reason>` 的范围整体豁免（豁免被审计打印）。
# 白名单化设计（红线 #7）：只盯这三类路径，其他文件变更不受影响。
set -u
cd "$(dirname "$0")/.."

base=origin/main
if ! git rev-parse --verify -q "${base}" >/dev/null 2>&1; then
  # 本地无 origin/main（首次推送/无远端）：以 merge-base with HEAD 的上游为准，或直接放行
  echo "case-pair: 跳过（无 origin/main 可比对）"
  exit 0
fi

mb=$(git merge-base HEAD "${base}" 2>/dev/null)
if [ -z "${mb:-}" ]; then
  echo "case-pair: 跳过（无 merge-base）"
  exit 0
fi

changed=$(git diff --name-only "${mb}" HEAD)
[ -z "${changed}" ] && { echo "case-pair: 绿（无变更）"; exit 0; }

runbook_changed=$(echo "${changed}" | grep -E '^(runbooks|prompt)/' | wc -l | tr -d ' ')
case_changed=$(echo "${changed}" | grep -E '^eval/cases/' | wc -l | tr -d ' ')
exempt=$(git log --format='%B' "${mb}"..HEAD | grep -c 'case-pair-exempt:' || true)

if [ "${exempt}" -gt 0 ]; then
  echo "case-pair: 豁免生效（${exempt} 处 case-pair-exempt: 声明，已审计留痕）"
  exit 0
fi

if [ "${runbook_changed}" -gt 0 ] && [ "${case_changed}" -eq 0 ]; then
  echo "case-pair: 红（runbooks/prompt 变更 ${runbook_changed} 个文件，但 eval/cases 无伴随变更）" >&2
  echo "${changed}" | grep -E '^(runbooks|prompt)/' >&2
  exit 1
fi
echo "case-pair: 绿（runbook 变更 ${runbook_changed}，cases 伴随 ${case_changed}）"
