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
for f in \
  .env \
  .mi.json \
  config.yaml \
  configs/config.yaml \
  cookies.txt \
  deploy/reverse-proxy/Caddyfile \
  deploy/reverse-proxy/nginx.conf \
  hardware/oh2p/client-patch/.env \
  hardware/oh2p/client-patch/.mi.json \
  hardware/oh2p/templates/server.txt \
  hardware/oh2p/templates/init.sh; do
  if [ -e "${f}" ]; then
    echo "❌ 检测到本地敏感文件存在（请勿提交，建议验证后清理）: ${f}"
    fail=1
  fi
done

# 2. 常见真实密钥格式扫描
check_pattern "Google/Gemini API Key" 'AIza[0-9A-Za-z_-]{35}'
check_pattern "OpenAI API Key" 'sk-[A-Za-z0-9]{20,}'
check_pattern "GitHub Token" '(ghp|gho|ghu|ghs|ghr)_[0-9A-Za-z]{36}|github_pat_[0-9A-Za-z_]{22,}'
check_pattern "AWS Access Key" 'AKIA[0-9A-Z]{16}'
check_pattern "Tailscale Auth Key" 'tskey-(auth|api)-[0-9A-Za-z_-]{16,}'
check_pattern "Telegram Bot Token" '[0-9]{8,10}:AA[0-9A-Za-z_-]{33}'
check_pattern "Private Key Header" 'BEGIN (RSA |EC |OPENSSH )?PRIVATE KEY'
check_pattern "Local macOS User Path" '/Users/[A-Za-z0-9._-]+/'
check_pattern "Tailscale CGNAT IP" '\b100\.(6[4-9]|[7-9][0-9]|1[0-1][0-9]|12[0-7])\.[0-9]{1,3}\.[0-9]{1,3}\b'

if [ "${fail}" -ne 0 ]; then
  echo ""
  echo "⚠️ 脱敏检查未通过，请清理上述文件或内容后再提交。"
  exit 1
fi

echo "✅ 脱敏检查通过，未发现疑似泄露的密钥或本地敏感文件。"
