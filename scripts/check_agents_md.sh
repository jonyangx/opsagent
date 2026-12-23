#!/bin/bash
# check_agents_md.sh — AGENTS.md 散文预算执行器（poteto 方法论：散文自身受机器审计）。
# 规则1：非空行总数 ≤ 40；
# 规则2：每条规则行（以 "- " 开头）必须含 "enforced by:" 指针，无指针即红。
set -u
cd "$(dirname "$0")/.."

F=AGENTS.md
if [ ! -f "$F" ]; then
  echo "check_agents_md: 红（缺 AGENTS.md）" >&2
  exit 1
fi

total=$(grep -cv '^[[:space:]]*$' "$F")
if [ "$total" -gt 40 ]; then
  echo "check_agents_md: 红（$total 非空行 > 40 预算；删条目或代码化）" >&2
  exit 1
fi

miss=$(grep -n '^- ' "$F" | grep -cv 'enforced by:')
if [ "$miss" -gt 0 ]; then
  echo "check_agents_md: 红（$miss 条规则无 enforced by: 指针）" >&2
  grep -n '^- ' "$F" | grep -v 'enforced by:' >&2
  exit 1
fi
echo "check_agents_md: 绿（$total 非空行 ≤ 40，规则全部带 enforcement 指针）"
