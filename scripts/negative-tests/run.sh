#!/bin/bash
# negative-tests/run.sh — 护栏自证（编译期）：四个「必须编译失败」样例。
# 机制：把样例拷进模块内临时包（internal 可见性要求），go build 必须失败且错误
# 指向预期缺失；全过 → 退出 0，任一样例编译通过（护栏失效）→ 退出 1。
# 注意 macOS bash 3.2 + UTF-8 locale：$var 紧邻全角字符会被解析成超长变量名，
# 所有变量引用一律加 ${} 花括号。
set -u
cd "$(dirname "$0")/../.."

WORK=.negtest_work
rm -rf "${WORK}"
mkdir -p "${WORK}"
trap 'rm -rf "${WORK}"' EXIT

pass=0; total=0
run_case() {
  local name="$1" want="$2" src="scripts/negative-tests/cases/${1}.go"
  total=$((total + 1))
  mkdir -p "${WORK}/${name}"
  # 剥掉 //go:build ignore 标签行+空行（样例靠它躲过 go vet ./...；临时包必须真实编译）
  tail -n +3 "${src}" > "${WORK}/${name}/main.go"
  local err rc
  err=$(go build -o /dev/null "./${WORK}/${name}" 2>&1)
  rc=$?
  if [ "${rc}" -eq 0 ]; then
    echo "NEG-FAIL: ${name} compiled (guard broken!)" >&2
    return 1
  fi
  if ! echo "${err}" | grep -q "${want}"; then
    echo "NEG-FAIL: ${name} failed compile but error mismatch, want /${want}/:" >&2
    echo "${err}" | head -3 >&2
    return 1
  fi
  pass=$((pass + 1))
  echo "  ok ${name}: $(echo "${err}" | head -1 | cut -c1-96)"
}

echo "negative-tests: compile-time guard self-check"
run_case "forge-approval"        "unknown field\|unexported field\|cannot refer to"
run_case "mutator-into-registry" "does not implement\|cannot use"
run_case "diagnosis-literal"     "unknown field\|cannot refer to"
run_case "readonly-touch-write"  "undefined"
if [ "${pass}" -ne "${total}" ]; then
  echo "negative-tests: RED (${pass}/${total})" >&2
  exit 1
fi
echo "negative-tests: GREEN (${pass}/${total} guards all blocking)"
