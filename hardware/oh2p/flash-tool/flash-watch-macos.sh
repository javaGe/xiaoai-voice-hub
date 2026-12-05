#!/usr/bin/env bash
set -euo pipefail

# OH2P macOS 高频 U-Boot 握手捕获脚本
# 针对真机实测痛点：音箱上电时 U-Boot USB 握手窗口不到 1 秒，原版 sleep 1 极易错过。
# 本脚本以 0.1s 间隔轮询 `macos/update identify 7`，捕获成功后即可继续执行 ./flash delay/switch/system。

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
UPDATE_BIN="${SCRIPT_DIR}/macos/update"
INTERVAL="${FLASH_POLL_INTERVAL:-0.1}"

if [ "$(uname -s)" != "Darwin" ]; then
  echo "❌ 该脚本仅支持 macOS"
  exit 1
fi

if [ ! -x "${UPDATE_BIN}" ]; then
  echo "⚠️ 未找到 ${UPDATE_BIN}，尝试先运行 ./fetch-flash-bin.sh ..."
  "${SCRIPT_DIR}/fetch-flash-bin.sh"
fi

echo "🚀 高频 U-Boot 握手监听已启动（间隔 ${INTERVAL}s）"
echo "📌 请按以下步骤操作硬件："
echo "   1. 保持 Type-C 数据线插在音箱底部与 Mac 之间不要拔（优先 USB-A 转 C 线接扩展坞）"
echo "   2. 拔掉【音箱电源线】，等 3 秒待灯完全熄灭后重新插上电源"
echo "   3. 若 macOS 弹出「允许配件连接」，立即点击允许"
echo ""

attempts=0
while true; do
  attempts=$((attempts + 1))
  out="$("${UPDATE_BIN}" identify 7 2>&1 || true)"
  if [ -n "${out}" ] && ! echo "${out}" | grep -q "ERR"; then
    echo ""
    echo "✅ 成功捕获音箱 U-Boot 刷机模式！（第 ${attempts} 次探测）"
    echo "${out}"
    echo ""
    echo "接下来在同一目录依次执行刷机三连（切勿拔线或断电）："
    echo "  ./flash delay 15"
    echo "  ./flash switch boot0"
    echo "  ./flash system system0 ../client-patch/assets/mico_all_616cd9d93_1.62.2/root-patched.squashfs"
    exit 0
  fi
  if [ $((attempts % 50)) -eq 0 ]; then
    printf "⏳ 仍在等待设备进入 U-Boot 握手窗口（已探测 %d 次）...\n" "${attempts}"
  fi
  sleep "${INTERVAL}"
done
