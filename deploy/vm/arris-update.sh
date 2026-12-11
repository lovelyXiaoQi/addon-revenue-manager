#!/usr/bin/env bash
# 自动更新：arris-update.timer 每 5 分钟左右运行一次（root）。到 GitHub 查最新的正式发布，比现在装的新、核对都通过，
# 就交给包里的 deploy/install.sh upgrade。启用、暂停、出了问题怎么办见 deploy/AUTO-UPDATE.md。
#
#   arris-update.sh [run] [--allow-unknown-base]   定时器运行的。--allow-unknown-base 只放行这一次：现在的提交在 GitHub
#                                                  上找不到、或者和新版本分叉了，也照样升级（往回退任何时候都不做）
#   arris-update.sh check [--allow-unknown-base]   只看不动：现在的版本、最新的发布、会不会升级、为什么
#   arris-update.sh status                         上一次的结果（/var/lib/arris-update/status.json）
#   arris-update.sh hold [原因]                    暂停自动更新；unhold 恢复
#   arris-update.sh retry 版本                     把记成失败的版本从失败名单里拿掉，下次照常试
#
# run 依次做，哪一步不满足就停下、记下原因，什么都不改：
#   1. root；拿到自己的锁；/etc/arris/update.env 归 root、权限 600、带令牌；没有暂停（/etc/arris/update-hold）；
#      没有维护门禁；平台装过（/opt/arris/current/VERSION）
#   2. 查最新的正式发布。401、403：令牌不对；404：还没有发布；连不上：记下，连续 3 次才算问题
#   3. 核对发布：不是草稿、预发布；标签 v 开头；恰好一个 arris-版本-linux-amd64.tar.gz 和它的 .sha256；大小；digest
#   4. 版本一样不动；在失败名单里不装；只往前：标签指向的提交要是包名里的提交，GitHub 的 compare 要是 ahead
#   5. 平台服务在运行、数据库锁空着，才下载到 root 私有的新目录；SHA-256 要同时等于 digest 和 .sha256 文件里的值
#   6. 列出包里的文件、核对之后解开（--no-same-owner），包里的 VERSION 要对得上、要有 deploy/install.sh
#   7. bash 包/deploy/install.sh upgrade：0、4 成功；3 新版本在运行、公网没验收通过，不重试；1 已回滚，记进失败名单；
#      5 和别的：服务可能停着，自动暂停、记进失败名单，等人处理
#   8. 下载目录只留最近 3 个
# 结果写进 /var/lib/arris-update/status.json（root 写、别人可读；格式见 deploy/AUTO-UPDATE.md）。
#
# 令牌：不出现在命令行参数、日志、状态文件、错误信息里。给 curl 的请求头放在 /run 下 root 私有的临时文件里；
# install.sh 在只带 PATH、LC_ALL 的干净环境里运行。每一次接口请求都带令牌，没有令牌就不运行。
# 解析 JSON 用 perl 的 JSON::PP（Debian 的 perl 包里有）。
#
# 自测专用：--test-root 目录（必须是第一个参数）。所有系统路径加上这个前缀，PATH 不重设（自测把假的 curl 等放在最前面）。
# 只有命令行参数能打开它，环境变量打不开。见 deploy/test/update-test.sh。
set -euo pipefail
shopt -u patsub_replacement 2>/dev/null || true
export LC_ALL=C.UTF-8
umask 077

TEST_ROOT=''
if [ "${1:-}" = --test-root ]; then
  if [ $# -lt 2 ] || [[ $2 != /* ]] || [ ! -d "$2" ]; then
    printf '错误：--test-root 后面要跟一个已经存在的目录（绝对路径）。\n' >&2
    exit 2
  fi
  TEST_ROOT=$2
  shift 2
else
  export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
fi
readonly TEST_ROOT

# 不让环境变量改变 curl、perl 的行为：代理只认配置里的 PROXY，CA 用系统的。
unset CURL_HOME CURL_CA_BUNDLE SSL_CERT_FILE SSL_CERT_DIR http_proxy https_proxy HTTP_PROXY HTTPS_PROXY ALL_PROXY all_proxy \
  NO_PROXY no_proxy PERL5LIB PERLLIB PERL5OPT PERL5DB PERLIO PERL_UNICODE
# 配置的值只放在这几个变量里。先 unset：继承了同名的环境变量时，赋值后会被导出给子进程。
unset CFG_REPO CFG_TOKEN CFG_PROXY CFG_API
CFG_REPO='' CFG_TOKEN='' CFG_PROXY='' CFG_API=''

readonly ETC=$TEST_ROOT/etc/arris
readonly CONF=$ETC/update.env
readonly HOLD=$ETC/update-hold
readonly GATE=$ETC/db-maintenance
readonly CURRENT=$TEST_ROOT/opt/arris/current
readonly STATE_DIR=$TEST_ROOT/var/lib/arris-update
readonly STATUS=$STATE_DIR/status.json
readonly FAILED=$STATE_DIR/failed
readonly NETFAILS_FILE=$STATE_DIR/net-fails
readonly ATTEMPT_FILE=$STATE_DIR/last-attempt
readonly DOWNLOADS=$STATE_DIR/downloads
readonly RUN_DIR=$TEST_ROOT/run
readonly LOCK=$RUN_DIR/arris-update.lock
readonly DB_LOCK=$RUN_DIR/arris-db.lock
readonly DEFAULT_API=https://api.github.com
readonly CMD=/opt/arris/current/deploy/vm/arris-update.sh

readonly NET_FAIL_ALERT=3        # 连续几次连不上 GitHub 才算问题（约 15 分钟）
readonly KEEP_DOWNLOADS=3        # 交给过 install.sh 的下载目录留最近几个
readonly CONNECT_TIMEOUT=10      # 秒
readonly API_TIMEOUT=30          # 一次接口请求最多多少秒
readonly DOWNLOAD_TIMEOUT=300    # 下载一个资产最多多少秒
readonly API_MAX_BYTES=$((20 * 1024 * 1024))
readonly PKG_MIN_BYTES=$((1024 * 1024))
readonly PKG_MAX_BYTES=$((100 * 1024 * 1024))
readonly SUM_MIN_BYTES=66 SUM_MAX_BYTES=512
readonly VERSION_RE='^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$'
readonly TAG_RE='^v[0-9][0-9A-Za-z._-]{0,39}$'

# 从接口来的 JSON 只经过这段 perl：只取用得到的字段，字符串里规整字符以外的一律换成 ?，再由下面按格式核对。
readonly PERL_JSON='
use strict;
use warnings;
use JSON::PP ();
my $kind = shift @ARGV;
my $raw = do { local $/; <STDIN> };
my $j = eval { JSON::PP->new->utf8->decode($raw) };
exit 3 unless ref $j eq "HASH";
sub str {
  my $v = shift;
  return "" if !defined $v || ref $v;
  $v =~ s/[^A-Za-z0-9._:+-]/?/g;
  return substr($v, 0, 200);
}
sub num {
  my $v = shift;
  return "" if !defined $v;
  return "?" if ref $v || $v !~ /\A[0-9]{1,15}\z/;
  return $v;
}
sub flag {
  my $v = shift;
  return "?" unless JSON::PP::is_bool($v);
  return $v ? 1 : 0;
}
if ($kind eq "release") {
  print "draft|", flag($j->{draft}), "\n";
  print "prerelease|", flag($j->{prerelease}), "\n";
  print "tag|", str($j->{tag_name}), "\n";
  my $list = $j->{assets};
  exit 4 unless ref $list eq "ARRAY";
  for my $x (@$list) {
    my $h = ref $x eq "HASH" ? $x : {};
    print join("|", "asset", num($h->{id}), str($h->{name}), num($h->{size}), str($h->{state}), str($h->{digest})), "\n";
  }
} elsif ($kind eq "compare") {
  print "status|", str($j->{status}), "\n";
  print "ahead_by|", num($j->{ahead_by}), "\n";
  print "behind_by|", num($j->{behind_by}), "\n";
} else {
  exit 5;
}
'

MODE='' LOCKED=0 FINISHED=0 PHASE=prepare GOT_SIGNAL='' ALLOW_UNKNOWN_BASE=0
API_BASE='' WORK='' PKG_DIR='' PKG_KEEP=0 PKG=''
CUR_VERSION='' CUR12='' NET_FAILS=0
L_TAG='' L_VERSION='' L12='' L_SHA=''
T_ID='' T_NAME='' T_SIZE='' T_STATE='' T_DIGEST='' S_ID='' S_NAME='' S_SIZE='' S_STATE='' S_DIGEST=''
HOLD_BY='' HOLD_AT='' HOLD_REASON=''
A_VERSION='' A_STARTED='' A_FINISHED='' A_EXIT='' A_RESULT=''
HTTP_CODE='' CURL_RC=0 CURL_ERR=''

# ---------------------------------------------------------------------------
# 输出
# ---------------------------------------------------------------------------

# scrub_to 变量名 文字：万一令牌混进了要输出的文字，换成 ***。这几个小函数都用 printf -v，不起子进程。
scrub_to() {
  local _scrub=$2
  if [ ${#CFG_TOKEN} -ge 8 ]; then _scrub=${_scrub//"$CFG_TOKEN"/***}; fi
  printf -v "$1" '%s' "$_scrub"
}
scrub() {
  local _s
  scrub_to _s "$1"
  printf '%s' "$_s"
}
say()  { local _m; scrub_to _m "$*"; printf '==> %s\n' "$_m"; }
info() { local _m; scrub_to _m "$*"; printf '    %s\n' "$_m"; }
warn() { local _m; scrub_to _m "$*"; printf '注意：%s\n' "$_m" >&2; }
die()  { local _m; scrub_to _m "$*"; printf '错误：%s\n' "$_m" >&2; exit 1; }

usage() {
  awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "$0"
  exit "${1:-2}"
}

fmt_time() {
  if [[ ${1:-} =~ ^[0-9]+$ ]] && date -d "@$1" '+%Y-%m-%d %H:%M:%S %z' 2>/dev/null; then return 0; fi
  printf '%s' "${1:-?}"
}

one_line() {  # 一行、控制字符换成空格、最多 200 个字
  local s=${1//[[:cntrl:]]/ }
  printf '%s' "${s:0:200}"
}

json_to() {  # json_to 变量名 文字：放进 JSON 字符串的内容（不带两边的引号）
  local _j
  scrub_to _j "$2"
  _j=${_j//\\/\\\\}
  _j=${_j//\"/\\\"}
  _j=${_j//[[:cntrl:]]/ }
  printf -v "$1" '%s' "$_j"
}

num_to() {  # num_to 变量名 值：整数原样，别的写 null
  if [[ ${2:-} =~ ^[0-9]{1,15}$ ]]; then printf -v "$1" '%s' "$2"; else printf -v "$1" 'null'; fi
}

human_size() { awk -v b="$1" 'BEGIN { printf "%.1f MB", b / 1048576 }'; }

# ---------------------------------------------------------------------------
# 文件
# ---------------------------------------------------------------------------

owner_mode() { stat -c '%u %a' -- "$1"; }

# put_text 文件 权限 内容：同目录里的临时文件写好再改名，读的一方要么看到旧的、要么看到新的。
put_text() {
  local tmp
  tmp=$(mktemp "$(dirname -- "$1")/.$(basename -- "$1").XXXXXX") || return 1
  if printf '%s' "$3" >"$tmp" && chmod "$2" -- "$tmp" && mv -fT -- "$tmp" "$1"; then return 0; fi
  rm -f -- "$tmp"
  return 1
}

ensure_dir() {  # ensure_dir 目录 权限
  if [ -L "$1" ] || { [ -e "$1" ] && [ ! -d "$1" ]; }; then die "$1 不是目录（或者是符号链接）。"; fi
  mkdir -p -- "$1" || die "建不了 $1。"
  chmod "$2" -- "$1" || die "改不了 $1 的权限。"
  local om
  om=$(owner_mode "$1") || die "读不了 $1 的属主。"
  [ "${om%% *}" = 0 ] || die "$1 不归 root。"
}

load_netfails() {
  NET_FAILS=0
  if [ -f "$NETFAILS_FILE" ]; then NET_FAILS=$(head -c 20 "$NETFAILS_FILE" | tr -d '\r\n '); fi
  [[ $NET_FAILS =~ ^[0-9]{1,6}$ ]] || NET_FAILS=0
}
save_netfails() { put_text "$NETFAILS_FILE" 644 "$NET_FAILS"$'\n' || warn "写不了 $NETFAILS_FILE。"; }

load_hold() {
  HOLD_BY='' HOLD_AT='' HOLD_REASON=''
  [ -e "$HOLD" ] || return 0
  local line
  if [ -r "$HOLD" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
      case $line in
        BY=*) HOLD_BY=${line#BY=} ;;
        AT=*) HOLD_AT=${line#AT=} ;;
        REASON=*) HOLD_REASON=$(one_line "${line#REASON=}") ;;
      esac
    done <"$HOLD"
  fi
  # 内容不对（比如手工 touch 出来的空文件）也照样算暂停。
  [[ $HOLD_BY =~ ^(auto|manual)$ ]] || HOLD_BY=manual
  [[ $HOLD_AT =~ ^[0-9]{1,15}$ ]] || HOLD_AT=''
}

write_hold() {  # write_hold auto|manual 原因
  put_text "$HOLD" 600 "$(printf 'BY=%s\nAT=%s\nREASON=%s' "$1" "$EPOCHSECONDS" "$(one_line "$2")")"$'\n'
}

hold_text() {
  local who=手工
  if [ "$HOLD_BY" = auto ]; then who=自动; fi
  printf '暂停中（%s%s）：%s' "$who" "${HOLD_AT:+，$(fmt_time "$HOLD_AT")}" "${HOLD_REASON:-没有写原因}"
}

# 失败名单：一行一个「版本<TAB>时刻<TAB>代号」。
in_failed() {
  [ -f "$FAILED" ] && awk -F'\t' -v v="$1" '$1 == v { found = 1 } END { exit !found }' "$FAILED"
}
failed_desc() {
  local at code
  IFS=$'\t' read -r _ at code < <(awk -F'\t' -v v="$1" '$1 == v { line = $0 } END { print line }' "$FAILED") || true
  printf '%s，%s' "${code:-?}" "$(fmt_time "${at:-}")"
}
add_failed() {  # add_failed 版本 代号
  local body=''
  if [ -f "$FAILED" ]; then body=$(awk -F'\t' -v v="$1" '$1 != v' "$FAILED") || return 1; fi
  if [ -n "$body" ]; then body+=$'\n'; fi
  body+=$(printf '%s\t%s\t%s' "$1" "$EPOCHSECONDS" "$2")
  put_text "$FAILED" 644 "$body"$'\n' || { warn "写不了 $FAILED。"; return 1; }
}
remove_failed() {
  local body
  body=$(awk -F'\t' -v v="$1" '$1 != v' "$FAILED") || return 1
  if [ -n "$body" ]; then body+=$'\n'; fi
  put_text "$FAILED" 644 "$body"
}
failed_json_to() {  # failed_json_to 变量名：失败名单里的版本，JSON 数组
  local _out='[' _sep='' _v
  if [ -r "$FAILED" ]; then
    while IFS=$'\t' read -r _v _; do
      [[ $_v =~ $VERSION_RE ]] || continue
      _out+="$_sep\"$_v\""
      _sep=', '
    done <"$FAILED"
  fi
  printf -v "$1" '%s]' "$_out"
}

# 最近一次升级尝试：开始时写下版本和时刻，install.sh 结束后补上退出码和结果。
# 只有开始、没有结果的，说明上一次在升级中途断电或者被杀了。
load_attempt() {
  A_VERSION='' A_STARTED='' A_FINISHED='' A_EXIT='' A_RESULT=''
  [ -f "$ATTEMPT_FILE" ] || return 0
  local line
  while IFS= read -r line || [ -n "$line" ]; do
    case $line in
      VERSION=*) A_VERSION=${line#VERSION=} ;;
      STARTED=*) A_STARTED=${line#STARTED=} ;;
      FINISHED=*) A_FINISHED=${line#FINISHED=} ;;
      EXIT=*) A_EXIT=${line#EXIT=} ;;
      RESULT=*) A_RESULT=${line#RESULT=} ;;
    esac
  done <"$ATTEMPT_FILE"
  [[ $A_VERSION =~ $VERSION_RE ]] || A_VERSION=''
  [[ $A_RESULT =~ ^[a-z_]{1,40}$ ]] || A_RESULT=''
}
save_attempt() {
  put_text "$ATTEMPT_FILE" 644 "$(printf 'VERSION=%s\nSTARTED=%s\nFINISHED=%s\nEXIT=%s\nRESULT=%s' \
    "$A_VERSION" "$A_STARTED" "$A_FINISHED" "$A_EXIT" "$A_RESULT")"$'\n' || warn "写不了 $ATTEMPT_FILE。"
}
attempt_begin() {
  A_VERSION=$L_VERSION A_STARTED=$EPOCHSECONDS A_FINISHED='' A_EXIT='' A_RESULT=''
  save_attempt
}
attempt_end() {  # attempt_end 退出码 结果代号
  A_FINISHED=$EPOCHSECONDS A_EXIT=$1 A_RESULT=$2
  save_attempt
}

# ---------------------------------------------------------------------------
# 结果
# ---------------------------------------------------------------------------

problem_of() {  # 这个结果要不要人来看：true / false
  case $1 in
    up_to_date | upgraded | upgraded_staging | no_release | maintenance | db_busy | service_inactive | installing) echo false ;;
    held) if [ "$HOLD_BY" = auto ]; then echo true; else echo false; fi ;;
    network_error) if ((NET_FAILS >= NET_FAIL_ALERT)); then echo true; else echo false; fi ;;
    *) echo true ;;
  esac
}

check_exit() {  # check 的退出码：0 已是最新或会升级；1 不会升级；3 查不了
  case $1 in
    up_to_date | no_release) echo 0 ;;
    config_error | not_installed | auth_failed | network_error | api_error) echo 3 ;;
    *) echo 1 ;;
  esac
}

# 状态文件：时刻一律是 Unix 秒（不依赖时区）；字符串都是这里核对过的版本号、固定的说明，没有接口的原文。
write_status() {  # write_status 代号 true|false 说明
  local held=false hold_by='' hold_at=null hold_reason='' msg cur ltag lver aver ares ast afin aexit failed body
  if [ -e "$HOLD" ]; then
    held=true hold_by=$HOLD_BY
    num_to hold_at "$HOLD_AT"
    json_to hold_reason "$HOLD_REASON"
  fi
  json_to msg "$3"
  json_to cur "$CUR_VERSION"
  json_to ltag "$L_TAG"
  json_to lver "$L_VERSION"
  json_to aver "$A_VERSION"
  json_to ares "$A_RESULT"
  num_to ast "$A_STARTED"
  num_to afin "$A_FINISHED"
  num_to aexit "$A_EXIT"
  failed_json_to failed
  printf -v body '{
  "schema": 1,
  "checked_at": %s,
  "result": "%s",
  "problem": %s,
  "message": "%s",
  "current_version": "%s",
  "latest_tag": "%s",
  "latest_version": "%s",
  "attempt_version": "%s",
  "attempt_started_at": %s,
  "attempt_finished_at": %s,
  "attempt_exit_code": %s,
  "attempt_result": "%s",
  "net_fail_count": %s,
  "held": %s,
  "hold_by": "%s",
  "hold_at": %s,
  "hold_reason": "%s",
  "failed_versions": %s
}
' "$EPOCHSECONDS" "$1" "$2" "$msg" "$cur" "$ltag" "$lver" "$aver" "$ast" "$afin" "$aexit" "$ares" "$NET_FAILS" \
    "$held" "$hold_by" "$hold_at" "$hold_reason" "$failed"
  put_text "$STATUS" 644 "$body"
}

# finish 代号 说明：run 写状态文件后退出（要人看的退出码 1）；check 打印后退出。
finish() {
  local code=$1 msg=$2 problem rc
  if [ "$MODE" = run ]; then
    FINISHED=1
    if [ -n "$PKG_DIR" ] && [ "$PKG_KEEP" = 0 ]; then
      rm -rf -- "$PKG_DIR"
      PKG_DIR=''
    fi
    load_hold
    problem=$(problem_of "$code")
    write_status "$code" "$problem" "$msg" || warn "写不了 $STATUS。"
    if [ "$problem" = true ]; then
      printf '错误：%s（%s）\n' "$(scrub "$msg")" "$code" >&2
      rc=1
    else
      say "$msg（$code）"
      rc=0
    fi
    exit "$rc"
  fi
  rc=$(check_exit "$code")
  if [ "$rc" = 0 ]; then say "$msg（$code）"; else printf '不会升级：%s（%s）\n' "$(scrub "$msg")" "$code"; fi
  exit "$rc"
}

on_exit() {
  local rc=$?
  set +e
  if [ "$MODE" = run ] && [ "$LOCKED" = 1 ] && [ "$FINISHED" = 0 ]; then
    FINISHED=1
    load_hold
    write_status internal_error true "更新程序中途出错退出（退出码 $rc）：看 journalctl -u arris-update" || true
    printf '错误：更新程序中途出错退出（退出码 %s）。\n' "$rc" >&2
  fi
  if [ -n "$WORK" ]; then rm -rf -- "$WORK"; fi
  exit "$rc"
}

on_signal() {
  # install.sh 在跑（或者刚跑完、还没记下结果）：不打断，等它做完、记好再退出。install.sh 自己也会收到信号，它会回滚。
  if [ "$PHASE" = install ] || [ "$PHASE" = after ]; then
    GOT_SIGNAL=$1
    warn "收到 $1：等 install.sh 结束、记下结果再退出。"
    return 0
  fi
  if [ "$MODE" = run ] && [ "$LOCKED" = 1 ] && [ "$FINISHED" = 0 ]; then
    finish interrupted "被 $1 打断（还没开始升级），什么都没改"
  fi
  exit 1
}

# ---------------------------------------------------------------------------
# 前提
# ---------------------------------------------------------------------------

require_root() { [ "$(id -u)" = 0 ] || die "要用 root 运行：sudo $CMD …"; }

read_config() {
  [ -e "$CONF" ] || finish config_error "没有 $CONF：照 deploy/vm/update.env.example 写一份（权限 600）"
  if [ -L "$CONF" ] || [ ! -f "$CONF" ]; then finish config_error "$CONF 不是普通文件"; fi
  local om
  om=$(owner_mode "$CONF") || finish config_error "读不了 $CONF 的属主和权限"
  if [ "${om%% *}" != 0 ] || ! [[ ${om#* } =~ ^[46]00$ ]]; then
    finish config_error "$CONF 要归 root、权限 600（现在属主 ${om%% *}、权限 ${om#* }）：sudo chown root:root $CONF && sudo chmod 600 $CONF"
  fi
  [ -r "$CONF" ] || finish config_error "读不了 $CONF"
  local line key n=0 seen=' '
  while IFS= read -r line || [ -n "$line" ]; do
    n=$((n + 1))
    line=${line%$'\r'}
    case $line in '' | '#'*) continue ;; esac
    key=${line%%=*}
    # 不认识的行不回显内容：可能是写错了位置的令牌。
    if [ "$key" = "$line" ]; then finish config_error "$CONF 第 $n 行看不懂（应该是「名字=值」）"; fi
    case $key in
      REPO | TOKEN | PROXY | API_URL) ;;
      *) finish config_error "$CONF 第 $n 行看不懂（只认 REPO、TOKEN、PROXY、API_URL）" ;;
    esac
    case $seen in *" $key "*) finish config_error "$CONF 里 $key 写了两次" ;; esac
    seen+="$key "
    case $key in
      REPO) CFG_REPO=${line#*=} ;;
      TOKEN) CFG_TOKEN=${line#*=} ;;
      PROXY) CFG_PROXY=${line#*=} ;;
      API_URL) CFG_API=${line#*=} ;;
    esac
  done <"$CONF"

  if ! [[ $CFG_REPO =~ ^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$ ]] || [[ ${CFG_REPO#*/} =~ ^\.{1,2}$ ]]; then
    finish config_error "$CONF 里的 REPO 应该是「所有者/仓库名」"
  fi
  # 一律带令牌：不带令牌的接口配额按出口 IP 算，可能被同一出口的别人用完；私有仓库不带也看不到。
  [ -n "$CFG_TOKEN" ] || finish config_error "$CONF 里没有 TOKEN：自动更新的每一次请求都要带令牌"
  [[ $CFG_TOKEN =~ ^github_pat_[A-Za-z0-9_]{30,250}$ ]] ||
    finish config_error "$CONF 里的 TOKEN 格式不对：应该是 github_pat_ 开头的细粒度令牌，前后不能有空格、引号"
  if [ -n "$CFG_PROXY" ]; then
    # 重复次数不超过 255：有的正则库（Git Bash 的）上限就是 255。
    local proxy_re='^(http|https|socks5|socks5h)://[^[:space:]"\\]{1,250}$'
    [[ $CFG_PROXY =~ $proxy_re ]] ||
      finish config_error "$CONF 里的 PROXY 格式不对：应该是 http://地址:端口（或 https://、socks5://、socks5h://）"
  fi
  if [ -z "$CFG_API" ]; then CFG_API=$DEFAULT_API; fi
  [[ $CFG_API =~ ^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~-]+)*$ ]] ||
    finish config_error "$CONF 里的 API_URL 必须是 https:// 开头、不带用户名密码、末尾不带 / 的地址"
  API_BASE=$CFG_API
}

need_tools() {
  local c
  for c in curl perl tar gzip sha256sum flock df find awk mktemp systemctl; do
    command -v "$c" >/dev/null || finish config_error "缺少命令 $c"
  done
  perl -MJSON::PP -e 1 2>/dev/null || finish config_error "perl 没有 JSON::PP：sudo apt install -y perl"
}

read_current() {
  [ -f "$CURRENT/VERSION" ] || finish not_installed "平台还没有装（没有 $CURRENT/VERSION）"
  CUR_VERSION=$(head -n1 "$CURRENT/VERSION" | tr -d '\r\n ')
  if ! [[ $CUR_VERSION =~ $VERSION_RE ]]; then
    CUR_VERSION=''
    finish not_installed "$CURRENT/VERSION 的内容不对"
  fi
  CUR12=''
  if [[ $CUR_VERSION =~ (^|-)[0-9]{8}-([0-9a-f]{12})$ ]]; then CUR12=${BASH_REMATCH[2]}; fi
}

current_version_now() {
  local v=''
  if [ -f "$CURRENT/VERSION" ]; then v=$(head -n1 "$CURRENT/VERSION" | tr -d '\r\n '); fi
  if [[ $v =~ $VERSION_RE ]]; then printf '%s' "$v"; fi
}

# 数据库锁（install.sh、每日备份、arris-cli 共用）这会儿空着吗。只试一下、马上放开：install.sh 拿不到锁时退出码也是 1，
# 和"已回滚"分不开，不先看一眼就会把好好的版本记进失败名单。
db_lock_busy() {
  [ -e "$DB_LOCK" ] || return 1
  exec 7<"$DB_LOCK" || return 0
  if flock -n -x 7; then
    flock -u 7
    exec 7<&-
    return 1
  fi
  exec 7<&-
  return 0
}

pre_install_checks() {
  if [ -e "$GATE" ]; then finish maintenance "维护门禁 $GATE 在（数据库恢复没做完）：不升级"; fi
  if ! systemctl is-active -q arris; then
    finish service_inactive "平台服务没有在运行：不自动升级（升级会把它启动起来）"
  fi
  if db_lock_busy; then finish db_busy "数据库锁被占着（每日备份、arris-cli 或者手工安装、恢复）：下次再试"; fi
}

make_work() {
  WORK=$(mktemp -d "$RUN_DIR/arris-update.XXXXXX") || die "建不了临时目录。"
  # 令牌只写进这个 root 私有的文件，curl 用 -K 读，不上命令行。
  {
    printf 'header = "Authorization: Bearer %s"\n' "$CFG_TOKEN"
    if [ -n "$CFG_PROXY" ]; then printf 'proxy = "%s"\n' "$CFG_PROXY"; fi
  } >"$WORK/curl.conf" || die "写不了临时文件。"
}

# ---------------------------------------------------------------------------
# 接口
# ---------------------------------------------------------------------------

# http_get 地址 输出文件 最多字节 超时秒 [curl 的其它参数…]：设置 HTTP_CODE、CURL_RC、CURL_ERR（只给日志用，去掉了凭据）。
# -q 必须在最前：不读任何 .curlrc。只走 HTTPS，跳转也只跟到 HTTPS。
# 跟随跳转下载资产时，curl 不会把 -K 里的 Authorization 发给跳转后的别的主机（不用 --location-trusted）。
http_get() {
  local url=$1 out=$2 max=$3 tmo=$4
  shift 4
  CURL_RC=0 HTTP_CODE=000 CURL_ERR=''
  rm -f -- "$out"
  HTTP_CODE=$(curl -q -sS -K "$WORK/curl.conf" --proto =https --proto-redir =https \
    --connect-timeout "$CONNECT_TIMEOUT" --max-time "$tmo" --max-filesize "$max" \
    -A arris-update -H 'X-GitHub-Api-Version: 2022-11-28' "$@" \
    -o "$out" -w '%{http_code}' "$url" 2>"$WORK/curl.err") || CURL_RC=$?
  [[ $HTTP_CODE =~ ^[0-9]{3}$ ]] || HTTP_CODE=000
  if [ "$CURL_RC" != 0 ]; then
    CURL_ERR=$(head -c 300 "$WORK/curl.err" | tr '\n' ' ' | tr -d '\000-\037' | sed -E 's#(://)[^/@[:space:]]*@#\1***@#g')
    CURL_ERR=$(scrub "$CURL_ERR")
  fi
}

net_ok() {
  if [ "$MODE" = run ] && [ "$NET_FAILS" != 0 ]; then
    NET_FAILS=0
    save_netfails
  fi
}

net_fail() {
  if [ -n "$CURL_ERR" ]; then info "curl：$CURL_ERR"; fi
  if [ "$MODE" = run ]; then
    NET_FAILS=$((NET_FAILS + 1))
    save_netfails
    finish network_error "$1（连续第 $NET_FAILS 次，$NET_FAIL_ALERT 次起算问题）"
  fi
  finish network_error "$1"
}

# api_outcome 在做什么：连不上、限流、5xx 记一次不通；401、403 是令牌的问题。别的状态码由调用方处理。
api_outcome() {
  if [ "$CURL_RC" = 63 ]; then
    net_ok
    finish api_error "$1：回答超过上限"
  fi
  if [ "$CURL_RC" != 0 ]; then net_fail "$1：连不上 GitHub（curl 退出码 $CURL_RC）"; fi
  case $HTTP_CODE in
    429 | 5??) net_fail "$1：GitHub 暂时不可用（HTTP $HTTP_CODE）" ;;
  esac
  net_ok
  case $HTTP_CODE in
    401 | 403) finish auth_failed "$1：GitHub 拒绝了令牌（HTTP $HTTP_CODE）：令牌不对、过期，或者没给这个仓库 Contents 只读" ;;
  esac
}

parse_release() {
  local out line
  out=$(perl -e "$PERL_JSON" release <"$1") || return 1
  R_DRAFT='?' R_PRE='?' R_TAG=''
  R_ASSETS=()
  while IFS= read -r line; do
    case $line in
      'draft|'*) R_DRAFT=${line#*|} ;;
      'prerelease|'*) R_PRE=${line#*|} ;;
      'tag|'*) R_TAG=${line#*|} ;;
      'asset|'*) R_ASSETS+=("${line#asset|}") ;;
    esac
  done <<<"$out"
}

parse_compare() {
  local out line
  out=$(perl -e "$PERL_JSON" compare <"$1") || return 1
  C_STATUS='' C_AHEAD='' C_BEHIND=''
  while IFS= read -r line; do
    case $line in
      'status|'*) C_STATUS=${line#*|} ;;
      'ahead_by|'*) C_AHEAD=${line#*|} ;;
      'behind_by|'*) C_BEHIND=${line#*|} ;;
    esac
  done <<<"$out"
}

fetch_latest() {
  http_get "$API_BASE/repos/$CFG_REPO/releases/latest" "$WORK/release.json" "$API_MAX_BYTES" "$API_TIMEOUT" \
    -H 'Accept: application/vnd.github+json'
  api_outcome "查最新发布"
  case $HTTP_CODE in
    200) return 0 ;;
    404) ;;
    *) finish api_error "查最新发布：GitHub 回答 HTTP $HTTP_CODE" ;;
  esac
  # 私有仓库看不到时也是 404：再看一眼仓库本身，分清"还没有发布"和"令牌看不到仓库"。
  http_get "$API_BASE/repos/$CFG_REPO" "$WORK/repo.json" "$API_MAX_BYTES" "$API_TIMEOUT" -H 'Accept: application/vnd.github+json'
  api_outcome "查仓库"
  case $HTTP_CODE in
    200) finish no_release "$CFG_REPO 还没有正式发布" ;;
    404) finish auth_failed "令牌看不到 $CFG_REPO：仓库名不对，或者令牌没有这个仓库的权限" ;;
    *) finish api_error "查仓库：GitHub 回答 HTTP $HTTP_CODE" ;;
  esac
}

asset_ok() {  # asset_ok 名字 id 大小 状态 digest 最小 最大：不对时输出原因
  if ! [[ $2 =~ ^[1-9][0-9]{0,14}$ ]]; then printf '%s 的 id 不对' "$1"; return 1; fi
  if [ "$4" != uploaded ]; then printf '%s 还没传完' "$1"; return 1; fi
  if ! [[ $5 =~ ^sha256:[0-9a-f]{64}$ ]]; then printf '%s 没有 GitHub 算的 digest' "$1"; return 1; fi
  if ! [[ $3 =~ ^[0-9]{1,12}$ ]] || (($3 < $6 || $3 > $7)); then printf '%s 的大小 %s 字节不在 %s–%s 之间' "$1" "$3" "$6" "$7"; return 1; fi
}

validate_release() {
  parse_release "$WORK/release.json" || finish api_error "最新发布的回答不是预期的 JSON"
  case $R_DRAFT in
    0) ;;
    1) finish release_invalid "最新发布是草稿，不装" ;;
    *) finish api_error "最新发布的回答里 draft 不对" ;;
  esac
  case $R_PRE in
    0) ;;
    1) finish release_invalid "最新发布是预发布，不装" ;;
    *) finish api_error "最新发布的回答里 prerelease 不对" ;;
  esac
  [[ $R_TAG =~ $TAG_RE ]] || finish release_invalid "最新发布的标签不是 v 开头的规整名字"
  L_TAG=$R_TAG

  local a id name size state digest ntar=0 nsum=0 why
  for a in "${R_ASSETS[@]}"; do
    IFS='|' read -r id name size state digest <<<"$a"
    case $name in
      arris-*-linux-amd64.tar.gz)
        ntar=$((ntar + 1))
        T_ID=$id T_NAME=$name T_SIZE=$size T_STATE=$state T_DIGEST=$digest
        ;;
      arris-*-linux-amd64.tar.gz.sha256)
        nsum=$((nsum + 1))
        S_ID=$id S_NAME=$name S_SIZE=$size S_STATE=$state S_DIGEST=$digest
        ;;
    esac
  done
  ((ntar == 1)) || finish release_invalid "$L_TAG 的资产里 arris-…-linux-amd64.tar.gz 应该恰好一个，实际 $ntar 个"
  ((nsum == 1)) || finish release_invalid "$L_TAG 的资产里 .sha256 应该恰好一个，实际 $nsum 个"
  [ "$S_NAME" = "$T_NAME.sha256" ] || finish release_invalid "$L_TAG 的校验值文件和包的名字对不上"
  local rest=${T_NAME#"arris-$L_TAG-"} mid
  [ "$rest" != "$T_NAME" ] || finish release_invalid "$L_TAG 的包名不是 arris-$L_TAG- 开头（出包时没带上标签？）"
  mid=${rest%-linux-amd64.tar.gz}
  [[ $mid =~ ^([0-9]{8})-([0-9a-f]{12})$ ]] || finish release_invalid "$L_TAG 的包名里日期、提交号的格式不对"
  L12=${BASH_REMATCH[2]}
  [[ "$L_TAG-$mid" =~ $VERSION_RE ]] || finish release_invalid "$L_TAG 的版本号太长"
  L_VERSION="$L_TAG-$mid"
  why=$(asset_ok 包 "$T_ID" "$T_SIZE" "$T_STATE" "$T_DIGEST" "$PKG_MIN_BYTES" "$PKG_MAX_BYTES") ||
    finish release_invalid "$L_VERSION：$why"
  why=$(asset_ok 校验值文件 "$S_ID" "$S_SIZE" "$S_STATE" "$S_DIGEST" "$SUM_MIN_BYTES" "$SUM_MAX_BYTES") ||
    finish release_invalid "$L_VERSION：$why"
}

# 标签现在指向的提交，要和包名里的提交号一致：之后比较的是这个完整的提交号。
resolve_tag() {
  local sha
  http_get "$API_BASE/repos/$CFG_REPO/commits/tags/$L_TAG" "$WORK/tag.sha" 1024 "$API_TIMEOUT" \
    -H 'Accept: application/vnd.github.sha'
  api_outcome "查标签 $L_TAG 的提交"
  [ "$HTTP_CODE" = 200 ] || finish release_invalid "查不到标签 $L_TAG 指向的提交（HTTP $HTTP_CODE）"
  sha=$(head -c 100 "$WORK/tag.sha" | tr -d '\r\n ')
  [[ $sha =~ ^[0-9a-f]{40}$ ]] || finish api_error "标签 $L_TAG 的提交号格式不对"
  [ "${sha:0:12}" = "$L12" ] || finish release_invalid "标签 $L_TAG 指向 ${sha:0:12}，包却是 $L12 出的"
  L_SHA=$sha
}

# 只往前走：GitHub 的 compare「现在的提交...新的提交」要是 ahead。往回（behind）任何时候都不装。
check_forward() {
  local why='' code=unknown_base
  if [ -z "$CUR12" ]; then
    why="现在的版本 $CUR_VERSION 里没有提交号"
  else
    http_get "$API_BASE/repos/$CFG_REPO/compare/$CUR12...$L_SHA?per_page=1" "$WORK/compare.json" "$API_MAX_BYTES" \
      "$API_TIMEOUT" -H 'Accept: application/vnd.github+json'
    api_outcome "比较提交"
    case $HTTP_CODE in
      200)
        parse_compare "$WORK/compare.json" || finish api_error "比较提交：回答不是预期的 JSON"
        case $C_STATUS in
          ahead)
            info "提交：$CUR12 → $L12，往前 $C_AHEAD 个"
            return 0
            ;;
          identical) finish up_to_date "已是最新：$L_VERSION 和现在的 $CUR_VERSION 是同一个提交" ;;
          behind) finish not_ahead "$L_VERSION 比现在的 $CUR_VERSION 旧（落后 $C_BEHIND 个提交）：自动更新只往前走" ;;
          diverged)
            why="$L_VERSION 和现在的 $CUR_VERSION 分叉了（各有 $C_AHEAD、$C_BEHIND 个提交）"
            code=not_ahead
            ;;
          *) finish api_error "比较提交：回答里的 status 不认识" ;;
        esac
        ;;
      404 | 422) why="现在的提交 $CUR12 在 GitHub 上找不到（没推上去？）" ;;
      *) finish api_error "比较提交：GitHub 回答 HTTP $HTTP_CODE" ;;
    esac
  fi
  if [ "$ALLOW_UNKNOWN_BASE" = 1 ]; then
    warn "$why：--allow-unknown-base 放行这一次。"
    return 0
  fi
  finish "$code" "$why，不装；确认要装：sudo $CMD run --allow-unknown-base"
}

# 到决定装不装为止（run 和 check 共用）。要装时正常返回，别的情况都由 finish 结束。
evaluate() {
  info "现在：$CUR_VERSION${CUR12:+（提交 $CUR12）}"
  fetch_latest
  validate_release
  info "最新发布：$L_TAG（$L_VERSION，包 $(human_size "$T_SIZE")）"
  if [ "$L_VERSION" = "$CUR_VERSION" ]; then finish up_to_date "已是最新：$CUR_VERSION"; fi
  if [ -n "$CUR12" ] && [ "$L12" = "$CUR12" ]; then
    finish up_to_date "已是最新：$L_VERSION 和现在的 $CUR_VERSION 是同一个提交"
  fi
  if in_failed "$L_VERSION"; then
    finish failed_before "$L_VERSION 上次没有升级成功（$(failed_desc "$L_VERSION")），不再自动试；查明后：sudo $CMD retry $L_VERSION"
  fi
  resolve_tag
  check_forward
}

# ---------------------------------------------------------------------------
# 下载、核对、解开
# ---------------------------------------------------------------------------

# 包本身有问题（校验值对不上、内容不对）：记进失败名单，免得每 5 分钟重新下载一次。
bad_package() {  # bad_package 代号 说明
  add_failed "$L_VERSION" "$1" || true
  finish "$1" "$2；$L_VERSION 记进了失败名单，查明后：sudo $CMD retry $L_VERSION"
}

check_space() {
  local avail need
  avail=$(df -Pk -- "$DOWNLOADS" 2>/dev/null | awk 'NR == 2 { print $4 }') || true
  [[ $avail =~ ^[0-9]+$ ]] || finish no_space "读不出 $DOWNLOADS 所在磁盘的剩余空间"
  need=$((T_SIZE * 3 / 1024 + 65536))
  ((avail >= need)) || finish no_space "$DOWNLOADS 所在的磁盘只剩 $((avail / 1024)) MB，至少要 $((need / 1024)) MB"
}

fetch_asset() {  # fetch_asset id 输出文件 大小 名字
  http_get "$API_BASE/repos/$CFG_REPO/releases/assets/$1" "$2" "$3" "$DOWNLOAD_TIMEOUT" \
    -H 'Accept: application/octet-stream' -L --max-redirs 5
  if [ "$CURL_RC" = 63 ]; then bad_package package_invalid "下载的 $4 比发布里写的 $3 字节大"; fi
  api_outcome "下载 $4"
  case $HTTP_CODE in
    200) ;;
    404) finish release_invalid "资产 $4 不见了（HTTP 404）" ;;
    *) finish api_error "下载 $4：GitHub 回答 HTTP $HTTP_CODE" ;;
  esac
  local got
  got=$(wc -c <"$2" | tr -d ' ')
  [ "$got" = "$3" ] || bad_package package_invalid "下载的 $4 有 $got 字节，发布里写的是 $3"
}

sha256_of() {
  local h
  h=$(sha256sum <"$1") || return 1
  printf '%s' "${h%% *}"
}

extract_and_check() {
  local tarf=$1 top="arris-$L_VERSION" names types n t nn=0 nt=0 v
  names=$(tar -tzf "$tarf" 2>/dev/null) || bad_package package_invalid "列不出 $T_NAME 里的文件"
  types=$(tar -tvzf "$tarf" 2>/dev/null) || bad_package package_invalid "列不出 $T_NAME 里的文件"
  while IFS= read -r n; do
    [ -n "$n" ] || continue
    nn=$((nn + 1))
    n=${n%/}
    if [ "$n" != "$top" ] && [[ $n != "$top"/* ]]; then bad_package package_invalid "包里有 $top/ 以外的东西"; fi
    [[ $n =~ ^[A-Za-z0-9._/+@-]+$ ]] || bad_package package_invalid "包里有名字不规整的文件"
    case "/$n/" in */../* | */./* | *//*) bad_package package_invalid "包里有带 .. 或空段的路径" ;; esac
  done <<<"$names"
  while IFS= read -r t; do
    [ -n "$t" ] || continue
    nt=$((nt + 1))
    case ${t:0:1} in
      - | d) ;;
      *) bad_package package_invalid "包里有普通文件和目录以外的东西（链接、设备……）" ;;
    esac
  done <<<"$types"
  ((nn > 0 && nn == nt)) || bad_package package_invalid "包里的文件清单不对"
  tar -xzf "$tarf" -C "$PKG_DIR" --no-same-owner || bad_package package_invalid "解开 $T_NAME 失败"
  PKG=$PKG_DIR/$top
  if [ -L "$PKG" ] || [ ! -d "$PKG" ]; then bad_package package_invalid "解开后没有 $top/"; fi
  if [ -L "$PKG/VERSION" ] || [ ! -f "$PKG/VERSION" ]; then bad_package package_invalid "包里没有 VERSION"; fi
  v=$(head -n1 "$PKG/VERSION" | tr -d '\r\n ')
  [ "$v" = "$L_VERSION" ] || bad_package package_invalid "包里的 VERSION 和发布的版本对不上"
  if [ -L "$PKG/deploy/install.sh" ] || [ ! -f "$PKG/deploy/install.sh" ]; then
    bad_package package_invalid "包里没有 deploy/install.sh"
  fi
}

download_and_verify() {
  check_space
  PKG_DIR=$(mktemp -d "$DOWNLOADS/arris-pkg.XXXXXX") || finish no_space "在 $DOWNLOADS 里建不了目录"
  local tarf=$PKG_DIR/$T_NAME sumf=$PKG_DIR/$S_NAME actual sum_hex line
  say "下载 $T_NAME（$(human_size "$T_SIZE")）到 $PKG_DIR"
  fetch_asset "$T_ID" "$tarf" "$T_SIZE" "$T_NAME"
  fetch_asset "$S_ID" "$sumf" "$S_SIZE" "$S_NAME"

  actual=$(sha256_of "$sumf") || finish internal_error "算不出 $S_NAME 的 SHA-256"
  [ "$actual" = "${S_DIGEST#sha256:}" ] || bad_package checksum_mismatch "$S_NAME 和 GitHub 给它的 digest 对不上"
  line=$(cat -- "$sumf")
  if [ "$(wc -l <"$sumf" | tr -d ' ')" != 1 ] || ! [[ $line =~ ^([0-9a-f]{64})\ \ (.+)$ ]] || [ "${BASH_REMATCH[2]}" != "$T_NAME" ]; then
    bad_package checksum_mismatch "$S_NAME 的内容不是「64 位校验值、两个空格、$T_NAME」"
  fi
  sum_hex=${BASH_REMATCH[1]}

  actual=$(sha256_of "$tarf") || finish internal_error "算不出 $T_NAME 的 SHA-256"
  info "SHA-256 $actual"
  [ "$actual" = "${T_DIGEST#sha256:}" ] || bad_package checksum_mismatch "$T_NAME 的 SHA-256 和 GitHub 的 digest 对不上"
  [ "$actual" = "$sum_hex" ] || bad_package checksum_mismatch "$T_NAME 的 SHA-256 和 $S_NAME 里的对不上"
  info "和 GitHub 的 digest、$S_NAME 都对得上"

  extract_and_check "$tarf"
  info "已解开：$PKG"
}

prune_downloads() {
  local d
  find "$DOWNLOADS" -mindepth 1 -maxdepth 1 -type d -name 'arris-pkg.*' -printf '%T@ %p\n' 2>/dev/null |
    sort -rn | tail -n +$((KEEP_DOWNLOADS + 1)) | cut -d' ' -f2- |
    while IFS= read -r d; do rm -rf -- "$d"; done || warn "清理 $DOWNLOADS 时出错。"
}

# ---------------------------------------------------------------------------
# 升级
# ---------------------------------------------------------------------------

# 升级没做完、状态不明（服务可能停着）：记进失败名单、自动暂停，之后什么都不自动做。
stuck() {  # stuck 退出码 说明
  add_failed "$L_VERSION" upgrade_stuck || true
  attempt_end "$1" upgrade_stuck
  CUR_VERSION=$(current_version_now)
  if [ ! -e "$HOLD" ]; then
    write_hold auto "升级到 $L_VERSION 没有完成（install.sh 退出码 $1），等人处理" || warn "写不了 $HOLD。"
  fi
  prune_downloads
  finish upgrade_stuck "$2；已自动暂停，处理好后：sudo $CMD unhold"
}

run_install() {
  local rc=0 now_ver result msg
  PHASE=install
  PKG_KEEP=1
  attempt_begin
  write_status installing false "正在升级到 $L_VERSION" || warn "写不了 $STATUS。"
  say "升级 $CUR_VERSION → $L_VERSION：bash $PKG/deploy/install.sh upgrade"
  # 干净的环境：令牌、代理不会传给 install.sh 和它启动的程序；ACME_STAGING 之类沿用 install.conf 里上次的。
  env -i PATH="$PATH" LC_ALL=C.UTF-8 bash "$PKG/deploy/install.sh" upgrade </dev/null || rc=$?
  PHASE=after
  say "install.sh 退出码 $rc"
  if [ -n "$GOT_SIGNAL" ]; then warn "升级过程中收到过 $GOT_SIGNAL。"; fi
  now_ver=$(current_version_now)
  case $rc in
    0 | 3 | 4)
      if [ "$now_ver" != "$L_VERSION" ]; then
        stuck "$rc" "install.sh 退出码 $rc，可是现在的版本是 ${now_ver:-读不出}，不是 $L_VERSION"
      fi
      case $rc in
        0) result=upgraded msg="已升级：$CUR_VERSION → $L_VERSION" ;;
        4) result=upgraded_staging msg="已升级：$CUR_VERSION → $L_VERSION（测试证书）" ;;
        3) result=upgraded_unverified msg="已换成 $L_VERSION，但公网 HTTPS 没验收通过：查明后 sudo bash /opt/arris/current/deploy/install.sh verify" ;;
      esac
      attempt_end "$rc" "$result"
      prune_downloads
      CUR_VERSION=$now_ver
      finish "$result" "$msg"
      ;;
    1)
      if [ -n "$now_ver" ] && [ "$now_ver" = "$CUR_VERSION" ]; then
        add_failed "$L_VERSION" rolled_back || true
        attempt_end 1 rolled_back
        prune_downloads
        finish rolled_back "$L_VERSION 没装上，install.sh 已回到 $CUR_VERSION；不再自动试它，查明后：sudo $CMD retry $L_VERSION"
      fi
      stuck 1 "install.sh 退出码 1，可是现在的版本是 ${now_ver:-读不出}，不是原来的 $CUR_VERSION"
      ;;
    *) stuck "$rc" "install.sh 退出码 $rc：服务可能停着，照日志里 install.sh 最后给的命令处理" ;;
  esac
}

# 上一次升级开始后没有记下结果：当成没做完的升级处理。
unfinished_attempt() {
  warn "上一次升级（$A_VERSION，$(fmt_time "$A_STARTED") 开始）没有记下结果：断电或者被杀？"
  add_failed "$A_VERSION" interrupted || true
  A_FINISHED=$EPOCHSECONDS A_RESULT=interrupted
  save_attempt
  if [ ! -e "$HOLD" ]; then
    write_hold auto "上一次升级 $A_VERSION 没有记下结果（断电、被杀？）：先确认平台的状态" || warn "写不了 $HOLD。"
  fi
}

# ---------------------------------------------------------------------------
# 子命令
# ---------------------------------------------------------------------------

cmd_run() {
  MODE=run
  require_root
  ensure_dir "$STATE_DIR" 755
  ensure_dir "$DOWNLOADS" 700
  [ -d "$RUN_DIR" ] || die "没有 $RUN_DIR。"
  if [ ! -e "$LOCK" ]; then (umask 077 && : >>"$LOCK") || die "建不了锁文件 $LOCK。"; fi
  exec 8<"$LOCK"
  flock -n 8 || die "另一个 arris-update 正在运行。"
  LOCKED=1
  trap on_exit EXIT
  trap 'on_signal HUP' HUP
  trap 'on_signal INT' INT
  trap 'on_signal TERM' TERM
  # 上一次被 kill -9 时留下的临时目录（里面有令牌）。
  find "$RUN_DIR" -mindepth 1 -maxdepth 1 -type d -name 'arris-update.??????' -exec rm -rf -- {} + 2>/dev/null || true

  load_netfails
  load_attempt
  if [ -n "$A_VERSION" ] && [ -z "$A_RESULT" ]; then unfinished_attempt; fi
  read_config
  if [ -e "$HOLD" ]; then
    load_hold
    finish held "$(hold_text)；恢复：sudo $CMD unhold"
  fi
  if [ -e "$GATE" ]; then finish maintenance "维护门禁 $GATE 在（数据库恢复没做完）：不升级"; fi
  read_current
  need_tools
  make_work
  evaluate
  pre_install_checks
  download_and_verify
  pre_install_checks
  run_install
}

cmd_check() {
  MODE=check
  require_root
  trap on_exit EXIT
  read_config
  need_tools
  if [ -e "$HOLD" ]; then
    load_hold
    info "$(hold_text)"
  else
    info "暂停：否"
  fi
  if [ -e "$GATE" ]; then info "维护门禁：在（run 不会升级）"; fi
  if ! systemctl is-active -q arris; then info "平台服务：没有在运行（run 不会升级）"; fi
  load_netfails
  if [ "$NET_FAILS" != 0 ]; then info "之前连续 $NET_FAILS 次没连上 GitHub"; fi
  read_current
  make_work
  evaluate
  say "会升级：$CUR_VERSION → $L_VERSION"
  if [ -e "$HOLD" ]; then info "现在暂停着：unhold 之后才会升级。"; fi
  exit 0
}

cmd_status() {
  if [ ! -f "$STATUS" ]; then
    printf '还没有结果（没有 %s）：定时器还没有运行过。\n' "$STATUS"
    exit 1
  fi
  cat -- "$STATUS"
  local t
  t=$(sed -n 's/^  "checked_at": \([0-9]*\),$/\1/p' "$STATUS")
  if [ -n "$t" ]; then printf '上次检查：%s\n' "$(fmt_time "$t")"; fi
}

cmd_hold() {
  require_root
  [ -d "$ETC" ] || die "没有 $ETC：平台还没有装。"
  local reason
  reason=$(one_line "${1:-}")
  if [ -z "$reason" ]; then reason=手工暂停; fi
  if [ -e "$HOLD" ]; then
    load_hold
    info "原来：$(hold_text)"
  fi
  write_hold manual "$reason" || die "写不了 $HOLD。"
  say "已暂停自动更新：$reason。恢复：sudo $CMD unhold"
}

cmd_unhold() {
  require_root
  if [ ! -e "$HOLD" ]; then
    say "没有暂停。"
    exit 0
  fi
  load_hold
  rm -f -- "$HOLD" || die "删不掉 $HOLD。"
  say "已恢复自动更新（原来：$(hold_text)）。"
  if [ -s "$FAILED" ]; then
    info "失败名单：$(awk -F'\t' '{ printf "%s%s", sep, $1; sep = "、" }' "$FAILED")（要再试：sudo $CMD retry 版本）"
  fi
}

cmd_retry() {
  require_root
  [[ $1 =~ $VERSION_RE ]] || die "版本号的格式不对。"
  [ -d "$RUN_DIR" ] || die "没有 $RUN_DIR。"
  if [ ! -e "$LOCK" ]; then (umask 077 && : >>"$LOCK") || die "建不了锁文件 $LOCK。"; fi
  exec 8<"$LOCK"
  flock -n 8 || die "自动更新正在运行：等它结束再 retry。"
  in_failed "$1" || die "$1 不在失败名单里。"
  remove_failed "$1" || die "改不了 $FAILED。"
  say "已从失败名单里拿掉 $1：下一次定时运行时照常试。"
  if [ -e "$HOLD" ]; then info "现在暂停着：还要 sudo $CMD unhold。"; fi
}

main() {
  local cmd=${1:-run} a
  if [ $# -gt 0 ]; then shift; fi
  case $cmd in
    run | check)
      for a in "$@"; do
        case $a in
          --allow-unknown-base) ALLOW_UNKNOWN_BASE=1 ;;
          *) usage ;;
        esac
      done
      if [ "$cmd" = run ]; then cmd_run; else cmd_check; fi
      ;;
    status) [ $# -eq 0 ] || usage; cmd_status ;;
    hold) cmd_hold "$*" ;;
    unhold) [ $# -eq 0 ] || usage; cmd_unhold ;;
    retry) [ $# -eq 1 ] || usage; cmd_retry "$1" ;;
    -h | --help | help) usage 0 ;;
    *) usage ;;
  esac
}

# 整个脚本先读完再执行：升级会换掉 /opt/arris/current，这里不能读到一半换文件。
main "$@"; exit $?
