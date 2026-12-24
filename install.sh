#!/bin/sh
set -eu

REPO="KonoLLo/WeClaw-Plus"
BINARY="weclaw"
INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"
# Only installation, never an implicit login, service start or restart.
print_next_steps() {
  MODE="$1"
  DEST_PATH="$2"
  RUNNER="$3"
  echo ""
  if [ "$MODE" = "systemd" ]; then
    echo "本次只安装服务单元，未自动启动、启用或重启服务。"
    echo "系统服务使用 root 的 /root/.weclaw；首次使用请在交互终端依次执行："
    printf '  %s"%s" login\n' "$RUNNER" "$DEST_PATH"
    printf '  %ssystemctl enable --now weclaw\n' "$RUNNER"
    echo "已有服务且已登录：确认升级窗口后重启即可（不要重复扫码）。"
    printf '  %ssystemctl restart weclaw\n' "$RUNNER"
    printf '  %ssystemctl status weclaw --no-pager\n' "$RUNNER"
    echo "若当前有手动启动的实例，先由其原用户停止，避免同时占用本地端口。"
    echo "日志：/root/.weclaw/weclaw.log、/root/.weclaw/service.log"
  else
    echo "手动运行（保持同一系统用户）；首次使用请在交互终端依次执行："
    printf '  "%s" login\n' "$DEST_PATH"
    printf '  "%s" start -f\n' "$DEST_PATH"
    echo "已登录时跳过 login；日志与配置位于当前用户的 ~/.weclaw。"
  fi
  echo "确认启动后，在已扫码的微信机器人内发送 /帮助 检查链路，再用 /配置服务商 配置。"
  echo "也可在相同系统用户终端使用 weclaw accounts list、weclaw accounts setup <编号>。"
  echo "Key 以账号数据库为准；请勿在 config.json 新增或更换服务商 api_key。"
}

# Explicit no-network/no-write preview of the exact follow-up guidance.
if [ "${1:-}" = "--plan" ]; then
  echo "预览：下载稳定发行版、校验 SHA256、备份和安装二进制；可用时安装服务单元。此模式不下载、不写文件、不登录、不启动服务。"
  print_next_steps systemd "${INSTALL_DIR}/${BINARY}" "sudo "
  print_next_steps manual "${INSTALL_DIR}/${BINARY}" ""
  exit 0
fi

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
# Match the service template to the selected release, not a moving main branch.
TEMPLATE_REF="${TEMPLATE_REF:-$VERSION}"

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

UNIT_INSTALLED=""
SYSRUN=""
if command -v systemctl >/dev/null 2>&1; then
  # /etc/systemd 与二进制安装目录的写权限分开判断。
  if [ "$(id -u)" = "0" ]; then
    SYSRUN=""
  elif command -v sudo >/dev/null 2>&1; then
    SYSRUN="sudo"
  else
    SYSRUN="none"
  fi
  if [ "$SYSRUN" = "none" ]; then
    echo "无 root 权限且没有 sudo，跳过服务安装。"
  elif ! curl -fsSL -o "$TMP_UNIT" "$UNIT_SOURCE"; then
    echo "取不到服务单元模板：${UNIT_SOURCE}"
    echo "跳过服务安装；可选择包含该模板的版本或手动运行。"
  else
    if ! sed "s|^ExecStart=.*|ExecStart=${DEST} start -f|" "$TMP_UNIT" > "$TMP_UNIT_RENDERED"; then
      rm -f "$TMP_UNIT_RENDERED"
      echo "渲染服务单元失败，跳过服务安装。"
    else
      mv "$TMP_UNIT_RENDERED" "$TMP_UNIT"
      if [ -e "$UNIT_PATH" ]; then
        if ! $SYSRUN cp "$UNIT_PATH" "${UNIT_PATH}.bak.$(date +%Y%m%d%H%M%S).$$"; then
          echo "原有服务单元备份失败，拒绝覆盖。"
          print_next_steps manual "$DEST" ""
          exit 1
        fi
        echo "原有服务单元已备份（同目录 .bak.*）"
      fi
      # Intentionally do not stop any running instance, enable, start or
      # restart systemd here. Login needs an interactive terminal and the
      # service must use the same identity/home as that login.
      if $SYSRUN cp "$TMP_UNIT" "$UNIT_PATH" && $SYSRUN chmod 0644 "$UNIT_PATH" \
         && $SYSRUN systemctl daemon-reload; then
        UNIT_INSTALLED="yes"
      else
        echo "服务单元写入或重新加载失败；请检查权限、修复后再启动。"
      fi
    fi
  fi
else
  echo "本机没有 systemctl，跳过服务安装。"
fi

if [ "$UNIT_INSTALLED" = "yes" ]; then
  if [ -n "$SYSRUN" ]; then PREFIX="$SYSRUN "; else PREFIX=""; fi
  print_next_steps systemd "$DEST" "$PREFIX"
else
  print_next_steps manual "$DEST" ""
fi
