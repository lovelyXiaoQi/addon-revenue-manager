#!/usr/bin/env bash
# 启用、停用自动更新（arris-update.timer）。步骤见 deploy/AUTO-UPDATE.md。
#
#   sudo bash /opt/arris/current/deploy/vm/setup-update.sh             启用：检查工具和 /etc/arris/update.env，试查一次，
#                                                                     装好 arris-update.service、.timer，启用定时器
#   sudo bash /opt/arris/current/deploy/vm/setup-update.sh --disable   停用定时器（正在进行的那一次会做完）
#
# 单元从 /opt/arris/current/deploy/vm/ 复制：和定时器运行的 arris-update.sh 是同一个版本。重复运行没有副作用。
# 只是想临时不让它升级，用 arris-update.sh hold（定时器照跑，只记结果）。
set -euo pipefail
umask 077
export LC_ALL=C.UTF-8 PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

readonly SRC=/opt/arris/current/deploy/vm
readonly UNIT_DIR=/etc/systemd/system
readonly CONF=/etc/arris/update.env

die() { printf '错误：%s\n' "$*" >&2; exit 1; }
say() { printf '==> %s\n' "$*"; }

usage() {
  awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "$0"
  exit "${1:-2}"
}

DISABLE=0
case $# in
  0) ;;
  1)
    case $1 in
      --disable) DISABLE=1 ;;
      -h | --help) usage 0 ;;
      *) usage ;;
    esac
    ;;
  *) usage ;;
esac

[ "$(id -u)" = 0 ] || die "请用 root 运行：sudo bash $0 …"
if ! command -v systemctl >/dev/null || [ ! -d /run/systemd/system ]; then die "这台机器没有在用 systemd。"; fi

if [ "$DISABLE" = 1 ]; then
  if [ -e "$UNIT_DIR/arris-update.timer" ]; then
    systemctl disable --now -q arris-update.timer || die "没能停用 arris-update.timer。"
  fi
  if systemctl is-active -q arris-update.service 2>/dev/null; then
    say "这会儿正在运行的那一次会做完（不打断升级）：sudo journalctl -u arris-update -f"
  fi
  say "已停用自动更新。"
  echo "单元文件留在 $UNIT_DIR，设置留在 $CONF。不再用了：sudo rm $CONF，再到 GitHub 上删掉那个令牌。"
  exit 0
fi

# 定时器以 root 运行的脚本、单元：它们和每一级上级目录都只能由 root 修改，否则别人换掉它就能以 root 执行任意命令。
trusted() {
  local p=$1 st
  while :; do
    st=$(stat -c '%u %a' -- "$p") || return 1
    if [ -L "$p" ] || [ "${st%% *}" != 0 ] || (((8#${st#* } & 8#022) != 0)); then return 1; fi
    if [ "$p" = / ]; then return 0; fi
    p=$(dirname -- "$p")
  done
}
real_src=$(readlink -f -- "$SRC") || die "没有 $SRC：平台还没装。"
for f in arris-update.sh arris-update.service arris-update.timer; do
  [ -f "$real_src/$f" ] || die "$SRC 里没有 $f：先把平台升级到带自动更新的版本（手册 11.1）。"
  trusted "$real_src/$f" || die "$real_src/$f 或它的上级目录不归 root、别人可以修改，或者是符号链接。"
done
[ -x "$real_src/arris-update.sh" ] || die "$real_src/arris-update.sh 没有执行权限：重新运行一次 install.sh upgrade。"

for c in curl perl tar gzip sha256sum flock df find awk mktemp; do
  command -v "$c" >/dev/null || die "缺少命令 $c。"
done
perl -MJSON::PP -e 1 2>/dev/null || die "perl 没有 JSON::PP：sudo apt install -y perl"

if [ -L "$CONF" ] || [ ! -f "$CONF" ]; then
  die "没有 $CONF（或者它是符号链接）：照 $SRC/update.env.example 写一份（deploy/AUTO-UPDATE.md 第 4 步）。"
fi
st=$(stat -c '%u %a' -- "$CONF")
if [ "${st%% *}" != 0 ] || ! [[ ${st#* } =~ ^[46]00$ ]]; then
  die "$CONF 要归 root、权限 600：sudo chown root:root $CONF && sudo chmod 600 $CONF"
fi

say "试查一次（arris-update.sh check，不改任何东西）"
rc=0
"$SRC/arris-update.sh" check || rc=$?
case $rc in
  0) ;;
  1) say "试查的结论是不会升级（原因见上面）。定时器照样每次检查、记下结果。" ;;
  *) die "试查没有通过（退出码 $rc，原因见上面）：修好后再运行。" ;;
esac

for u in arris-update.service arris-update.timer; do
  tmp=$(mktemp "$UNIT_DIR/.$u.XXXXXX")
  if ! { cat -- "$real_src/$u" >"$tmp" && chmod 644 "$tmp" && mv -fT "$tmp" "$UNIT_DIR/$u"; }; then
    rm -f "$tmp"
    die "写不了 $UNIT_DIR/$u。"
  fi
done
systemctl daemon-reload
systemctl enable --now -q arris-update.timer || die "没能启用 arris-update.timer：sudo systemctl enable --now arris-update.timer"
say "已启用：一两分钟内运行第一次，之后每 5 分钟左右一次。"
systemctl list-timers --no-pager arris-update.timer || true
echo "结果：sudo $SRC/arris-update.sh status；日志：sudo journalctl -u arris-update -n 50 --no-pager"
