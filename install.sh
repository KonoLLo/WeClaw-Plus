#!/bin/sh
set -eu

REPO="KonoLLo/WeClaw-Plus"
BINARY="weclaw"
INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"
# 单元模板只存一份（仓库里的 service/weclaw.service），脚本按同一分支取它。
# 不用 releases/download 取模板：Release 资产只有四平台二进制，没有单元文件。
TEMPLATE_REF="${TEMPLATE_REF:-main}"

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$OS" in
  darwin) echo "macOS prebuilt releases are no longer provided. Build from source instead." >&2; exit 1 ;;
  linux) ;;
  *) echo "Unsupported OS: $OS" >&2; exit 1 ;;
esac

ARCH=$(uname -m)
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) echo "Unsupported architecture: $ARCH" >&2; exit 1 ;;
esac

FILENAME="WeClaw-Plus_${OS}_${ARCH}"
VERSION=$(curl -fsSI "https://github.com/${REPO}/releases/latest" | tr -d '\r' | sed -n 's|^[Ll]ocation: .*/tag/||p' | tail -n 1)
if [ -z "$VERSION" ]; then
  echo "Error: could not determine latest version from ${REPO}." >&2
  exit 1
fi
URL="https://github.com/${REPO}/releases/download/${VERSION}/${FILENAME}"

TMP=$(mktemp "${TMPDIR:-/tmp}/weclaw-download.XXXXXX")
cleanup() { rm -f "$TMP"; }
trap cleanup EXIT HUP INT TERM

echo "Downloading ${URL}..."
curl -fsSL -o "$TMP" "$URL"
EXPECTED=$(curl -fsSL "${URL}.sha256" | awk 'NR == 1 {print $1}')
if [ -z "$EXPECTED" ]; then
  echo "Error: checksum file is empty." >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL=$(sha256sum "$TMP" | awk '{print $1}')
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL=$(shasum -a 256 "$TMP" | awk '{print $1}')
else
  echo "Error: sha256sum or shasum is required." >&2
  exit 1
fi
if [ "$ACTUAL" != "$EXPECTED" ]; then
  echo "Error: SHA256 mismatch; refusing to install." >&2
  exit 1
fi
chmod 0755 "$TMP"

if [ ! -d "$INSTALL_DIR" ]; then
  if [ -w "$(dirname "$INSTALL_DIR")" ]; then
    mkdir -p "$INSTALL_DIR"
  else
    sudo mkdir -p "$INSTALL_DIR"
  fi
fi
if [ -w "$INSTALL_DIR" ]; then
  RUN=""
else
  RUN="sudo"
fi

DEST="${INSTALL_DIR}/${BINARY}"
STAGED="${INSTALL_DIR}/.${BINARY}.new.$$"
BACKUP="${INSTALL_DIR}/.${BINARY}.bak.$(date +%Y%m%d%H%M%S).$$"
$RUN cp "$TMP" "$STAGED"
$RUN chmod 0755 "$STAGED"
if [ -e "$DEST" ]; then
  $RUN mv "$DEST" "$BACKUP"
fi
if ! $RUN mv "$STAGED" "$DEST"; then
  if [ -e "$BACKUP" ]; then
    $RUN mv "$BACKUP" "$DEST"
  fi
  echo "Error: install failed; previous binary restored." >&2
  exit 1
fi
echo "Previous binary (if any) kept at ${BACKUP}"
$RUN ls -1t "${INSTALL_DIR}/.${BINARY}.bak."* 2>/dev/null | tail -n +4 | while IFS= read -r old; do
  $RUN rm -f -- "$old"
done

echo ""
echo "weclaw ${VERSION} installed to ${DEST}"

# 首次运行引导：systemd 单元 + 微信里配服务商。
# API 令牌由程序自己生成到 ~/.weclaw/api_token（0600），脚本不再要求用户手造环境变量。
UNIT_PATH="/etc/systemd/system/weclaw.service"
UNIT_SOURCE="https://raw.githubusercontent.com/${REPO}/${TEMPLATE_REF}/service/weclaw.service"
TMP_UNIT=$(mktemp "${TMPDIR:-/tmp}/weclaw-unit.XXXXXX")
TMP_UNIT_RENDERED="${TMP_UNIT}.rendered"
trap 'rm -f "$TMP" "$TMP_UNIT" "$TMP_UNIT_RENDERED"' EXIT HUP INT TERM

STARTED=""
if command -v systemctl >/dev/null 2>&1; then
  # /etc/systemd 需要 root，与 INSTALL_DIR 是否可写无关，单独判定。
  if [ "$(id -u)" = "0" ]; then
    SYSRUN=""
  elif command -v sudo >/dev/null 2>&1; then
    SYSRUN="sudo"
  else
    SYSRUN="none"
  fi
  if [ "$SYSRUN" = "none" ]; then
    echo "无 root 权限且没有 sudo，跳过服务安装；用 weclaw start 后台启动。"
  elif ! curl -fsSL -o "$TMP_UNIT" "$UNIT_SOURCE"; then
    echo "取不到服务单元模板：${UNIT_SOURCE}"
    echo "跳过服务安装；用 weclaw start 后台启动（或设 TEMPLATE_REF 指向有该文件的分支后重跑）。"
  else
    # 脚本只替换实际安装路径那一行，模板其余内容原样生效＝仓库里只有一份模板。
    if ! sed "s|^ExecStart=.*|ExecStart=${DEST} start -f|" "$TMP_UNIT" > "$TMP_UNIT_RENDERED"; then
      rm -f "$TMP_UNIT_RENDERED"
      echo "渲染服务单元失败，跳过服务安装；用 weclaw start 后台启动。"
    else
      mv "$TMP_UNIT_RENDERED" "$TMP_UNIT"
      if [ -e "$UNIT_PATH" ]; then
        $SYSRUN cp "$UNIT_PATH" "${UNIT_PATH}.bak.$(date +%Y%m%d%H%M%S).$$" \
          && echo "原有服务单元已备份（同目录 .bak.*）"
      fi
      # 手动 weclaw start 起的实例要先停掉，否则和 systemd 实例抢本机 API 端口。
      if "$DEST" status 2>/dev/null | grep -q "is running"; then
        "$DEST" stop >/dev/null 2>&1 || true
        echo "已停止原先手动启动的实例，改由系统服务接管。"
      fi
      if $SYSRUN cp "$TMP_UNIT" "$UNIT_PATH" && $SYSRUN chmod 0644 "$UNIT_PATH" \
         && $SYSRUN systemctl daemon-reload && $SYSRUN systemctl enable --now weclaw; then
        sleep 2
        if [ "$($SYSRUN systemctl is-active --quiet weclaw; echo $?)" = "0" ]; then
          echo "已安装为系统服务并启动（开机自启）。"
          STARTED="systemd"
        else
          echo "服务已安装但当前未处于 active，查看原因："
          echo "  systemctl status weclaw --no-pager"
          echo "  tail -n 50 /root/.weclaw/service.log"
          echo "  tail -n 50 /root/.weclaw/weclaw.log"
          STARTED="failed"
        fi
      else
        echo "服务单元写入失败（权限不足？），改用手动启动方式。"
      fi
    fi
  fi
else
  echo "本机没有 systemctl，跳过服务安装；用 weclaw start 后台启动。"
fi

echo ""
echo "下一步都在手机微信里完成（就是刚才扫码登录的那个机器人账号）："
echo "  1) 发送 /帮助        —— 收到命令表就说明链路已通"
echo "  2) 发送 /配置服务商  —— 按提示贴入 API Key，之后才会正常聊天"
echo "     免费额度可选：Google Gemini（aistudio.google.com/apikey）或智谱（open.bigmodel.cn）"
echo "  未配置服务商前，普通聊天不会回复（本地命令仍会回）。"
echo ""
if [ "$STARTED" = "systemd" ] || [ "$STARTED" = "failed" ]; then
  echo "系统服务以 root 运行，数据目录：/root/.weclaw"
  echo "  程序日志：/root/.weclaw/weclaw.log　服务输出：/root/.weclaw/service.log"
  echo "  配置与令牌：/root/.weclaw/config.json、/root/.weclaw/api_token"
  echo "  手动 weclaw start 用的是当前用户的 ~/.weclaw，两者不是同一份数据。"
else
  echo "配置文件：~/.weclaw/config.json　日志：~/.weclaw/weclaw.log　API 令牌：~/.weclaw/api_token"
fi
if [ -z "$STARTED" ]; then
  echo "启动：weclaw start　停止：weclaw stop　状态：weclaw status"
fi
