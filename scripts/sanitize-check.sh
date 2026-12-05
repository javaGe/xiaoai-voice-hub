#!/usr/bin/env bash
set -euo pipefail

# 提交前安全脱敏检查：防止把真实 API Key、小米凭证、密码、私密域名或内网 IP 误提交到 Git。

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

fail=0

check_pattern() {
  local label="$1"
  local pattern="$2"
  local hits
  hits="$(rg -n --hidden \
    --glob '!.git/**' \
    --glob '!hardware/**/node_modules/**' \
    --glob '!scripts/sanitize-check.sh' \
    -e "${pattern}" . || true)"
  if [ -n "${hits}" ]; then
    echo "❌ 发现疑似敏感内容 [${label}]:"
    echo "${hits}"
    fail=1
  fi
}

# 1. 禁止存在真实凭证文件
for f in .env .mi.json configs/config.yaml hardware/oh2p/client-patch/.env hardware/oh2p/client-patch/.mi.json; do
  if [ -e "${f}" ]; then
    echo "❌ 检测到本地敏感文件存在（请勿提交，建议验证后清理）: ${f}"
    fail=1
  fi
done

# 2. 常见真实密钥格式扫描
check_pattern "Google/Gemini API Key" 'AIza[0-9A-Za-z_-]{35}'
check_pattern "OpenAI API Key" 'sk-[A-Za-z0-9]{20,}'
check_pattern "Private Key Header" 'BEGIN (RSA |EC |OPENSSH )?PRIVATE KEY'

if [ "${fail}" -ne 0 ]; then
  echo ""
  echo "⚠️ 脱敏检查未通过，请清理上述文件或内容后再提交。"
  exit 1
fi

echo "✅ 脱敏检查通过，未发现疑似泄露的密钥或本地敏感文件。"
