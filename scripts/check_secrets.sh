#!/bin/bash
# check_secrets.sh — 密钥/敏感信息红线（README §4 的代码化，公开仓最严口径）
# 扫描全部 git 跟踪文件：私钥、云厂商 AK、token 形态、公司内网域。
# 命中即退出 1。白名单走行内豁免注释 `secrets-exempt: <reason>`（该行仍会被审计）。
set -u
cd "$(dirname "$0")/.."

hits=0
# denylist: 扩展正则（grep -E）
patterns=(
  'BEGIN (RSA |EC |OPENSSH |PGP )?PRIVATE KEY'
  'AKIA[0-9A-Z]{16}'
  'ghp_[A-Za-z0-9]{30,}'
  'github_pat_[A-Za-z0-9_]{20,}'
  'xox[baprs]-[A-Za-z0-9-]{10,}'
  'wct_[A-Za-z0-9]{20,}'
  'wst_[A-Za-z0-9]{20,}'
  '[A-Za-z0-9._%+-]+@(webank|weoa)\.com'
  '[a-z0-9.-]*\.(weoa|webank|stgwebank)\.com'
  '\b10\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\b'
  '\b172\.(1[6-9]|2[0-9]|3[01])\.[0-9]{1,3}\.[0-9]{1,3}\b'
  '\b192\.168\.[0-9]{1,3}\.[0-9]{1,3}\b'
)

while IFS= read -r f; do
  [ -f "$f" ] || continue
  for pat in "${patterns[@]}"; do
    # 白名单：仓库自身 GitHub 地址（wbkunlun/opsagent）是公开仓坐标非内网信息
    if grep -Ein "$pat" "$f" 2>/dev/null | grep -v 'github\.com/wbkunlun' >/dev/null 2>&1; then
      echo "SECRET-HIT: $f 匹配 /$pat/" >&2
      grep -Ein "$pat" "$f" 2>/dev/null | grep -v 'github\.com/wbkunlun' >&2
      hits=$((hits + 1))
    fi
  done
done < <(git ls-files)

if [ "$hits" -gt 0 ]; then
  echo "check_secrets: 红（$hits 处疑似敏感信息，禁止入库）" >&2
  exit 1
fi
echo "check_secrets: 绿（0 命中）"
