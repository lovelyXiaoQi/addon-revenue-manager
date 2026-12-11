#!/usr/bin/env bash
# 自动更新（deploy/vm/arris-update.sh）的自测：不联网、不要 root、不要 Docker。Windows 的 Git Bash 和 Linux 上都能跑。
#
#   bash deploy/test/update-test.sh        全部用例
#   bash deploy/test/update-test.sh -k     有失败时留下临时目录
#
# 更新程序用 --test-root 把系统路径都换到临时目录里；PATH 最前面放这几个假的程序：
#   curl       不联网，按 scenario/routes 回答（状态码、正文文件、curl 退出码；同一个地址以后写的为准）。每一次都检查：
#              令牌在 -K 的文件里、不在命令行和环境变量里；发给接口地址的请求都带着令牌；第一个参数是 -q；
#              没有 --location-trusted。不对的记进 violations，每次运行之后检查
#   flock      scenario/busy-<锁文件名> 在时拿不到锁
#   stat       只回答 -c '%u %a'：属主一律 0，文件 600、目录 755；<路径>.fakestat 里写的优先（测属主、权限不对）
#   id         -u 回答 0
#   systemctl  is-active：scenario/arris-inactive 在时回答没在运行
# 发布包是现做的：包里的假 install.sh 按预设的退出码返回、按预设改 opt/arris/current/VERSION，并记下自己的环境变量。
# 每次运行之后扫一遍输出、状态文件、名单、请求记录、install.sh 的环境：不能有令牌（和代理的密码）。
set -euo pipefail
export LC_ALL=C.UTF-8

KEEP=0
case ${1:-} in
  '') ;;
  -k) KEEP=1 ;;
  *) echo "用法：bash deploy/test/update-test.sh [-k]" >&2; exit 2 ;;
esac

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
UPD=$(cd "$HERE/../vm" && pwd)/arris-update.sh
[ -f "$UPD" ] || { echo "找不到 $UPD" >&2; exit 1; }
for c in bash perl tar gzip sha256sum awk sed mktemp head; do
  command -v "$c" >/dev/null || { echo "缺少命令 $c" >&2; exit 1; }
done
perl -MJSON::PP -e 1 || { echo "perl 没有 JSON::PP" >&2; exit 1; }

FAILS=0 PASSES=0 CASE=''
T=$(mktemp -d)
cleanup() {
  if [ "$KEEP" = 1 ] && [ "$FAILS" != 0 ]; then echo "临时目录留着：$T"; else rm -rf "$T"; fi
}
trap cleanup EXIT

FAKEBIN=$T/fakebin ROOT=$T/root SC=$T/scenario BODIES=$T/bodies BUILD=$T/build
mkdir -p "$FAKEBIN" "$SC" "$BODIES" "$BUILD"
: >"$T/violations"
: >"$T/calls"
: >"$T/all-calls"
: >"$T/all-output"
: >"$T/install-env"
: >"$T/install-calls"
: >"$T/install-clients"

REPO=owner-test/arris-test
MARK=TESTTOKENMARKER
TOKEN=github_pat_${MARK}_0123456789abcdefghij_ABCDEFGHIJ0123456789
API=https://api.example.test
TAILHEX=0123456789abcdef0123456789ab
V0=v1.0.0-20261201-aaaaaaaaaaaa
V1=v1.1.0-20261205-bbbbbbbbbbbb
V2=v1.2.0-20261208-cccccccccccc

STATE=$ROOT/var/lib/arris-update
STATUS_F=$STATE/status.json
FAILED_F=$STATE/failed
HOLD_F=$ROOT/etc/arris/update-hold
CUR_F=$ROOT/opt/arris/current/VERSION

# ---------------------------------------------------------------------------
# 假的程序
# ---------------------------------------------------------------------------

cat >"$FAKEBIN/curl" <<'EOF'
#!/usr/bin/env bash
# 假 curl（自测用）：不联网，按 scenario/routes 回答。见 update-test.sh 开头。
set -u
T=$(cd "$(dirname "$0")/.." && pwd)
viol() { printf '%s\n' "$*" >>"$T/violations"; }
[ "${1:-}" = -q ] || viol "curl 的第一个参数不是 -q"
for a in "$@"; do
  case $a in *TESTTOKENMARKER* | *PROXYPASSMARKER*) viol "令牌或代理密码出现在 curl 的命令行上" ;; esac
done
if env | grep -q -e TESTTOKENMARKER -e PROXYPASSMARKER; then viol "令牌或代理密码出现在 curl 的环境变量里"; fi
conf='' out='' wfmt='' url='' max='' accept='' follow=no
while [ $# -gt 0 ]; do
  case $1 in
    -K | --config) conf=$2; shift 2 ;;
    -o | --output) out=$2; shift 2 ;;
    -w | --write-out) wfmt=$2; shift 2 ;;
    --max-filesize) max=$2; shift 2 ;;
    -H | --header)
      case $2 in
        [Aa]ccept:*) accept=${2#*: } ;;
        [Aa]uthorization:*) viol "Authorization 写在了命令行上" ;;
      esac
      shift 2
      ;;
    --location-trusted) viol "用了 --location-trusted"; shift ;;
    -u | --user | -x | --proxy) viol "命令行上有 $1"; shift 2 ;;
    --proto | --proto-redir | --connect-timeout | --max-time | -A | --user-agent | --max-redirs) shift 2 ;;
    -L | --location) follow=yes; shift ;;
    -q | -s | -S | -sS) shift ;;
    -*) viol "不认识的 curl 参数 $1"; shift ;;
    *) url=$1; shift ;;
  esac
done
token=$(sed -n 's/^TOKEN=//p' "$T/root/etc/arris/update.env" 2>/dev/null | head -n 1)
auth=no proxy=no
if [ -n "$conf" ] && [ -f "$conf" ]; then
  if [ -n "$token" ] && grep -qxF "header = \"Authorization: Bearer $token\"" "$conf"; then auth=yes; fi
  if grep -q '^proxy = ' "$conf"; then proxy=yes; fi
fi
api=$(cat "$T/scenario/api")
case $url in
  "$api"/*) [ "$auth" = yes ] || viol "发给接口的请求没带令牌：$url" ;;
  *) viol "请求的不是接口地址：$url" ;;
esac
printf '%s\tauth=%s\taccept=%s\tfollow=%s\tproxy=%s\n' "$url" "$auth" "$accept" "$follow" "$proxy" >>"$T/calls"
printf '%s\tauth=%s\n' "$url" "$auth" >>"$T/all-calls"
line=$(awk -F'\t' -v u="$url" '$1 == u { line = $0 } END { print line }' "$T/scenario/routes")
if [ -z "$line" ]; then
  viol "没有预设回答的地址：$url"
  printf '000'
  exit 7
fi
IFS=$'\t' read -r _ code body rc <<<"$line"
if [ "$rc" != 0 ]; then
  printf 'curl: (%s) 假的网络错误\n' "$rc" >&2
  printf '000'
  exit "$rc"
fi
if [ -n "$max" ] && [ "$(wc -c <"$body" | tr -d ' ')" -gt "$max" ]; then
  printf 'curl: (63) Exceeded the maximum allowed file size\n' >&2
  printf '000'
  exit 63
fi
if [ -n "$out" ]; then cp "$body" "$out"; fi
printf '%s' "${wfmt//'%{http_code}'/$code}"
EOF

cat >"$FAKEBIN/flock" <<'EOF'
#!/usr/bin/env bash
# 假 flock（自测用）：只认 [-n] [-x|-s] 描述符、-u 描述符。scenario/busy-<锁文件名> 在时拿不到锁。
T=$(cd "$(dirname "$0")/.." && pwd)
fd='' unlock=0
for a in "$@"; do
  case $a in
    -u) unlock=1 ;;
    -n | -x | -s) ;;
    '' | *[!0-9]*) printf '假 flock 不认识参数 %s\n' "$a" >>"$T/violations"; exit 64 ;;
    *) fd=$a ;;
  esac
done
if [ "$unlock" = 1 ]; then exit 0; fi
target=$(readlink "/proc/self/fd/$fd" 2>/dev/null || true)
if [ -z "$target" ]; then printf '假 flock：描述符 %s 没有打开\n' "$fd" >>"$T/violations"; exit 64; fi
if [ -e "$T/scenario/busy-${target##*/}" ]; then exit 1; fi
exit 0
EOF

cat >"$FAKEBIN/stat" <<'EOF'
#!/usr/bin/env bash
# 假 stat（自测用）：只回答 -c '%u %a' [--] 路径。属主一律 0，文件 600、目录 755；<路径>.fakestat 里写的优先。别的用法交给真的 stat。
if [ "${1:-}" = -c ] && [ "${2:-}" = '%u %a' ]; then
  p=${3:-}
  if [ "$p" = -- ]; then p=${4:-}; fi
  if [ -f "$p.fakestat" ]; then cat "$p.fakestat"; exit 0; fi
  if [ -L "$p" ]; then echo '0 777'; elif [ -d "$p" ]; then echo '0 755'; elif [ -e "$p" ]; then echo '0 600'; else
    echo "stat: 没有 $p" >&2
    exit 1
  fi
  exit 0
fi
exec /usr/bin/stat "$@"
EOF

cat >"$FAKEBIN/id" <<'EOF'
#!/usr/bin/env bash
# 假 id（自测用）：-u 回答 0。
if [ "$*" = -u ]; then echo 0; exit 0; fi
exec /usr/bin/id "$@"
EOF

cat >"$FAKEBIN/systemctl" <<'EOF'
#!/usr/bin/env bash
# 假 systemctl（自测用）：只认 is-active。
T=$(cd "$(dirname "$0")/.." && pwd)
case ${1:-} in
  is-active) if [ -e "$T/scenario/arris-inactive" ]; then exit 3; fi; exit 0 ;;
  *) printf '假 systemctl 不认识：%s\n' "$*" >>"$T/violations"; exit 1 ;;
esac
EOF
chmod +x "$FAKEBIN"/*

# ---------------------------------------------------------------------------
# 现做发布包、预设回答
# ---------------------------------------------------------------------------

# make_pkg 版本 退出码 动作 [包里写的 VERSION] [outside]：做一个发布包，路径放在 PKG。
#   动作：switch 把 current/VERSION 换成新版本；keep 不动；包里的假 install.sh 按退出码返回。
make_pkg() {
  local ver=$1 code=$2 action=$3 inner=${4:-$1} extra=${5:-} d
  d=$(mktemp -d "$BUILD/pkg.XXXXXX")
  mkdir -p "$d/arris-$ver/deploy" "$d/arris-$ver/clients"
  printf '%s\n' "$inner" >"$d/arris-$ver/VERSION"
  head -c 1200000 /dev/urandom >"$d/arris-$ver/arris"
  # 和真的包一样带上命令行工具（clients/）：自动更新不认文件清单，它们要原样交到 install.sh 手里
  local c
  for c in arrisctl-darwin-amd64 arrisctl-darwin-arm64 arrisctl-linux-amd64 arrisctl-windows-amd64.exe; do
    head -c 3000 /dev/urandom >"$d/arris-$ver/clients/$c"
    printf '%s  %s\n' "$(sha256sum <"$d/arris-$ver/clients/$c" | cut -d' ' -f1)" "$c" >>"$d/arris-$ver/clients/SHA256SUMS"
  done
  printf '%s\n' "$inner" >"$d/arris-$ver/clients/VERSION"
  {
    printf '#!/usr/bin/env bash\n# 自测用的假 install.sh\n'
    printf 'T=%q\nROOT=%q\nNEW=%q\n' "$T" "$ROOT" "$ver"
    cat <<'EOF'
env >>"$T/install-env"
printf '%s\n' "$*" >>"$T/install-calls"
# 记下交到手里的包里的 clients/ 完不完整（四个文件和 SHA256SUMS 对得上）
if (cd "$(dirname "$0")/../clients" && sha256sum -c --strict --quiet SHA256SUMS) >/dev/null 2>&1 &&
  [ "$(grep -c . "$(dirname "$0")/../clients/SHA256SUMS")" = 4 ]; then
  echo ok >>"$T/install-clients"
else
  echo bad >>"$T/install-clients"
fi
[ "$*" = upgrade ] || exit 2
EOF
    if [ "$action" = switch ]; then printf 'printf "%%s\\n" "$NEW" >"$ROOT/opt/arris/current/VERSION"\n'; fi
    printf 'echo "假 install.sh：退出码 %s"\nexit %s\n' "$code" "$code"
  } >"$d/arris-$ver/deploy/install.sh"
  local -a members=("arris-$ver")
  if [ "$extra" = outside ]; then
    mkdir -p "$d/evil"
    echo x >"$d/evil/x"
    members+=(evil)
  fi
  PKG=$d/arris-$ver-linux-amd64.tar.gz
  tar -czf "$PKG" --owner=0 --group=0 -C "$d" "${members[@]}"
}

route() { printf '%s\t%s\t%s\t%s\n' "$1" "$2" "${3:--}" "${4:-0}" >>"$SC/routes"; }
body() {
  local f
  f=$(mktemp "$BODIES/b.XXXXXX")
  printf '%s' "$1" >"$f"
  printf '%s' "$f"
}
api() { cat "$SC/api"; }
zeros64() { printf '%064d' 0; }

rel_reset() {
  R_TAG=v1.1.0 R_VER=$V1 R_DRAFT=false R_PRE=false
  R_TAR_DIGEST=auto R_SUM_DIGEST=auto R_TAR_SIZE=auto R_SUM_LINE=auto
  R_NO_SUM=0 R_TWO_TAR=0 R_TAG_SHA=auto R_COMPARE=ahead
}

digest_json() {  # digest_json auto|none|bad 真的摘要
  case $1 in
    auto) printf '"sha256:%s"' "$2" ;;
    none) printf 'null' ;;
    bad) printf '"sha256:%s"' "$(zeros64)" ;;
  esac
}

# rel_write 包：按 R_* 重写全部回答（最新发布、标签的提交、比较、两个资产）。
rel_write() {
  local pkg=$1 name sha sum_f sum_line tar_size sum_size sum_sha assets cur c12 tagsha a
  a=$(api)
  : >"$SC/routes"
  name=arris-$R_VER-linux-amd64.tar.gz
  sha=$(sha256sum <"$pkg")
  sha=${sha%% *}
  sum_line="$sha  $name"
  if [ "$R_SUM_LINE" != auto ]; then sum_line=$R_SUM_LINE; fi
  sum_f=$(body "$sum_line"$'\n')
  sum_sha=$(sha256sum <"$sum_f")
  sum_sha=${sum_sha%% *}
  tar_size=$(wc -c <"$pkg" | tr -d ' ')
  if [ "$R_TAR_SIZE" != auto ]; then tar_size=$R_TAR_SIZE; fi
  sum_size=$(wc -c <"$sum_f" | tr -d ' ')
  assets="{\"id\":101,\"name\":\"$name\",\"size\":$tar_size,\"state\":\"uploaded\",\"digest\":$(digest_json "$R_TAR_DIGEST" "$sha")}"
  if [ "$R_NO_SUM" = 0 ]; then
    assets+=",{\"id\":102,\"name\":\"$name.sha256\",\"size\":$sum_size,\"state\":\"uploaded\",\"digest\":$(digest_json "$R_SUM_DIGEST" "$sum_sha")}"
  fi
  if [ "$R_TWO_TAR" = 1 ]; then
    assets+=",{\"id\":103,\"name\":\"arris-$R_VER-b-linux-amd64.tar.gz\",\"size\":$tar_size,\"state\":\"uploaded\",\"digest\":$(digest_json auto "$sha")}"
  fi
  # 和真的发布一样，还有本机运行用的两个包（arris local）和它们的 .sha256：自动更新只认服务器用的那个，这几个不碰。
  local id=104 extra
  for extra in "arris-$R_VER-windows-amd64.zip" "arris-$R_VER-windows-amd64.zip.sha256" \
    "arris-$R_VER-darwin-arm64.tar.gz" "arris-$R_VER-darwin-arm64.tar.gz.sha256"; do
    assets+=",{\"id\":$id,\"name\":\"$extra\",\"size\":$tar_size,\"state\":\"uploaded\",\"digest\":$(digest_json auto "$sha")}"
    id=$((id + 1))
  done
  route "$a/repos/$REPO/releases/latest" 200 \
    "$(body "{\"tag_name\":\"$R_TAG\",\"name\":\"发布\",\"draft\":$R_DRAFT,\"prerelease\":$R_PRE,\"body\":\"说明\",\"assets\":[$assets]}")"
  c12=${R_VER##*-}
  tagsha=$c12$TAILHEX
  if [ "$R_TAG_SHA" != auto ]; then tagsha=$R_TAG_SHA; fi
  route "$a/repos/$REPO/commits/tags/$R_TAG" 200 "$(body "$tagsha")"
  cur=$(head -n 1 "$CUR_F" 2>/dev/null || true)
  if [[ $cur =~ -([0-9a-f]{12})$ ]]; then
    if [ "$R_COMPARE" = 404 ]; then
      route "$a/repos/$REPO/compare/${BASH_REMATCH[1]}...$tagsha?per_page=1" 404 "$(body '{"message":"Not Found"}')"
    else
      route "$a/repos/$REPO/compare/${BASH_REMATCH[1]}...$tagsha?per_page=1" 200 \
        "$(body "{\"status\":\"$R_COMPARE\",\"ahead_by\":3,\"behind_by\":1,\"total_commits\":3,\"commits\":[],\"files\":[]}")"
    fi
  fi
  route "$a/repos/$REPO/releases/assets/101" 200 "$pkg"
  route "$a/repos/$REPO/releases/assets/102" 200 "$sum_f"
}

conf() {  # conf 另外的行…：REPO、TOKEN 之后加上给的行
  local l
  {
    printf 'REPO=%s\nTOKEN=%s\n' "$REPO" "$TOKEN"
    for l in "$@"; do printf '%s\n' "$l"; done
  } >"$ROOT/etc/arris/update.env"
}

fresh() {  # fresh 现在的版本：一台新的"虚拟机"
  rm -rf "$ROOT"
  mkdir -p "$ROOT/etc/arris" "$ROOT/opt/arris/current" "$ROOT/var/lib" "$ROOT/run"
  printf '%s\n' "$1" >"$CUR_F"
  printf '%s' "$API" >"$SC/api"
  conf "API_URL=$API"
  : >"$ROOT/run/arris-db.lock"
  rm -f "$SC"/busy-* "$SC/arris-inactive"
  : >"$SC/routes"
  rel_reset
}

# ---------------------------------------------------------------------------
# 运行、断言
# ---------------------------------------------------------------------------

pass() { PASSES=$((PASSES + 1)); }
fail() {
  FAILS=$((FAILS + 1))
  printf '  失败 [%s]：%s\n' "$CASE" "$*"
}
section() {
  CASE=$1
  printf '%s\n' "$1"
}

after_run_checks() {
  local hits leftover
  hits=$(grep -rl -e "$MARK" -e PROXYPASSMARKER "$T/out" "$T/calls" "$T/install-env" "$ROOT/var/lib" 2>/dev/null || true)
  if [ -f "$HOLD_F" ] && grep -q -e "$MARK" -e PROXYPASSMARKER "$HOLD_F"; then hits+=" $HOLD_F"; fi
  if [ -n "$hits" ]; then fail "令牌或代理密码出现在：$hits"; fi
  leftover=$(find "$ROOT/run" -mindepth 1 -maxdepth 1 -name 'arris-update.*' ! -name 'arris-update.lock' 2>/dev/null || true)
  if [ -n "$leftover" ]; then fail "放令牌的临时目录没删：$leftover"; fi
  if [ -s "$T/violations" ]; then
    fail "假的程序记下的问题：$(tr '\n' ';' <"$T/violations")"
    : >"$T/violations"
  fi
}

upd() {  # upd 参数…：运行更新程序；输出在 $T/out，退出码在 RC
  RC=0
  : >"$T/calls"
  PATH="$FAKEBIN:$PATH" bash "$UPD" --test-root "$ROOT" "$@" >"$T/out" 2>&1 || RC=$?
  {
    printf '\n##### [%s] arris-update.sh %s（退出码 %s）\n' "$CASE" "$*" "$RC"
    cat "$T/out"
  } >>"$T/all-output"
  after_run_checks
}

jget() {  # 状态文件里的一个字段（数组用逗号连起来）
  perl -MJSON::PP -e '
    my $j = JSON::PP->new->utf8->decode(do { local $/; <STDIN> });
    my $v = $j->{$ARGV[0]};
    if (ref $v eq "ARRAY") { print join(",", @$v) }
    elsif (!defined $v) { print "null" }
    elsif (JSON::PP::is_bool($v)) { print $v ? "true" : "false" }
    else { binmode STDOUT, ":utf8"; print $v }
  ' "$1" <"$STATUS_F"
}

show_out() { sed 's/^/      | /' "$T/out" | tail -n 12; }

eq() {
  if [ "$1" = "$2" ]; then pass; else fail "$3：应为「$2」，实际「$1」"; fi
}
has() {
  if grep -qF -- "$2" "$1"; then pass; else fail "$3：$(basename "$1") 里没有「$2」"; fi
}
is_file() { if [ -e "$1" ]; then pass; else fail "$2：没有 $1"; fi; }
no_file() { if [ ! -e "$1" ]; then pass; else fail "$2：不该有 $1"; fi; }

# expect 结果 problem 退出码
expect() {
  local before=$FAILS
  eq "$RC" "$3" "退出码"
  if [ -f "$STATUS_F" ]; then
    eq "$(jget result)" "$1" "结果"
    eq "$(jget problem)" "$2" "problem"
  else
    fail "没有状态文件"
  fi
  if [ "$FAILS" != "$before" ]; then show_out; fi
}

ncalls() { grep -cF -- "$1" "$T/calls" || true; }
ninstall() { wc -l <"$T/install-calls" | tr -d ' '; }
ndl() { find "$STATE/downloads" -mindepth 1 -maxdepth 1 -type d -name 'arris-pkg.*' 2>/dev/null | wc -l | tr -d ' '; }
failed_list() { if [ -f "$FAILED_F" ]; then awk -F'\t' '{ printf "%s%s", sep, $1; sep = "," }' "$FAILED_F"; fi; }

# ---------------------------------------------------------------------------
# 用例
# ---------------------------------------------------------------------------

section "已是最新"
fresh "$V1"
make_pkg "$V1" 0 switch
rel_write "$PKG"
upd run
expect up_to_date false 0
eq "$(wc -l <"$T/calls" | tr -d ' ')" 1 "只查了最新发布"
eq "$(jget current_version)" "$V1" "current_version"
eq "$(jget net_fail_count)" 0 "net_fail_count"

section "同一个提交、版本号不同"
fresh 20261205-bbbbbbbbbbbb
make_pkg "$V1" 0 switch
rel_write "$PKG"
upd run
expect up_to_date false 0
eq "$(ncalls /compare/)" 0 "没有比较提交"

section "有新版本，升级成功"
fresh "$V0"
make_pkg "$V1" 0 switch
rel_write "$PKG"
n=$(ninstall)
upd run
expect upgraded false 0
eq "$(cat "$CUR_F")" "$V1" "现在的版本"
eq "$(jget current_version)" "$V1" "current_version"
eq "$(jget latest_tag)" v1.1.0 "latest_tag"
eq "$(jget latest_version)" "$V1" "latest_version"
eq "$(jget attempt_version)" "$V1" "attempt_version"
eq "$(jget attempt_exit_code)" 0 "attempt_exit_code"
eq "$(jget attempt_result)" upgraded "attempt_result"
for k in checked_at attempt_started_at attempt_finished_at; do
  if [[ $(jget "$k") =~ ^[1-9][0-9]{9}$ ]]; then pass; else fail "$k 应该是 Unix 秒，实际「$(jget "$k")」"; fi
done
eq "$(jget held)" false "held"
eq "$(jget hold_at)" null "hold_at"
eq "$(jget failed_versions)" "" "失败名单"
eq "$(ninstall)" $((n + 1)) "运行了一次 install.sh"
eq "$(tail -n 1 "$T/install-calls")" upgrade "install.sh 的参数"
eq "$(tail -n 1 "$T/install-clients")" ok "包里的 clients/ 原样交给了 install.sh"
eq "$(ndl)" 1 "下载目录"
eq "$(ncalls "/compare/aaaaaaaaaaaa...bbbbbbbbbbbb$TAILHEX?per_page=1")" 1 "比较的是现在的提交和标签的提交"
eq "$(ncalls "/commits/tags/v1.1.0"$'\t'"auth=yes"$'\t'"accept=application/vnd.github.sha")" 1 "查标签的提交"
eq "$(ncalls "/releases/assets/101"$'\t'"auth=yes"$'\t'"accept=application/octet-stream"$'\t'"follow=yes")" 1 "下载包：带令牌、跟随跳转"
for aid in 104 105 106 107; do
  eq "$(ncalls "/releases/assets/$aid"$'\t')" 0 "本机运行用的包（资产 $aid）没有下载"
done
eq "$(ncalls "/releases/latest"$'\t'"auth=yes"$'\t'"accept=application/vnd.github+json"$'\t'"follow=no")" 1 "查最新发布：不跟随跳转"
eq "$(grep -c -e CFG_ -e 'TOKEN' "$T/install-env" || true)" 0 "install.sh 的环境里没有配置"
upd run
expect up_to_date false 0

section "测试证书（install.sh 退出码 4）"
fresh "$V0"
make_pkg "$V1" 4 switch
rel_write "$PKG"
upd run
expect upgraded_staging false 0
eq "$(jget attempt_exit_code)" 4 "attempt_exit_code"

section "公网没验收通过（退出码 3）：记下，不重试"
fresh "$V0"
make_pkg "$V1" 3 switch
rel_write "$PKG"
upd run
expect upgraded_unverified true 1
eq "$(jget failed_versions)" "" "不进失败名单"
n=$(ninstall)
upd run
expect up_to_date false 0
eq "$(ninstall)" "$n" "没有再运行 install.sh"

section "已回滚（退出码 1）：失败名单生效，retry 之后再试"
fresh "$V0"
make_pkg "$V1" 1 keep
rel_write "$PKG"
upd run
expect rolled_back true 1
eq "$(cat "$CUR_F")" "$V0" "还是原来的版本"
eq "$(jget failed_versions)" "$V1" "失败名单"
eq "$(jget attempt_result)" rolled_back "attempt_result"
n=$(ninstall)
upd run
expect failed_before true 1
eq "$(ncalls /releases/assets/)" 0 "没有再下载"
eq "$(ninstall)" "$n" "没有再运行 install.sh"
upd retry "$V1"
eq "$RC" 0 "retry 的退出码"
eq "$(failed_list)" "" "retry 之后失败名单"
make_pkg "$V1" 0 switch
rel_write "$PKG"
upd run
expect upgraded false 0
upd retry "$V1"
eq "$RC" 1 "不在名单里的 retry"
upd retry '../x'
eq "$RC" 1 "格式不对的版本号"

section "服务可能停着（退出码 5）：自动暂停"
fresh "$V0"
make_pkg "$V1" 5 keep
rel_write "$PKG"
upd run
expect upgrade_stuck true 1
is_file "$HOLD_F" "暂停标记"
eq "$(jget held)" true "held"
eq "$(jget hold_by)" auto "hold_by"
eq "$(jget failed_versions)" "$V1" "失败名单"
upd run
expect held true 1
eq "$(wc -l <"$T/calls" | tr -d ' ')" 0 "暂停时不访问接口"
upd unhold
eq "$RC" 0 "unhold 的退出码"
no_file "$HOLD_F" "unhold 之后"
upd run
expect failed_before true 1

section "退出码 1，但新版本在运行"
fresh "$V0"
make_pkg "$V1" 1 switch
rel_write "$PKG"
upd run
expect upgrade_stuck true 1
is_file "$HOLD_F" "暂停标记"
eq "$(jget current_version)" "$V1" "current_version 是实际的版本"

section "退出码 0，但版本没换"
fresh "$V0"
make_pkg "$V1" 0 keep
rel_write "$PKG"
upd run
expect upgrade_stuck true 1
is_file "$HOLD_F" "暂停标记"

section "install.sh 被杀（退出码 143）"
fresh "$V0"
make_pkg "$V1" 143 keep
rel_write "$PKG"
upd run
expect upgrade_stuck true 1
eq "$(jget attempt_exit_code)" 143 "attempt_exit_code"

section "手工暂停、恢复"
fresh "$V0"
make_pkg "$V1" 0 switch
rel_write "$PKG"
upd hold 测试暂停
eq "$RC" 0 "hold 的退出码"
upd run
expect held false 0
eq "$(wc -l <"$T/calls" | tr -d ' ')" 0 "暂停时不访问接口"
eq "$(jget hold_by)" manual "hold_by"
has "$STATUS_F" 测试暂停 "暂停原因"
upd unhold
upd run
expect upgraded false 0

section "维护门禁"
fresh "$V0"
make_pkg "$V1" 0 switch
rel_write "$PKG"
: >"$ROOT/etc/arris/db-maintenance"
upd run
expect maintenance false 0
eq "$(wc -l <"$T/calls" | tr -d ' ')" 0 "不访问接口"
eq "$(cat "$CUR_F")" "$V0" "没有升级"

section "令牌失效、看不到仓库、还没有发布"
fresh "$V0"
make_pkg "$V1" 0 switch
rel_write "$PKG"
route "$API/repos/$REPO/releases/latest" 401 "$(body '{"message":"Bad credentials"}')"
upd run
expect auth_failed true 1
route "$API/repos/$REPO/releases/latest" 403 "$(body '{"message":"Forbidden"}')"
upd run
expect auth_failed true 1
route "$API/repos/$REPO/releases/latest" 404 "$(body '{"message":"Not Found"}')"
route "$API/repos/$REPO" 200 "$(body '{"full_name":"x"}')"
upd run
expect no_release false 0
route "$API/repos/$REPO" 404 "$(body '{"message":"Not Found"}')"
upd run
expect auth_failed true 1
make_pkg "$V1" 0 switch
rel_write "$PKG"
route "$API/repos/$REPO/releases/assets/101" 401 "$(body '{"message":"Bad credentials"}')"
upd run
expect auth_failed true 1
eq "$(ndl)" 0 "下载目录已删"

section "网络不通：连续计数"
fresh "$V1"
make_pkg "$V1" 0 switch
rel_write "$PKG"
route "$API/repos/$REPO/releases/latest" 000 - 7
upd run
expect network_error false 0
eq "$(jget net_fail_count)" 1 "第 1 次"
upd run
expect network_error false 0
eq "$(jget net_fail_count)" 2 "第 2 次"
upd run
expect network_error true 1
eq "$(jget net_fail_count)" 3 "第 3 次"
has "$STATUS_F" "连续第 3 次" "说明里的次数"
route "$API/repos/$REPO/releases/latest" 503 "$(body 'oops')"
upd run
expect network_error true 1
eq "$(jget net_fail_count)" 4 "5xx 也算"
rel_write "$PKG"
upd run
expect up_to_date false 0
eq "$(jget net_fail_count)" 0 "通了之后清零"

section "下载中途断了"
fresh "$V0"
make_pkg "$V1" 0 switch
rel_write "$PKG"
route "$API/repos/$REPO/releases/assets/101" 000 - 56
upd run
expect network_error false 0
eq "$(ndl)" 0 "下载目录已删"
eq "$(failed_list)" "" "不进失败名单"

section "校验值：GitHub 的 digest 不对"
fresh "$V0"
make_pkg "$V1" 0 switch
R_TAR_DIGEST=bad
rel_write "$PKG"
n=$(ninstall)
upd run
expect checksum_mismatch true 1
eq "$(failed_list)" "$V1" "失败名单"
eq "$(ninstall)" "$n" "没有运行 install.sh"
eq "$(ndl)" 0 "下载目录已删"

section "校验值：.sha256 文件里的不对"
fresh "$V0"
make_pkg "$V1" 0 switch
R_SUM_LINE="$(zeros64)  arris-$V1-linux-amd64.tar.gz"
rel_write "$PKG"
upd run
expect checksum_mismatch true 1
eq "$(failed_list)" "$V1" "失败名单"

section "校验值：.sha256 文件和它的 digest 对不上"
fresh "$V0"
make_pkg "$V1" 0 switch
R_SUM_DIGEST=bad
rel_write "$PKG"
upd run
expect checksum_mismatch true 1

section "校验值：.sha256 里写的文件名不对"
fresh "$V0"
make_pkg "$V1" 0 switch
sha=$(sha256sum <"$PKG")
R_SUM_LINE="${sha%% *}  other.tar.gz"
rel_write "$PKG"
upd run
expect checksum_mismatch true 1

section "资产没有 digest"
fresh "$V0"
make_pkg "$V1" 0 switch
R_TAR_DIGEST=none
rel_write "$PKG"
upd run
expect release_invalid true 1
eq "$(ncalls /releases/assets/)" 0 "没有下载"

section "资产不齐"
fresh "$V0"
make_pkg "$V1" 0 switch
R_NO_SUM=1
rel_write "$PKG"
upd run
expect release_invalid true 1
rel_reset
R_TWO_TAR=1
rel_write "$PKG"
upd run
expect release_invalid true 1
rel_reset
R_TAR_SIZE=1000
rel_write "$PKG"
upd run
expect release_invalid true 1
eq "$(ncalls /releases/assets/)" 0 "没有下载"

section "下载的比发布里写的大"
fresh "$V0"
make_pkg "$V1" 0 switch
R_TAR_SIZE=$(($(wc -c <"$PKG") - 100))
rel_write "$PKG"
upd run
expect package_invalid true 1
eq "$(failed_list)" "$V1" "失败名单"

section "草稿、预发布不装"
fresh "$V0"
make_pkg "$V1" 0 switch
R_DRAFT=true
rel_write "$PKG"
upd run
expect release_invalid true 1
rel_reset
R_PRE=true
rel_write "$PKG"
upd run
expect release_invalid true 1
eq "$(ncalls /compare/)" 0 "没有往下比较"

section "标签不规整"
fresh "$V0"
make_pkg release-1.1-20261205-bbbbbbbbbbbb 0 switch
R_TAG=release-1.1 R_VER=release-1.1-20261205-bbbbbbbbbbbb
rel_write "$PKG"
upd run
expect release_invalid true 1

section "包名没带标签"
fresh "$V0"
make_pkg 20261205-bbbbbbbbbbbb 0 switch
R_VER=20261205-bbbbbbbbbbbb
rel_write "$PKG"
upd run
expect release_invalid true 1

section "标签指向的提交和包名对不上"
fresh "$V0"
make_pkg "$V1" 0 switch
R_TAG_SHA=dddddddddddd$TAILHEX
rel_write "$PKG"
upd run
expect release_invalid true 1
eq "$(ncalls /compare/)" 0 "没有往下比较"

section "不是 ahead：behind 不装，--allow-unknown-base 也不装"
fresh "$V0"
make_pkg "$V1" 0 switch
R_COMPARE=behind
rel_write "$PKG"
upd run
expect not_ahead true 1
upd run --allow-unknown-base
expect not_ahead true 1
eq "$(ncalls /releases/assets/)" 0 "没有下载"
eq "$(cat "$CUR_F")" "$V0" "没有升级"

section "不是 ahead：分叉的不装，--allow-unknown-base 放行一次"
fresh "$V0"
make_pkg "$V1" 0 switch
R_COMPARE=diverged
rel_write "$PKG"
upd run
expect not_ahead true 1
has "$T/out" --allow-unknown-base "提示放行的开关"
upd run --allow-unknown-base
expect upgraded false 0

section "现在的提交在 GitHub 上找不到"
fresh "$V0"
make_pkg "$V1" 0 switch
R_COMPARE=404
rel_write "$PKG"
upd run
expect unknown_base true 1
upd run
expect unknown_base true 1
upd run --allow-unknown-base
expect upgraded false 0

section "现在的版本号里没有提交号"
fresh dev-build
make_pkg "$V1" 0 switch
rel_write "$PKG"
upd run
expect unknown_base true 1
eq "$(ncalls /compare/)" 0 "没有比较"
upd run --allow-unknown-base
expect upgraded false 0

section "包里的 VERSION 和发布对不上"
fresh "$V0"
make_pkg "$V1" 0 switch "$V2"
rel_write "$PKG"
n=$(ninstall)
upd run
expect package_invalid true 1
eq "$(ninstall)" "$n" "没有运行 install.sh"
eq "$(failed_list)" "$V1" "失败名单"

section "包里有 arris-版本/ 以外的东西"
fresh "$V0"
make_pkg "$V1" 0 switch "$V1" outside
rel_write "$PKG"
upd run
expect package_invalid true 1
no_file "$ROOT/var/lib/arris-update/downloads/evil" "没有解开"

section "配置：属主、权限、令牌、地址"
fresh "$V1"
make_pkg "$V1" 0 switch
rel_write "$PKG"
echo '0 644' >"$ROOT/etc/arris/update.env.fakestat"
upd run
expect config_error true 1
eq "$(wc -l <"$T/calls" | tr -d ' ')" 0 "不访问接口"
echo '1000 600' >"$ROOT/etc/arris/update.env.fakestat"
upd run
expect config_error true 1
rm -f "$ROOT/etc/arris/update.env.fakestat"
printf 'REPO=%s\nAPI_URL=%s\n' "$REPO" "$API" >"$ROOT/etc/arris/update.env"
upd run
expect config_error true 1
has "$T/out" TOKEN "说明缺 TOKEN"
eq "$(wc -l <"$T/calls" | tr -d ' ')" 0 "没有令牌不访问接口"
printf 'REPO=%s\nTOKEN=ghp_%sclassic012345678901234567890123\n' "$REPO" "$MARK" >"$ROOT/etc/arris/update.env"
upd run
expect config_error true 1
conf "API_URL=http://api.example.test"
upd run
expect config_error true 1
conf "API_URL=https://user:pw@api.example.test"
upd run
expect config_error true 1
conf "API_URL=$API" "FOO=bar"
upd run
expect config_error true 1
conf "API_URL=$API" "REPO=$REPO"
upd run
expect config_error true 1
printf 'REPO=../x\nTOKEN=%s\n' "$TOKEN" >"$ROOT/etc/arris/update.env"
upd run
expect config_error true 1
rm -f "$ROOT/etc/arris/update.env"
upd run
expect config_error true 1

section "默认接口地址、代理"
fresh "$V1"
printf 'https://api.github.com' >"$SC/api"
conf "PROXY=http://user:PROXYPASSMARKER@proxy.example:8080"
make_pkg "$V1" 0 switch
rel_write "$PKG"
upd run
expect up_to_date false 0
eq "$(ncalls "https://api.github.com/repos/$REPO/releases/latest"$'\t'"auth=yes")" 1 "默认地址"
eq "$(ncalls proxy=yes)" 1 "代理写在 -K 的文件里"
conf "PROXY=ftp://proxy.example:21"
upd run
expect config_error true 1

section "平台没装"
fresh "$V0"
rm -f "$CUR_F"
upd run
expect not_installed true 1

section "平台服务没在运行"
fresh "$V0"
make_pkg "$V1" 0 switch
rel_write "$PKG"
: >"$SC/arris-inactive"
upd run
expect service_inactive false 0
eq "$(ncalls /releases/assets/)" 0 "没有下载"

section "数据库锁被占着"
fresh "$V0"
make_pkg "$V1" 0 switch
rel_write "$PKG"
: >"$SC/busy-arris-db.lock"
upd run
expect db_busy false 0
eq "$(ncalls /releases/assets/)" 0 "没有下载"
eq "$(cat "$CUR_F")" "$V0" "没有升级"

section "上一次升级没有记下结果（断电、被杀）"
fresh "$V0"
make_pkg "$V1" 0 switch
rel_write "$PKG"
mkdir -p "$STATE"
printf 'VERSION=%s\nSTARTED=1765260000\nFINISHED=\nEXIT=\nRESULT=\n' "$V1" >"$STATE/last-attempt"
upd run
expect held true 1
eq "$(jget hold_by)" auto "hold_by"
eq "$(jget failed_versions)" "$V1" "失败名单"
eq "$(jget attempt_result)" interrupted "attempt_result"
eq "$(wc -l <"$T/calls" | tr -d ' ')" 0 "不访问接口"

section "另一个更新程序在运行"
fresh "$V0"
: >"$SC/busy-arris-update.lock"
upd run
eq "$RC" 1 "退出码"
no_file "$STATUS_F" "不写状态文件"

section "check 只看不动"
fresh "$V0"
make_pkg "$V1" 0 switch
rel_write "$PKG"
n=$(ninstall)
upd check
eq "$RC" 0 "会升级时的退出码"
has "$T/out" 会升级 "输出"
no_file "$STATE" "不建状态目录"
eq "$(ncalls /releases/assets/)" 0 "没有下载"
eq "$(ninstall)" "$n" "没有运行 install.sh"
upd check --allow-unknown-base
eq "$RC" 0 "带开关的 check"
route "$API/repos/$REPO/releases/latest" 000 - 7
upd check
eq "$RC" 3 "连不上时的退出码"
no_file "$STATE" "不记连续不通的次数"
route "$API/repos/$REPO/releases/latest" 401 "$(body '{}')"
upd check
eq "$RC" 3 "令牌失效时的退出码"
R_COMPARE=behind
rel_write "$PKG"
upd check
eq "$RC" 1 "不会升级时的退出码"
fresh "$V1"
rel_write "$PKG"
upd check
eq "$RC" 0 "已是最新时的退出码"

section "status"
fresh "$V1"
upd status
eq "$RC" 1 "还没有结果"
make_pkg "$V1" 0 switch
rel_write "$PKG"
upd run
upd status
eq "$RC" 0 "退出码"
has "$T/out" '"result": "up_to_date"' "输出"
has "$T/out" '上次检查' "输出"

section "下载目录只留最近 3 个"
fresh "$V0"
for i in 1 2 3 4; do
  ver=v1.$i.0-2026121$i-$(printf '%012x' $((0xabc000 + i)))
  make_pkg "$ver" 0 switch
  R_TAG=v1.$i.0 R_VER=$ver
  rel_write "$PKG"
  upd run
  expect upgraded false 0
done
eq "$(ndl)" 3 "下载目录个数"

section "用法"
fresh "$V0"
upd run --bogus
eq "$RC" 2 "不认识的参数"
upd bogus
eq "$RC" 2 "不认识的子命令"

section "没有 --test-root 时不认假的程序"
if [ "$(id -u)" != 0 ]; then
  RC=0
  PATH="$FAKEBIN:$PATH" bash "$UPD" run >"$T/out" 2>&1 || RC=$?
  eq "$RC" 1 "退出码"
  has "$T/out" root "要 root"
else
  echo "  （以 root 运行，跳过）"
fi

# ---------------------------------------------------------------------------

section "全部请求"
eq "$(grep -c $'\tauth=no' "$T/all-calls" || true)" 0 "没带令牌的请求"
if [ -s "$T/all-calls" ]; then pass; else fail "一个请求都没有记下来"; fi
if grep -q -e "$MARK" -e PROXYPASSMARKER "$T/all-output" "$T/all-calls" "$T/install-env"; then
  fail "令牌出现在输出、请求记录或 install.sh 的环境里"
else
  pass
fi

echo
printf '通过 %s 项，失败 %s 项（请求 %s 次，install.sh 运行 %s 次）\n' "$PASSES" "$FAILS" \
  "$(wc -l <"$T/all-calls" | tr -d ' ')" "$(ninstall)"
[ "$FAILS" = 0 ]
