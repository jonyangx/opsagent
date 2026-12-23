#!/bin/bash
# check_clock.sh — 确定性红线：internal/ 禁直调 time.Now / time.Since（时钟只走注入点）。
# cmd/ 是唯一边界（main 装配真实时钟）。命中即退出 1。
set -u
cd "$(dirname "$0")/.."

hits=$(grep -rnE 'time\.(Now|Since)\(' internal/ --include='*.go' | grep -v '_test.go' | wc -l | tr -d ' ')
if [ "$hits" -gt 0 ]; then
  echo "check_clock: 红（internal 出现 $hits 处 time.Now/Since，破坏 golden 确定性）" >&2
  grep -rnE 'time\.(Now|Since)\(' internal/ --include='*.go' | grep -v '_test.go' >&2
  exit 1
fi
echo "check_clock: 绿（internal 无直调时钟）"
