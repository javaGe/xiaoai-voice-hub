#!/usr/bin/env bash
set -euo pipefail

# XiaoAI Voice Hub 0→1 环境与链路一键体检脚本
# 用法:
#   ./scripts/doctor.sh [--wss-url https://voice.example.com] [--speaker-ip 192.168.1.100] [--state-file ./data/state.json]

WSS_URL=""
SPEAKER_IP=""
STATE_FILE="./data/state.json"

while [ $# -gt 0 ]; do
  case "$1" in
    --wss-url) WSS_URL="$2"; shift 2 ;;
    --speaker-ip) SPEAKER_IP="$2"; shift 2 ;;
    --state-file) STATE_FILE="$2"; shift 2 ;;
    -h|--help)
      sed -n '4,6p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *) echo "未知参数: $1"; exit 1 ;;
  esac
done

echo "=== 1. 本机基础工具检查 ==="
for tool in git curl ssh scp node python3; do
  if command -v "${tool}" >/dev/null 2>&1; then
    echo "  ✅ ${tool}: $(command -v "${tool}")"
  else
    echo "  ⚠️ ${tool}: 未安装"
  fi
done

if command -v go >/dev/null 2>&1; then
  echo "  ✅ go: $(go version)"
else
  echo "  ℹ️ go: 未安装（如仅在本机刷机、在云服务器编译可忽略）"
fi

if [ "$(uname -s)" = "Darwin" ]; then
  echo "=== 2. macOS 刷机依赖检查 ==="
  for pkg in libusb-compat squashfs; do
    if brew list "${pkg}" >/dev/null 2>&1; then
      echo "  ✅ brew ${pkg}: 已安装"
    else
      echo "  ⚠️ brew ${pkg}: 未安装（刷机打包前请执行: brew install ${pkg}）"
    fi
  done
fi

if [ -n "${GEMINI_API_KEY:-}" ]; then
  echo "=== 3. Gemini API 连通性检查 ==="
  http_code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "https://generativelanguage.googleapis.com/v1beta/models?key=${GEMINI_API_KEY}" || echo "000")"
  if [ "${http_code}" = "200" ]; then
    echo "  ✅ Gemini API Key 与网络出口正常 (HTTP 200)"
  else
    echo "  ❌ Gemini API 检测失败 (HTTP ${http_code})，请检查 Key 或服务器代理/地区网络"
  fi
else
  echo "=== 3. Gemini API 连通性检查 ==="
  echo "  ℹ️ 未检测到 GEMINI_API_KEY 环境变量，跳过在线校验"
fi

if [ -n "${WSS_URL}" ]; then
  echo "=== 4. 公网 WSS 入口鉴权检查 ==="
  http_url="${WSS_URL/wss:\/\//https://}"
  http_url="${http_url%%\?*}"
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "${http_url}" || echo "000")"
  if [ "${code}" = "401" ]; then
    echo "  ✅ ${http_url} 返回 HTTP 401（路由通畅且 Basic Auth 生效）"
  else
    echo "  ⚠️ ${http_url} 返回 HTTP ${code}（预期 401；请检查隧道/反代与服务监听状态）"
  fi
fi

if [ -n "${SPEAKER_IP}" ]; then
  echo "=== 5. 音箱局域网 SSH 端口探测 (${SPEAKER_IP}:22) ==="
  banner="$(nc -G 2 -w 2 "${SPEAKER_IP}" 22 </dev/null 2>/dev/null | head -n 1 | tr -d '\r' || true)"
  if [ -n "${banner}" ]; then
    echo "  ✅ 探测到 SSH Banner: ${banner}"
  else
    echo "  ⚠️ 无法直连 ${SPEAKER_IP}:22（若使用 macOS 且开启了代理 TUN 模式，请在系统终端检查本地网络权限或关闭 TUN 代理后重试）"
  fi
fi

if [ -f "${STATE_FILE}" ]; then
  echo "=== 6. 服务端运行状态快照 (${STATE_FILE}) ==="
  cat "${STATE_FILE}"
  echo ""
fi
