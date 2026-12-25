#!/bin/bash
# check_deps.sh — 模型 SDK 依赖边界（选型 spec §5.1 的代码化，独立审查 major#1 修复）。
# 断言①：全仓依赖图零模型 SDK（模型只活在 internal/llmplanner 单包；真客户端
#         接入单落地时改为 llmplanner 白名单制）；
# 断言②：import 方向——llmplanner 只许被 harness（组合根）import（全仓白名单）；
# 断言③：仓内零公网模型端点硬编码（端点经 env 注入）。
# 真客户端（openai-go/anthropic-sdk-go）落地时：只许出现在 internal/llmplanner 的 go.mod 图内。
set -u
cd "$(dirname "$0")/.."

fail=0

# go list 失败 = 工具链/模块损坏 → 显式 RED，不静默吞掉（独立审查 finding#2）。
# 防护承诺范围：go1.26 对无法解析的 import 仍返回 0（只有模块图损坏才非零）——
# 该闸只防 go.mod 级损坏；import 缺失由 go vet/go test 在门禁序列中更早拦截。
if ! go list ./... >/dev/null 2>&1; then
  echo "check_deps: RED — go list failed（模块/工具链损坏，断言不可信）" >&2
  go list ./... 2>&1 | head -5 >&2
  exit 1
fi

# ① 全仓依赖图零模型 SDK（PoC 期；真客户端接入单落地时改为 llmplanner 白名单制——见脚本头）
sdk_hits=$(go list -deps ./... 2>/dev/null | grep -Eci "openai|anthropic" || true)
if [ "${sdk_hits}" -gt 0 ]; then
  echo "check_deps: RED — repo dependency graph contains model SDK (${sdk_hits} pkgs)" >&2
  go list -deps ./... 2>/dev/null | grep -Ei "openai|anthropic" >&2
  fail=1
fi

# ② import 方向断言（全仓 import 边白名单）：llmplanner 只许被 harness（组合根）
# import；子包/cmd 一起被覆盖——不存在第二个组合根的静默通道（独立审查 finding#3）
PKG=github.com/wbkunlun/opsagent/internal/llmplanner
bad_importers=$(go list -f '{{range .Imports}}{{println . $.ImportPath}}{{end}}' ./... 2>/dev/null \
  | awk -v pkg="${PKG}" '$1 == pkg {print $2}' | grep -Ev "internal/eval/harness$" || true)
if [ -n "${bad_importers}" ]; then
  echo "check_deps: RED — llmplanner imported outside harness composition root:" >&2
  echo "${bad_importers}" >&2
  fail=1
fi

# ③ 仓内零公网模型端点（api.example.com 为 RFC 保留文档域，允许）
ep_hits=$(grep -rEn "api\.(anthropic|openai)\.com" --include='*.go' --include='*.yaml' --include='*.yml' --include='*.json' internal/ cmd/ eval/ runbooks/ 2>/dev/null | grep -v '_test.go' | wc -l | tr -d ' ')
if [ "${ep_hits}" -gt 0 ]; then
  echo "check_deps: RED — hardcoded public model endpoints: ${ep_hits}" >&2
  grep -rEn "api\.(anthropic|openai)\.com" --include='*.go' internal/ cmd/ eval/ 2>/dev/null | grep -v '_test.go' >&2
  fail=1
fi

# ④ 主机工具包互不 import（spec 2026-12-25 §4 不变量3：探针数据经证据账本/
#    文件交接，不直连——防上帝包与隐式耦合；ebpf/flamegraph 互不 import，
#    二者也不 import telemetry）
for pkg in internal/tool/ebpf internal/tool/flamegraph; do
  case "${pkg}" in
    internal/tool/ebpf) others="flamegraph telemetry" ;;
    internal/tool/flamegraph) others="ebpf telemetry" ;;
  esac
  for other in ${others}; do
    hits=$(go list -f '{{range .Imports}}{{println .}}{{end}}' "./${pkg}" 2>/dev/null \
      | grep -c "internal/tool/${other}$" || true)
    if [ "${hits}" -gt 0 ]; then
      echo "check_deps: RED — ${pkg} imports internal/tool/${other}（主机工具互不 import，数据经账本/文件交接）" >&2
      fail=1
    fi
  done
done

if [ "${fail}" -ne 0 ]; then
  echo "check_deps: RED" >&2
  exit 1
fi
echo "check_deps: GREEN (repo-wide SDK clean, import direction clean, no hardcoded endpoints, host tools decoupled)"
