#!/usr/bin/env bash
# 每日备份：arris-backup.timer 每天北京时间 03:30 运行一次（root）。
#   1. 维护门禁（/etc/arris/db-maintenance，换库没做完）在的时候不做，记为失败；
#   2. 等安装、升级、恢复数据库结束（和它们共用 /run/arris-db.lock，这里拿共享锁）；
#   3. arris-cli backup 写到 backups/ 下的临时名 .partial-arris-…db；设置了钩子时，这时就以 arris 的身份读一次、
#      复制进 root 私有的临时目录，算出摘要；
#   4. arris-cli db-check 检查临时名那份，再算一次它的摘要，和副本的对得上才改成正式名 arris-年月日-时分秒.db
#      （没通过的删掉，不混进"最近的备份"）。正式名就是"做完、检查过"；
#   5. 清理：最新的 KEEP_COUNT 份正式备份一定留；更旧的、超过 KEEP_DAYS 天的才删。最后一份不会被删。
#      只认 arris-*.db：手工改名留下的（例如演练通过的 verified-*.db）不动；
#   6. 放开锁；设置了 HOOK 时，把副本的路径和摘要交给钩子（加密、传到异地），钩子结束后删掉副本。
# backups/ 归服务用户 arris：对它的读写、改名、删除都以 arris 的身份做，root 不在里面按路径"先查后用"。
# 设置在 /etc/arris/backup.env。手动跑一次：sudo systemctl start arris-backup.service && sudo journalctl -u arris-backup -n 20
#
# 备份里没有服务器密钥（ARRIS_SECRET_KEY，在 /etc/arris/arris.env 里）：恢复时要另外拿出离线保存的那一份。
# 钩子绝不能把 /etc/arris/arris.env 和数据库备份传到同一个地方。
set -euo pipefail
export LC_ALL=C.UTF-8 PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
umask 077

readonly CONF=/etc/arris/backup.env
readonly DIR=/var/lib/arris/backups
readonly CLI=/usr/local/bin/arris-cli
readonly LOCK=/run/arris-db.lock
readonly GATE=/etc/arris/db-maintenance
KEEP_DAYS=14
KEEP_COUNT=14
HOOK=''

die() { printf '错误：%s\n' "$*" >&2; exit 1; }

# 锁的文件描述符（9）不关：子进程一起拿着，父进程被杀时锁要等子进程也退出才释放。
as_arris() { (cd / && exec /usr/sbin/runuser -u arris -- "$@"); }

if [ -e "$GATE" ]; then
  die "数据库正在维护（$GATE，换库没做完）：这次没有备份。见手册 12.1。"
fi

# 逐行读「名字=值」，只认 KEEP_DAYS、KEEP_COUNT 和 HOOK，不当作脚本执行。
if [ -r "$CONF" ]; then
  n=0
  while IFS= read -r line || [ -n "$line" ]; do
    n=$((n + 1))
    case $line in '' | '#'*) continue ;; esac
    case $line in
      KEEP_DAYS=*) KEEP_DAYS=${line#*=} ;;
      KEEP_COUNT=*) KEEP_COUNT=${line#*=} ;;
      HOOK=*) HOOK=${line#*=} ;;
      *) die "$CONF 第 $n 行看不懂（只认 KEEP_DAYS=、KEEP_COUNT=、HOOK=，值不加引号）。" ;;
    esac
  done <"$CONF"
fi
[[ $KEEP_DAYS =~ ^[1-9][0-9]{0,3}$ ]] || die "$CONF 里的 KEEP_DAYS=$KEEP_DAYS 不对，应该是 1–9999 的整数。"
[[ $KEEP_COUNT =~ ^[1-9][0-9]{0,3}$ ]] || die "$CONF 里的 KEEP_COUNT=$KEEP_COUNT 不对，应该是 1–9999 的整数。"

# 钩子以 root 运行：它本身和它的每一级上级目录都只能由 root 修改、都不是符号链接，否则别人换掉它就能以 root 执行任意命令。
# 每一级都只有 root 能改，检查和执行之间也就没有别人插得进来。
check_hook() {
  local path=$1 p st
  [[ $path == /* ]] || die "HOOK 要写绝对路径，实际是「$path」。"
  [ -f "$path" ] && [ ! -L "$path" ] || die "找不到备份钩子 $path（或者它是符号链接）。"
  [ -x "$path" ] || die "备份钩子 $path 没有执行权限：sudo chmod 700 $path"
  p=$path
  while :; do
    st=$(stat -c '%u %a' -- "$p") || die "读不了 $p。"
    if [ -L "$p" ] || [ "${st%% *}" != 0 ] || (((8#${st#* } & 8#022) != 0)); then
      die "$p 不归 root、别的用户可以修改，或者是符号链接：不运行这个钩子。"
    fi
    if [ "$p" = / ]; then break; fi
    p=$(dirname -- "$p")
  done
}
if [ -n "$HOOK" ]; then check_hook "$HOOK"; fi

if [ ! -e "$LOCK" ]; then (umask 077 && : >>"$LOCK") || die "建不了锁文件 $LOCK。"; fi
exec 9<"$LOCK"
flock -w 1800 -s 9 || die "等了 30 分钟，安装、升级或恢复数据库还没结束：这次没有备份。"
# 拿到锁之后再看一次门禁：等锁的时候可能有人开始了恢复。
if [ -e "$GATE" ]; then die "数据库正在维护（$GATE）：这次没有备份。"; fi

work=''
cleanup() { if [ -n "$work" ]; then rm -rf "$work"; fi; }
trap cleanup EXIT

name=arris-$(TZ=Asia/Shanghai date +%Y%m%d-%H%M%S).db
tmp=$DIR/.partial-$name
as_arris mkdir -p "$DIR" || die "建不了 $DIR。"
if as_arris test -e "$DIR/$name"; then die "$DIR/$name 已经存在。"; fi

# arris-cli 自己也拿共享锁，和这里拿着的共享锁不冲突。
if ! "$CLI" backup "$tmp"; then
  as_arris rm -f "$tmp" || true
  die "arris-cli backup 失败（原因见上面）。"
fi

copy_sum=''
if [ -n "$HOOK" ]; then
  # 交给钩子的副本：现在就读（arris 读，只能读到它本来就能读的），写进 root 私有的临时目录（服务的 PrivateTmp 之内）。
  work=$(mktemp -d /var/tmp/arris-backup-hook.XXXXXX) || die "建不了临时目录。"
  as_arris cat -- "$tmp" >"$work/$name" || { as_arris rm -f "$tmp" || true; die "复制 $tmp 给钩子时失败。"; }
  copy_sum=$(sha256sum <"$work/$name" | cut -d' ' -f1) || die "算不出副本的摘要。"
fi

rc=0
out=$("$CLI" db-check --db "$tmp" 2>&1) || rc=$?
if [ "$rc" != 0 ]; then
  as_arris rm -f "$tmp" || true
  case $rc in
    2) why='文件不存在' ;;
    3) why='完整性、外键或结构检查不通过' ;;
    4) why='结构版本比程序新' ;;
    5) why='服务器密钥对不上' ;;
    *) why='检查没能完成' ;;
  esac
  die "备份没通过检查（db-check 退出码 $rc，$why），已删掉：$out"
fi
if [ -n "$copy_sum" ]; then
  # 检查过的那份和交给钩子的副本是同一份字节。
  checked_sum=$(as_arris sha256sum -- "$tmp" | cut -d' ' -f1) || die "算不出 $tmp 的摘要。"
  if [ "$checked_sum" != "$copy_sum" ]; then
    as_arris rm -f "$tmp" || true
    die "交给钩子的副本和检查过的备份对不上（摘要不同），两份都不用了。"
  fi
fi
as_arris sync -- "$tmp" && as_arris mv -T "$tmp" "$DIR/$name" && as_arris sync -- "$DIR" ||
  die "没能把 $tmp 改成正式的文件名。"
echo "本地备份：$DIR/$name（$(printf '%s\n' "$out" | tail -n 1)）"

# 清理：按名字（时间在前）倒序，最新的 KEEP_COUNT 份不动；更旧的里面，超过 KEEP_DAYS 天的删掉。以 arris 的身份做。
all=$(as_arris find "$DIR" -maxdepth 1 -type f -name 'arris-*.db' -printf '%f\n' | sort -r) || die "列不出 $DIR 里的备份。"
old=$(as_arris find "$DIR" -maxdepth 1 -type f -name 'arris-*.db' -mmin +$((KEEP_DAYS * 1440)) -printf '%f\n') ||
  die "列不出 $DIR 里的旧备份。"
deleted=0
i=0
while IFS= read -r f; do
  if [ -z "$f" ]; then continue; fi
  i=$((i + 1))
  if ((i <= KEEP_COUNT)); then continue; fi
  if grep -qxF -- "$f" <<<"$old"; then
    as_arris rm -f -- "$DIR/$f" || die "删不掉 $DIR/$f。"
    deleted=$((deleted + 1))
  fi
done <<<"$all"
if [ "$deleted" != 0 ]; then echo "删掉了 $deleted 份超过 $KEEP_DAYS 天、又不在最新 $KEEP_COUNT 份里的本地备份。"; fi
as_arris find "$DIR" -maxdepth 1 -type f -name '.partial-*' -mmin +1440 -delete || true

# 钩子可能要上传很久：不拿着锁。
flock -u 9
exec 9<&-

if [ -z "$HOOK" ]; then
  echo "没有设置异地备份的钩子（/etc/arris/backup.env 的 HOOK）：备份只在这台虚拟机上。"
  exit 0
fi
printf '%s  %s\n' "$copy_sum" "$name" >"$work/$name.sha256"
echo "运行备份钩子 $HOOK（副本的 SHA-256：$copy_sum）"
rc=0
"$HOOK" "$work/$name" "$copy_sum" || rc=$?
[ "$rc" = 0 ] || die "备份钩子 $HOOK 失败（退出码 $rc）。本地备份 $DIR/$name 已经做好了。"
echo "备份钩子完成。"
