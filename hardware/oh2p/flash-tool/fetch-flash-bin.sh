#!/usr/bin/env bash
set -euo pipefail

# 下载并校验 macOS Amlogic USB 刷机工具 (macos/update)
# 上游来源: stevenjoezhang/xiaoai-agent (源自 @khadas/utils & @numbqq)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TARGET_DIR="${SCRIPT_DIR}/macos"
UPDATE_BIN="${TARGET_DIR}/update"
EXPECTED_SHA256="19f37cc129d061512c24bffbbad3a51355d976c12d6091366fe7dfce3c949b30"
UPSTREAM_URL="${FLASH_BIN_URL:-https://raw.githubusercontent.com/stevenjoezhang/xiaoai-agent/main/deploy/flash-tool/macos/update}"

if [ "$(uname -s)" != "Darwin" ]; then
  echo "❌ 该脚本仅适用于 macOS。Windows 用户请使用 Amlogic USB Burning Tool 或 WSL/Linux 工具链。"
  exit 1
fi

mkdir -p "${TARGET_DIR}"

if [ -x "${UPDATE_BIN}" ]; then
  ACTUAL="$(shasum -a 256 "${UPDATE_BIN}" | awk '{print $1}')"
  if [ "${ACTUAL}" = "${EXPECTED_SHA256}" ]; then
    echo "✅ macos/update 已就绪且 SHA256 校验通过"
    exit 0
  fi
  echo "⚠️ 现有 macos/update 校验和不一致，重新下载..."
fi

echo "⬇️ 正在从上游拉取 macos/update ..."
curl -fL --retry 3 -o "${UPDATE_BIN}.tmp" "${UPSTREAM_URL}"

ACTUAL="$(shasum -a 256 "${UPDATE_BIN}.tmp" | awk '{print $1}')"
if [ "${ACTUAL}" != "${EXPECTED_SHA256}" ]; then
  rm -f "${UPDATE_BIN}.tmp"
  echo "❌ SHA256 校验失败！"
  echo "   期望: ${EXPECTED_SHA256}"
  echo "   实际: ${ACTUAL}"
  exit 1
fi

mv "${UPDATE_BIN}.tmp" "${UPDATE_BIN}"
chmod +x "${UPDATE_BIN}"
echo "✅ 下载并校验成功: ${UPDATE_BIN}"
echo "💡 提示: 请确认已安装 libusb-compat (brew install libusb-compat)"
