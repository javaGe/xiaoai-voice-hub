#!/usr/bin/env bash
set -euo pipefail

# 一键部署 open-xiaoai ARMv7 客户端至已开启 SSH 的小爱音箱 (OH2P)
# 上游客户端来源: https://github.com/cxjava/open-xiaoai (MIT License)
#
# 用法:
#   ./install-client.sh --ip 192.168.1.100 --ws-url "wss://voice.example.com?u=xiaoai&p=YOUR_PASS"
# 可选参数:
#   --backend usock|noop       默认 usock（强烈推荐，支持硬件唤醒与连续对话）
#   --version v20261118        open-xiaoai 客户端发行版本标签
#   --enable-autostart         同时写入 /data/init.sh 并以 daemon 模式后台启动
#   --legacy-ssh               启用旧版 Dropbear SSH 兼容算法与 IPQoS=none

SPEAKER_IP=""
WS_URL=""
BACKEND="usock"
CLIENT_VERSION="v20261118"
ENABLE_AUTOSTART="false"
LEGACY_SSH="false"

usage() {
  sed -n '3,14p' "$0" | sed 's/^# \{0,1\}//'
  exit 1
}

while [ $# -gt 0 ]; do
  case "$1" in
    --ip) SPEAKER_IP="$2"; shift 2 ;;
    --ws-url) WS_URL="$2"; shift 2 ;;
    --backend) BACKEND="$2"; shift 2 ;;
    --version) CLIENT_VERSION="$2"; shift 2 ;;
    --enable-autostart) ENABLE_AUTOSTART="true"; shift ;;
    --legacy-ssh) LEGACY_SSH="true"; shift ;;
    -h|--help) usage ;;
    *) echo "❌ 未知参数: $1"; usage ;;
  esac
done

if [ -z "${SPEAKER_IP}" ] || [ -z "${WS_URL}" ]; then
  echo "❌ 必须提供 --ip 和 --ws-url"
  usage
fi

if [ "${BACKEND}" != "usock" ] && [ "${BACKEND}" != "noop" ]; then
  echo "❌ --backend 仅支持 usock 或 noop"
  exit 1
fi

SSH_OPTS=(-o StrictHostKeyChecking=accept-new -o ConnectTimeout=10)
if [ "${LEGACY_SSH}" = "true" ]; then
  SSH_OPTS+=(
    -4
    -o IPQoS=none
    -o HostKeyAlgorithms=+ssh-rsa
    -o PubkeyAcceptedAlgorithms=+ssh-rsa
    -o KexAlgorithms=+diffie-hellman-group14-sha1,diffie-hellman-group1-sha1
  )
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

CLIENT_TAR_URL="https://github.com/cxjava/open-xiaoai/releases/download/${CLIENT_VERSION}/client_Linux_armv7.tar.gz"
INIT_SH_URL="https://raw.githubusercontent.com/cxjava/open-xiaoai/main/apps/client/scripts/init.sh"

echo "⬇️ 1/4 下载 open-xiaoai 客户端 (${CLIENT_VERSION}) 与守护脚本..."
curl -fL --retry 3 -o "${TMP_DIR}/client_Linux_armv7.tar.gz" "${CLIENT_TAR_URL}"
curl -fL --retry 3 -o "${TMP_DIR}/init.sh" "${INIT_SH_URL}"

echo "📤 2/4 上传客户端到音箱 root@${SPEAKER_IP}:/data/open-xiaoai/ ..."
ssh "${SSH_OPTS[@]}" "root@${SPEAKER_IP}" "mkdir -p /data/open-xiaoai"
scp -O "${SSH_OPTS[@]}" "${TMP_DIR}/client_Linux_armv7.tar.gz" "${TMP_DIR}/init.sh" "root@${SPEAKER_IP}:/data/open-xiaoai/"

echo "⚙️ 3/4 在音箱端解压并写入 server.txt（使用 -capture-backend=${BACKEND}）..."
SERVER_TXT_LINE="-capture-backend=${BACKEND} ${WS_URL}"
ssh "${SSH_OPTS[@]}" "root@${SPEAKER_IP}" "sh -s" <<REMOTE_EOF
set -e
cd /data/open-xiaoai
tar -xzf client_Linux_armv7.tar.gz
chmod +x client init.sh
printf '%s\n' '${SERVER_TXT_LINE}' > /data/open-xiaoai/server.txt
REMOTE_EOF

if [ "${ENABLE_AUTOSTART}" = "true" ]; then
  echo "🚀 4/4 配置 /data/init.sh 开机自启并启动后台守护..."
  ssh "${SSH_OPTS[@]}" "root@${SPEAKER_IP}" "sh -s" <<'REMOTE_EOF'
set -e
cat <<'INIT_EOF' > /data/init.sh
#!/bin/sh
sleep 10
/data/open-xiaoai/init.sh daemon
INIT_EOF
chmod +x /data/init.sh
/data/open-xiaoai/init.sh stop >/dev/null 2>&1 || true
/data/open-xiaoai/init.sh daemon
sleep 2
/data/open-xiaoai/init.sh status
REMOTE_EOF
  echo "✅ 音箱端已安装并后台运行！"
else
  echo "✅ 4/4 上传与配置完成！建议先 SSH 登录音箱前台试运行验证："
  echo "   ssh root@${SPEAKER_IP}"
  echo "   /data/open-xiaoai/init.sh start"
  echo "验证语音对话正常后，再执行："
  echo "   ./install-client.sh --ip ${SPEAKER_IP} --ws-url '<你的WSS地址>' --enable-autostart"
fi
