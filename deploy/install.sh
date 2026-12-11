#!/usr/bin/env bash
# 安装、升级 Arris 组件管理平台。目标是一台 Linux 服务器（Debian 12、Debian 13 或 Ubuntu 24.04，x86-64，systemd），
# 平台和 Caddy 装在同一台上，平台只听 127.0.0.1:8000，HTTPS 由这里的 Caddy 解开。两种接法：
#   direct  这台服务器自己有公网 IP：Caddy 听本机的 80 和 HTTPS 端口，证书签给域名或者这个公网 IP。
#   relay   这台机器在内网里，经一台公网中转对外：中转只转发 TCP（每条连接带 PROXY 头），经 WireGuard 隧道到这里。
# 步骤见 deploy/README.md；用法见下面的 usage()。
#
# 发布包要先在 root 私有的目录里解开（手册第 3 节）：脚本只在包的路径上每一级都归 root、别人不可写时运行。
# 包里的文件按固定的属主（root）和权限复制到 /opt/arris/releases/版本/。包里带的成员用的命令行工具（clients/）
# 也跟着进版本目录（属主 root、644），核对过 SHA256SUMS 才往下走；旧版本的包没有 clients/，不算错。
#
# 失败时：自动回滚只放回文件、链接和配置，从不碰数据库；旧版本也起不来就停在原地，打印诊断和手工恢复的命令。
# 会动数据库的入口共用 /run/arris-db.lock：这个脚本拿排他锁；arris-cli 的清密文（reset-encrypted）拿排他锁，别的子命令和每日备份拿共享锁。
# 锁的文件描述符只读打开，子进程（平台的程序）一起拿着：父进程被单独杀掉时，锁要等子进程也退出才释放。
#
# 维护门禁 /etc/arris/db-maintenance：restore-db 换库的整个过程里都在（断电、被杀之后也在）。它在的时候
# arris.service 起不来（AssertPathExists），arris-cli 只能运行 db-check、version，每日备份不做，安装和升级拒绝运行
# （例外：restore-db --no-start 换好、检查过的库，由目标版本的 upgrade 接着启动，见手册 11.3）。
#
# 用到平台的三个命令（部署脚本和平台之间的约定）：
#   arris db-check [--db 文件]  只读检查。0 正常（输出 ok schema=… app_schema=… key=match|none）；2 文件不存在；
#                               3 完整性或外键检查不通过、结构版本不是正数、不是这个平台的库；4 库的结构版本比程序新；
#                               5 服务器密钥对不上；1 别的错误（包括读不到密钥文件）
#   arris init                  库不存在就新建并升到最新结构，已存在就只升级
#   arris serve                 库不存在、结构版本为 0 时拒绝启动
set -euo pipefail
umask 022
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
export LC_ALL=C.UTF-8

readonly APP=/opt/arris
readonly RELEASES=$APP/releases
readonly DATA=/var/lib/arris
readonly DB=$DATA/arris.db
readonly BACKUPS=$DATA/backups
readonly ETC=/etc/arris
readonly ENV_FILE=$ETC/arris.env
readonly CONF_FILE=$ETC/install.conf
readonly HEALTH_CONF=$ETC/health.conf
readonly GATE=$ETC/db-maintenance
readonly FIRST_MARK=$ETC/first-install
readonly CADDY_STAMP=$ETC/.caddy-loaded
readonly CLI=/usr/local/bin/arris-cli
readonly UNIT_DIR=/etc/systemd/system
readonly CADDY=/usr/bin/caddy
readonly CADDYFILE=/etc/caddy/Caddyfile
readonly CADDY_DROPINS=$UNIT_DIR/caddy.service.d
readonly LOCK=/run/arris-db.lock
readonly LOCAL_LISTEN=127.0.0.1:8000
readonly STAGING_DIR_URL=https://acme-staging-v02.api.letsencrypt.org/directory
# Caddy 的最低版本：2.10.0 拒签公网 IP；之后的 2.10.x 只有 80 端口的 HTTP 验证能给 IPv4 签，给 IP 生成的 TLS-ALPN
# 验证证书不对（acmez 3.1.5 修复）；2.11.0 起带 acmez 3.1.6，两种验证都行。2.11.0 没有正式发行，第一个发行版是 2.11.1。
readonly CADDY_MIN=2.11.1
readonly KEEP_RELEASES=3
readonly KEEP_PRE_UPGRADE=5
# 程序启动到能回答健康检查最多等多久（秒）。
readonly START_WAIT=45
# 公网 HTTPS 验收最多等多久（秒）：第一次签证书一般几十秒。
readonly PUBLIC_WAIT=180
# 库文件组：主文件和它的日志文件，换库时作为一组挪动。
readonly DB_GROUP='arris.db arris.db-wal arris.db-shm arris.db-journal'

# 退出码
readonly EXIT_FAIL=1 EXIT_PUBLIC=3 EXIT_STAGING=4 EXIT_MANUAL=5

usage() {
  cat <<'EOF'
用法（用 root 运行；"包"指在 root 私有目录里解开的 arris-版本/ 目录，见 deploy/README.md 第 3 节）：

  bash 包/deploy/install.sh direct 域名或公网IP [HTTPS端口]
      装在有公网 IP 的服务器上：Caddy 听本机的 80 和 HTTPS 端口（默认 443），证书签给这个域名或 IP。
  bash 包/deploy/install.sh relay 中转公网IP 本机隧道地址 [HTTPS端口]
      经中转对外：HTTPS 端口默认 443，和中转上的一致。
      这两条是安装，或者按新的参数重新安装。命令前加 ACME_STAGING=1：证书向 Let's Encrypt 的测试环境申请。
  bash 包/deploy/install.sh upgrade
      按上次的接法和参数（含 ACME_STAGING）换成这个包里的版本。用旧版本目录里的脚本运行就是回到旧版本。
  bash /opt/arris/current/deploy/install.sh verify
      核对实际在跑的版本和配置，再做公网 HTTPS 验收。
  bash /opt/arris/current/deploy/install.sh restore-db [--no-start] 备份文件
      把数据库换成这份备份。中途断电、被杀、出错：重跑同一条命令接着做。
  bash 包/deploy/install.sh print-caddyfile direct 域名或公网IP [HTTPS端口]
  bash 包/deploy/install.sh print-caddyfile [relay] 中转公网IP 本机隧道地址 [HTTPS端口]
      只打印会生成的 Caddyfile，不改任何东西。

退出码：
  0  完成（安装：公网 HTTPS 用正式证书验收通过）
  3  平台和 Caddy 已按新配置运行，公网 HTTPS 没有验收通过
  4  平台和 Caddy 已按新配置运行，测试证书下经公网访问正常（没有校验证书）
  1  失败；输出的最后几行是现在的状态
  5  停在需要人工处理的状态（服务停着），输出里有接着做和放弃的命令
  2  用法不对
EOF
  exit "${1:-2}"
}

say()  { printf '==> %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }
warn() { printf '注意：%s\n' "$*" >&2; }
die()  { printf '错误：%s\n' "$*" >&2; exit "$EXIT_FAIL"; }

# ---------------------------------------------------------------------------
# 参数
# ---------------------------------------------------------------------------

# is_ipv4：四段十进制、每段 0–255、不带前导零（010 这种写法有的程序当八进制）。
is_ipv4() {
  [[ $1 =~ ^(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})$ ]] || return 1
  local i
  for i in 1 2 3 4; do
    if (( BASH_REMATCH[i] > 255 )); then return 1; fi
  done
}

ipv4_int() {
  local a b c d
  IFS=. read -r a b c d <<<"$1"
  echo $(( (a << 24) | (b << 16) | (c << 8) | d ))
}

# in_net 地址 网段/长度
in_net() {
  local ip net len n m
  ip=$(ipv4_int "$1")
  net=${2%/*}
  len=${2#*/}
  n=$(ipv4_int "$net")
  if (( len == 0 )); then return 0; fi
  m=$(( (0xFFFFFFFF << (32 - len)) & 0xFFFFFFFF ))
  (( (ip & m) == (n & m) ))
}

# ipv4_kind：public / private / cgnat / loopback / linklocal / example / reserved
ipv4_kind() {
  local ip=$1 net
  for net in 0.0.0.0/8 192.0.0.0/24 198.18.0.0/15 224.0.0.0/4 240.0.0.0/4; do
    if in_net "$ip" "$net"; then echo reserved; return; fi
  done
  for net in 192.0.2.0/24 198.51.100.0/24 203.0.113.0/24; do
    if in_net "$ip" "$net"; then echo example; return; fi
  done
  for net in 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16; do
    if in_net "$ip" "$net"; then echo private; return; fi
  done
  if in_net "$ip" 100.64.0.0/10; then echo cgnat; return; fi
  if in_net "$ip" 127.0.0.0/8; then echo loopback; return; fi
  if in_net "$ip" 169.254.0.0/16; then echo linklocal; return; fi
  echo public
}

is_port() { [[ $1 =~ ^[1-9][0-9]{0,4}$ ]] && (( $1 <= 65535 )); }

ALLOW_EXAMPLE=0

require_public_ipv4() {  # require_public_ipv4 值 说明
  is_ipv4 "$1" || die "$2 应该是 IPv4 地址（如 203.0.113.10），实际是「$1」。"
  local kind
  kind=$(ipv4_kind "$1")
  case $kind in
    public) ;;
    example)
      if [ "$ALLOW_EXAMPLE" != 1 ]; then die "$2「$1」是文档里的示例地址，换成真实的公网 IP。"; fi
      ;;
    *) die "$2「$1」不是公网地址（$kind）。" ;;
  esac
}

require_tunnel_ipv4() {
  is_ipv4 "$1" || die "$2 应该是 IPv4 地址（如 10.8.0.2），实际是「$1」。"
  case $(ipv4_kind "$1") in
    private|cgnat) ;;
    *) die "$2「$1」应该是隧道里的内网地址（10.x、172.16–31.x、192.168.x 或 100.64–127.x）。" ;;
  esac
}

require_https_port() {
  is_port "$1" || die "HTTPS 端口应该是 1–65535 之间的整数，实际是「$1」。"
  if [ "$1" != 443 ] && { (( $1 < 1024 )) || [ "$1" = 8000 ]; }; then
    die "HTTPS 端口用 443，或者 1024–65535 之间的端口（不能是 8000，平台自己用）；实际是 $1。"
  fi
}

# require_domain 值：Let's Encrypt 能签的公网域名（小写字母、数字、连字符，至少两段，顶级域以字母开头，最长 253 个字符）。
# 只在本机、内网里用的后缀和文档专用的示例域名不收（示例域名只在 print-caddyfile 里收）。
require_domain() {
  local d=$1 label='[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?'
  if ! [[ $d =~ ^($label\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$ ]] || (( ${#d} > 253 )); then
    die "「$1」不是域名或 IPv4 地址：写成 arris.example.com（小写）或 203.0.113.10 这样。"
  fi
  case $d in
    localhost | *.localhost | *.local | *.lan | *.home | *.internal | *.intranet | *.corp | *.private | *.home.arpa | *.arpa | \
      *.test | *.invalid | *.onion)
      die "「$1」是本机、内网或者保留的域名，Let's Encrypt 签不了：用一个在公网 DNS 里解析到这台服务器的域名。" ;;
    example.com | *.example.com | example.net | *.example.net | example.org | *.example.org | *.example)
      if [ "$ALLOW_EXAMPLE" != 1 ]; then die "「$1」是文档里的示例域名，换成真实的域名。"; fi ;;
  esac
}

# MODE：接法，relay（经中转）或 direct（这台服务器自己有公网地址）。PUBLIC_HOST：relay 是中转的公网 IP，direct 是域名或本机的
# 公网 IP；HOST_KIND 说是哪一种（ip / domain）。TUNNEL_ADDR 只有 relay 有。
MODE='' PUBLIC_HOST='' HOST_KIND=ip HTTPS_PORT='' TUNNEL_ADDR='' ORIGIN='' STAGING=0
readonly LISTEN=$LOCAL_LISTEN TRUSTED=127.0.0.1,::1
declare -a ARGS=()

set_origin() {
  if [ "$HTTPS_PORT" = 443 ]; then ORIGIN="https://$PUBLIC_HOST"; else ORIGIN="https://$PUBLIC_HOST:$HTTPS_PORT"; fi
}

parse_relay_args() {
  if [ $# -lt 2 ] || [ $# -gt 3 ]; then usage; fi
  MODE=relay PUBLIC_HOST=$1 HOST_KIND=ip TUNNEL_ADDR=$2 HTTPS_PORT=${3:-443}
  require_public_ipv4 "$PUBLIC_HOST" "中转公网IP"
  require_tunnel_ipv4 "$TUNNEL_ADDR" "本机隧道地址"
  require_https_port "$HTTPS_PORT"
  ARGS=("$PUBLIC_HOST" "$TUNNEL_ADDR" "$HTTPS_PORT")
  set_origin
}

parse_direct_args() {
  if [ $# -lt 1 ] || [ $# -gt 2 ]; then usage; fi
  MODE=direct PUBLIC_HOST=$1 TUNNEL_ADDR='' HTTPS_PORT=${2:-443}
  if is_ipv4 "$PUBLIC_HOST"; then
    HOST_KIND=ip
    require_public_ipv4 "$PUBLIC_HOST" "公网IP"
  else
    HOST_KIND=domain
    require_domain "$PUBLIC_HOST"
  fi
  require_https_port "$HTTPS_PORT"
  ARGS=("$PUBLIC_HOST" "$HTTPS_PORT")
  set_origin
}

read_staging() {  # ACME_STAGING 的值（没设置时用 $1）
  local v=${ACME_STAGING-$1}
  case $v in
    ''|0) STAGING=0 ;;
    1) STAGING=1 ;;
    *) die "ACME_STAGING 只能是 1（测试环境）或 0（正式环境），实际是「$v」。" ;;
  esac
}

install_command() {  # 这次的接法和参数对应的完整安装命令（提示里用）
  local pre=''
  if [ "$STAGING" = 1 ]; then pre='ACME_STAGING=1 '; fi
  printf 'sudo %sbash %s/deploy/install.sh %s %s' "$pre" "${NEW_RELEASE:-包}" "$MODE" "${ARGS[*]}"
}

CONF_VERSION='' CONF_PREVIOUS='' CONF_INSTALLED_AT=''

# 读上次安装记下的参数（逐行解析，不当作脚本执行）。要在拿到锁之后调用：读到的就是这一刻的状态。
load_install_conf() {
  [ -f "$CONF_FILE" ] || die "没找到 $CONF_FILE：这台机器还没有用这个脚本装过。第一次安装用 direct 或 relay 那条命令（见 --help）。"
  local line key value mode='' staging=0 a1='' a2='' a3=''
  while IFS= read -r line || [ -n "$line" ]; do
    case $line in ''|'#'*) continue ;; esac
    key=${line%%=*} value=${line#*=}
    case $key in
      MODE) mode=$value ;;
      ARG1) a1=$value ;;
      ARG2) a2=$value ;;
      ARG3) a3=$value ;;
      ACME_STAGING) staging=$value ;;
      VERSION) CONF_VERSION=$value ;;
      PREVIOUS_VERSION) CONF_PREVIOUS=$value ;;
      INSTALLED_AT) CONF_INSTALLED_AT=$value ;;
    esac
  done <"$CONF_FILE"
  local -a args=()
  for value in "$a1" "$a2" "$a3"; do
    if [ -n "$value" ]; then args+=("$value"); fi
  done
  # 老版本写的 install.conf 没有接法这一项（那时只有 relay）：当 relay。
  case $mode in
    '' | relay) parse_relay_args "${args[@]}" ;;
    direct) parse_direct_args "${args[@]}" ;;
    *) die "$CONF_FILE 里的 MODE 是「$mode」：只认 direct、relay。用 direct 或 relay 那条命令重新安装（见 --help）。" ;;
  esac
  read_staging "$staging"
}

# ---------------------------------------------------------------------------
# arris.env：一处解析，三处同样的结果
# ---------------------------------------------------------------------------

# read_env_file 文件：读 arris.env，写法不合约定就报错（只报行号，不显示内容：里面有服务器密钥）。
# 结果放在数组 ENV_VARS（"名字=值"）。arris-cli 里是这个函数的原样拷贝（render_cli 用 declare -f 写进去）。
#
# systemd 的 EnvironmentFile、arris-cli、这个脚本三处读出来必须一样，所以只收三者解释相同的写法：
#   空行；# 开头的注释；名字=值。名字是 ARRIS_ 开头的大写字母、数字、下划线，或 GOMEMLIMIT、GOGC、GODEBUG、
#   GOMAXPROCS、TZ（别的名字，比如 LD_PRELOAD、PATH，一律不收）；值只含字母、数字和 . _ , : / + = @ % ~ -：
#   不加引号，没有空格、反斜杠、$、反引号；同一个名字只能出现一次。
read_env_file() {
  local file=$1 line n=0
  local re='^(ARRIS_[A-Z0-9_]+|GOMEMLIMIT|GOGC|GODEBUG|GOMAXPROCS|TZ)=([A-Za-z0-9._,:/+=@%~-]*)$'
  local -A seen=()
  ENV_VARS=()
  if [ ! -f "$file" ]; then
    printf '错误：没有 %s\n' "$file" >&2
    return 1
  fi
  while IFS= read -r line || [ -n "$line" ]; do
    n=$((n + 1))
    case $line in '' | '#'*) continue ;; esac
    if ! [[ $line =~ $re ]]; then
      printf '错误：%s 第 %s 行的写法不对：只能是「名字=值」，名字是 ARRIS_ 开头的大写，值不加引号、不含空格和 \\ $ ` 等字符。\n' "$file" "$n" >&2
      return 1
    fi
    if [ -n "${seen[${BASH_REMATCH[1]}]+x}" ]; then
      printf '错误：%s 里 %s 出现了不止一次（第 %s 行）。\n' "$file" "${BASH_REMATCH[1]}" "$n" >&2
      return 1
    fi
    seen[${BASH_REMATCH[1]}]=1
    ENV_VARS+=("$line")
  done <"$file"
}

# run_arris 环境文件 程序 参数…：以 arris 用户、只带这个环境文件里的变量运行程序。
# 变量经环境传、不写在命令行上（命令行在 ps 里谁都看得到）。名字有白名单，影响不了 runuser 本身；
# 辅助程序用固定的绝对路径。锁的文件描述符（9）交给子进程一起拿着：父进程被杀时，子进程还在写库就不会没了锁。
run_arris() {
  local envfile=$1 bin=$2
  shift 2
  read_env_file "$envfile" || return 1
  (
    cd / || exit 1
    umask 077
    local v
    for v in $(compgen -e); do unset "$v" 2>/dev/null || true; done
    export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C.UTF-8
    if [ "${#ENV_VARS[@]}" -gt 0 ]; then export "${ENV_VARS[@]}"; fi
    exec /usr/sbin/runuser -u arris -- "$bin" "$@"
  )
}

# env_get 名字：从 ENV_VARS 里取值。
env_get() {
  local kv
  for kv in "${ENV_VARS[@]}"; do
    if [ "${kv%%=*}" = "$1" ]; then printf '%s' "${kv#*=}"; return 0; fi
  done
  return 1
}

# as_arris 命令…：以 arris 用户运行。数据目录归 arris：root 不在里面按路径做"先查后用"（改名、改属主、删除、读），
# 这些操作都以 arris 的身份做，就不会被它换成指到别处的链接。
as_arris() { (cd / && exec /usr/sbin/runuser -u arris -- "$@"); }

# ---------------------------------------------------------------------------
# 数据库检查（arris db-check，退出码见文件开头）
# ---------------------------------------------------------------------------

DBCHECK_OUT='' DBCHECK_LINE=''

# db_check 环境文件 程序 [库文件]：返回 db-check 的退出码；它的输出在 DBCHECK_OUT，最后一行在 DBCHECK_LINE。
db_check() {
  local envfile=$1 bin=$2 file=${3:-} rc=0
  local -a args=(db-check)
  if [ -n "$file" ]; then args+=(--db "$file"); fi
  DBCHECK_OUT=$(run_arris "$envfile" "$bin" "${args[@]}" 2>&1) || rc=$?
  DBCHECK_LINE=$(printf '%s\n' "$DBCHECK_OUT" | tail -n 1)
  return "$rc"
}

db_check_reason() {
  case $1 in
    0) echo "正常" ;;
    2) echo "数据库文件不存在" ;;
    3) echo "完整性、外键或结构检查不通过，或者不是这个平台的库" ;;
    4) echo "数据库的结构版本比这个程序新" ;;
    5) echo "服务器密钥和数据库对不上（或者库里有加密数据却没有给密钥）" ;;
    *) echo "检查没能完成（包括读不到密钥文件）" ;;
  esac
}

# key=match：库里有加密数据，抽查的密文里至少一条用现在的密钥解得开；key=none：库里没有加密数据，这次核对不了密钥。
key_meaning() {
  case $DBCHECK_LINE in
    *key=match*) echo "密钥：抽查的加密数据解得开（key=match）" ;;
    *key=none*) echo "密钥：这个库里没有加密数据，核对不了密钥（key=none）" ;;
    *) echo "密钥：$DBCHECK_LINE" ;;
  esac
}

# ---------------------------------------------------------------------------
# 维护门禁（restore-db）
# ---------------------------------------------------------------------------

G_OP='' G_PHASE='' G_DATA='' G_SOURCE='' G_STAGE='' G_ASIDE='' G_STARTED=''

# gate_load：读门禁记录（逐行解析，不执行）。内容不对就停下：门禁在，服务就起不来，人要先看。
gate_load() {
  local line key value
  G_OP='' G_PHASE='' G_DATA='' G_SOURCE='' G_STAGE='' G_ASIDE='' G_STARTED=''
  while IFS= read -r line || [ -n "$line" ]; do
    case $line in ''|'#'*) continue ;; esac
    key=${line%%=*} value=${line#*=}
    case $key in
      OP) G_OP=$value ;;
      PHASE) G_PHASE=$value ;;
      DATA) G_DATA=$value ;;
      SOURCE) G_SOURCE=$value ;;
      STAGE) G_STAGE=$value ;;
      ASIDE) G_ASIDE=$value ;;
      STARTED) G_STARTED=$value ;;
    esac
  done <"$GATE" || die "读不了 $GATE。"
  if [ "$G_OP" != restore-db ] || ! [[ $G_PHASE =~ ^(prepared|restored)$ ]] || [[ $G_DATA != /* ]] ||
    [ "$(dirname -- "$G_STAGE")" != "$G_DATA" ] || [ "$(dirname -- "$G_ASIDE")" != "$G_DATA" ] || [[ $G_SOURCE != /* ]]; then
    die "$GATE 的内容不对（sudo cat $GATE）：先查明，见手册 12.1。"
  fi
}

# gate_write 阶段：原子地写门禁记录，并落盘（断电后还在）。
gate_write() {
  local tmp
  tmp=$(mktemp "$ETC/.db-maintenance.XXXXXX") || return 1
  if ! {
    printf '# 由 deploy/install.sh restore-db 写的维护门禁，不要手工修改。它在的时候 arris 服务起不来，\n'
    printf '# arris-cli 只能运行 db-check、version，每日备份不做，安装和升级拒绝运行。处理办法见手册 12.1。\n'
    printf 'OP=restore-db\nPHASE=%s\nDATA=%s\nSOURCE=%s\nSTAGE=%s\nASIDE=%s\nSTARTED=%s\n' \
      "$1" "$G_DATA" "$G_SOURCE" "$G_STAGE" "$G_ASIDE" "$G_STARTED"
  } >"$tmp"; then
    rm -f "$tmp"
    return 1
  fi
  if ! { chmod 600 "$tmp" && sync -- "$tmp" && mv -fT "$tmp" "$GATE" && sync -- "$ETC"; }; then
    rm -f "$tmp"
    return 1
  fi
  G_PHASE=$1
}

gate_remove() { rm -f -- "$GATE" && sync -- "$ETC"; }

# ---------------------------------------------------------------------------
# 生成配置
# ---------------------------------------------------------------------------

# Caddyfile 用制表符缩进（caddy fmt 的格式）。
render_caddyfile() {
  # 只用 Let's Encrypt（显式写出 issuer acme，就不会换到别的签发方）。
  local opts=''
  if [ "$HOST_KIND" = ip ]; then
    opts+=$'\t\t\t# Let\'s Encrypt 只在 shortlived（160 小时）这一档给 IP 签证书，由 Caddy 自动续期。\n'
    opts+=$'\t\t\tprofile shortlived\n'
  else
    opts+=$'\t\t\t# 域名用 Let\'s Encrypt 默认的证书（90 天），由 Caddy 自动续期。\n'
  fi
  if [ "$STAGING" = 1 ]; then
    opts+=$'\t\t\t# 测试环境（ACME_STAGING=1）：浏览器会提示不受信任。\n'
    opts+=$'\t\t\tdir '"$STAGING_DIR_URL"$'\n'
  fi
  if [ "$HTTPS_PORT" != 443 ]; then
    opts+=$'\t\t\t# TLS-ALPN 验证固定连 443；不用 443 时只能走 80 端口的 HTTP 验证。\n'
    opts+=$'\t\t\tdisable_tlsalpn_challenge\n'
  fi
  local issuer=$'\t\tissuer acme {\n'"$opts"$'\t\t}'
  if [ "$MODE" = direct ]; then
    render_caddyfile_direct "$issuer"
    return
  fi

  cat <<EOF
# 由 deploy/install.sh 生成，每次安装整份覆盖，不要手工修改。
# 中转只原样转发 TCP，并在每条连接开头写一行 PROXY 头（来访 IP）；HTTPS 在这里解开，中转看不到明文。
{
	# 管理接口只走 unix socket，靠文件权限控制（默认的 localhost:2019 本机任何进程都能改 Caddy 的配置）。
	admin unix//run/caddy/admin.sock
	# 只在隧道地址上监听，局域网上不开 80/443。
	default_bind $TUNNEL_ADDR
	# 浏览器访问 IP 时不发 SNI，中转的公网 IP 也不在本机网卡上：没有 SNI 的握手按这个名字找证书。
	default_sni $PUBLIC_HOST

	# 用了 default_bind，servers 后面的地址必须和"绑定地址:端口"完全一致，否则整段不生效。
	servers $TUNNEL_ADDR:$HTTPS_PORT {
		listener_wrappers {
			# PROXY 头在 TLS 握手之前读。不写 allow 列表：写了的话，列表里的来源"有头就用、没头也放行"。
			# fallback_policy require：没带 PROXY 头的连接一律拒绝。能连到这里的只有中转（防火墙和 WireGuard 保证）。
			proxy_protocol {
				timeout 5s
				fallback_policy require
			}
			tls
		}
		# 中转只转发 TCP，用不上 HTTP/3。
		protocols h1 h2
		timeouts {
			read_header 10s
			idle 2m
		}
	}
	servers $TUNNEL_ADDR:80 {
		listener_wrappers {
			proxy_protocol {
				timeout 5s
				fallback_policy require
			}
		}
		protocols h1
		timeouts {
			read_header 10s
			idle 1m
		}
	}
}

$ORIGIN {
	tls {
$issuer
	}
	# 平台的接口只收小 JSON（它自己限 1 MiB）；这里再兜一层底，超过的直接回 413。
	request_body {
		max_size 10MB
	}
	encode zstd gzip
	header -Server
	# 来访 IP 显式写成连接的来源（PROXY 头里的地址），不采用访问者自带的 X-Forwarded-For。
	# 没有配置 trusted_proxies，{client_ip} 就是连接的来源。
	reverse_proxy $LOCAL_LISTEN {
		header_up X-Forwarded-For {client_ip}
	}
}

# 80 端口：证书的 HTTP 验证和跳转到 https。显式写出来：Caddy 自动生成的跳转服务器不继承 default_bind，
# 而且这样 80 端口上只认这个地址。
http://$PUBLIC_HOST {
	redir $ORIGIN{uri} permanent
}
EOF
}

# 直连接法的 Caddyfile：Caddy 听本机所有地址的 80 和 HTTPS 端口，连过来的就是访问者，不收 PROXY 头。
render_caddyfile_direct() {
  local issuer=$1 sni=''
  if [ "$HOST_KIND" = ip ]; then
    sni=$'\t# 浏览器访问 IP 时不发 SNI：没有 SNI 的握手按这个名字找证书。\n\tdefault_sni '"$PUBLIC_HOST"$'\n'
  fi
  cat <<EOF
# 由 deploy/install.sh 生成，每次安装整份覆盖，不要手工修改。
# 直连：这台服务器自己有公网地址，访问者直接连到这里的 Caddy，HTTPS 在这里解开；平台只听 $LOCAL_LISTEN。
{
	# 管理接口只走 unix socket，靠文件权限控制（默认的 localhost:2019 本机任何进程都能改 Caddy 的配置）。
	admin unix//run/caddy/admin.sock
$sni
	servers :$HTTPS_PORT {
		# 只开 TCP 上的 HTTP/1.1、HTTP/2：防火墙只放行 TCP，用不上 HTTP/3（UDP）。
		protocols h1 h2
		timeouts {
			read_header 10s
			idle 2m
		}
	}
	servers :80 {
		protocols h1
		timeouts {
			read_header 10s
			idle 1m
		}
	}
}

$ORIGIN {
	tls {
$issuer
	}
	# 平台的接口只收小 JSON（它自己限 1 MiB）；这里再兜一层底，超过的直接回 413。
	request_body {
		max_size 10MB
	}
	encode zstd gzip
	header -Server
	# 来访 IP 显式写成连接的来源，不采用访问者自带的 X-Forwarded-For。没有配置 trusted_proxies，{client_ip} 就是连接的来源。
	reverse_proxy $LOCAL_LISTEN {
		header_up X-Forwarded-For {client_ip}
	}
}

# 80 端口：证书的 HTTP 验证和跳转到 https。
http://$PUBLIC_HOST {
	redir $ORIGIN{uri} permanent
}
EOF
}

new_secret() { head -c 48 /dev/urandom | base64 -w0; }

# 首次安装：服务器密钥是单独的一步，在改动运行中的系统之前写进 arris.env。之后不管安装成没成功都不删它，重跑时原样沿用。
# 手册 8.0 的做法是先从密码管理器把密钥写进 arris.env，这里就不会生成。
ensure_secret_key() {
  if [ -f "$ENV_FILE" ]; then return 0; fi
  local key tmp
  key=$(new_secret) || die "生成服务器密钥失败。"
  (( ${#key} == 64 )) || die "生成服务器密钥失败。"
  tmp=$(mktemp "$ETC/.arris.env.XXXXXX")
  chmod 600 "$tmp"
  {
    printf '# 由 deploy/install.sh 生成。ARRIS_DATA_DIR、ARRIS_PUBLIC_ORIGIN、ARRIS_LISTEN、ARRIS_TRUSTED_PROXIES 四行\n'
    printf '# 每次安装按安装参数重写，其余的行原样保留。写法：一行一个「名字=值」，值不加引号、不含空格。\n'
    printf '# ARRIS_SECRET_KEY 是服务器密钥：离线另存一份，不要和数据库备份放在一起。\n'
    printf 'ARRIS_SECRET_KEY=%s\n' "$key"
  } >"$tmp" || { rm -f "$tmp"; die "写 $tmp 失败。"; }
  sync -- "$tmp" && mv -T "$tmp" "$ENV_FILE" && sync -- "$ETC" || die "写 $ENV_FILE 失败。"
  info "已生成服务器密钥，写在 $ENV_FILE（ARRIS_SECRET_KEY）。安装没成功时它也留着，重跑时沿用。"
}

# 生成新的 arris.env：原有的行（服务器密钥、手工加的设置、注释）原样保留，安装参数决定的四项按这次的参数重写。
render_env() {
  local out=$1 line key
  local -A want=([ARRIS_DATA_DIR]=$DATA [ARRIS_PUBLIC_ORIGIN]=$ORIGIN [ARRIS_LISTEN]=$LISTEN [ARRIS_TRUSTED_PROXIES]=$TRUSTED)
  local -A done_keys=()
  (
    umask 077
    while IFS= read -r line || [ -n "$line" ]; do
      key=${line%%=*}
      if [[ $line == *=* && -n ${want[$key]+x} ]]; then
        if [ -z "${done_keys[$key]+x}" ]; then
          printf '%s=%s\n' "$key" "${want[$key]}"
          done_keys[$key]=1
        fi
        continue
      fi
      printf '%s\n' "$line"
    done <"$ENV_FILE"
    for key in ARRIS_DATA_DIR ARRIS_PUBLIC_ORIGIN ARRIS_LISTEN ARRIS_TRUSTED_PROXIES; do
      if [ -z "${done_keys[$key]+x}" ]; then printf '%s=%s\n' "$key" "${want[$key]}"; fi
    done
  ) >"$out"
}

check_env() {  # check_env 文件：写法合约定，且有服务器密钥
  read_env_file "$1" || die "$1 的写法不合约定（见上一行）：改好再运行。"
  local key
  key=$(env_get ARRIS_SECRET_KEY) || die "$1 里没有 ARRIS_SECRET_KEY。数据库已经存在时，把原来的服务器密钥写回去（手册第 12 节）。"
  if (( ${#key} < 16 )); then die "$1 里的 ARRIS_SECRET_KEY 太短（至少 16 个字符）。"; fi
}

render_cli() {
  {
    cat <<'EOF'
#!/bin/bash
# 由 deploy/install.sh 生成，每次安装覆盖。
# 以服务用户 arris、只带 /etc/arris/arris.env 里的变量运行平台的维护命令，例如：
#   sudo arris-cli user list
#   sudo arris-cli db-check
# 和安装、升级、恢复数据库共用 /run/arris-db.lock：reset-encrypted 拿排他锁，别的拿共享锁，拿不到就不运行。
# 维护门禁 /etc/arris/db-maintenance 在的时候（换库没做完），只能运行 db-check、version。
set -euo pipefail
export LC_ALL=C.UTF-8
if [ "$(id -u)" != 0 ]; then
  echo "arris-cli 要用 root 运行（它要读 /etc/arris/arris.env）：sudo arris-cli $*" >&2
  exit 1
fi
umask 077
if [ -e /etc/arris/db-maintenance ]; then
  case ${1:-} in
    db-check | version | --version | -v | help | --help | -h) ;;
    *)
      echo "arris-cli：数据库正在维护（/etc/arris/db-maintenance，换库没做完），只能运行 db-check、version。见手册 12.1。" >&2
      exit 1
      ;;
  esac
fi
EOF
    declare -f read_env_file run_arris
    cat <<'EOF'
if [ ! -e /run/arris-db.lock ]; then (umask 077 && : >>/run/arris-db.lock); fi
exec 9</run/arris-db.lock
case ${1:-} in
  reset-encrypted) mode=-x ;;
  *) mode=-s ;;
esac
if ! /usr/bin/flock -n "$mode" 9; then
  echo "arris-cli：安装、升级、数据库恢复、每日备份或者另一个维护命令正在进行，等它结束再运行。" >&2
  exit 1
fi
run_arris /etc/arris/arris.env /opt/arris/current/arris "$@"
EOF
  } >"$1"
}

render_health_conf() {
  {
    printf '# 由 deploy/install.sh 生成，每次安装覆盖。告警地址、阈值写在 /etc/arris/alert.env（不会被覆盖）。\n'
    printf 'MODE=%s\n' "$MODE"
    printf 'LOCAL_URL=http://%s/api/health\n' "$LISTEN"
    printf 'PUBLIC_URL=%s/api/health\n' "$ORIGIN"
    printf 'TLS_ADDR=%s:%s\n' "$PUBLIC_HOST" "$HTTPS_PORT"
    # 直连没有隧道：健康检查不查 WireGuard。
    if [ "$MODE" = relay ]; then printf 'WG_INTERFACE=wg0\n'; fi
    printf 'ACME_STAGING=%s\n' "$STAGING"
  } >"$1"
}

INSTALLED_AT=''

# write_install_conf 状态：成功返回 0；写、落盘、改名任何一步失败返回 1（调用方必须检查）。
write_install_conf() {
  local tmp
  tmp=$(mktemp "$ETC/.install.conf.XXXXXX") || return 1
  if ! {
    printf '# 由 deploy/install.sh 维护：upgrade、verify 按这里的参数运行。不要手工修改。\n'
    printf '# STATE：platform-switched 平台已换成 VERSION，还没做公网验收；public-verified 公网 HTTPS 用正式证书验收通过；\n'
    printf '#        public-staging 测试证书下经公网访问正常；public-unverified 公网 HTTPS 没有验收通过。\n'
    printf 'MODE=%s\n' "$MODE"
    printf 'ARG1=%s\n' "${ARGS[0]}"
    printf 'ARG2=%s\n' "${ARGS[1]}"
    printf 'ARG3=%s\n' "${ARGS[2]-}"
    printf 'ACME_STAGING=%s\n' "$STAGING"
    printf 'VERSION=%s\n' "$NEW_VERSION"
    printf 'PREVIOUS_VERSION=%s\n' "$OLD_VERSION"
    printf 'INSTALLED_AT=%s\n' "$INSTALLED_AT"
    printf 'STATE=%s\n' "$1"
    printf 'STATE_AT=%s\n' "$(date -Iseconds)"
  } >"$tmp"; then
    rm -f "$tmp"
    return 1
  fi
  if ! { chmod 644 "$tmp" && sync -- "$tmp" && mv -fT "$tmp" "$CONF_FILE" && sync -- "$ETC"; }; then
    rm -f "$tmp"
    return 1
  fi
}

# ---------------------------------------------------------------------------
# 检查环境
# ---------------------------------------------------------------------------

PKG='' NEW_VERSION='' NEW_RELEASE='' OLD_TARGET='' OLD_VERSION='' WAS_ACTIVE=0 PRE_BACKUP=''
STAGE='' TMP_RELEASE='' PHASE=prepare KEEP_STAGE=0 FIRST_INSTALL=0 CROSS_SCHEMA=0 GATE_RESTORED=0

preflight() {
  [ "$(id -u)" = 0 ] || die "请用 root 运行：sudo bash $0 …"
  if ! command -v systemctl >/dev/null || [ ! -d /run/systemd/system ]; then
    die "这台机器没有在用 systemd，脚本只支持 systemd。"
  fi
  # 只装在核对过的系统上：单元文件里的加固项（ProtectProc 等，要 systemd 247 以上）和这里用到的 coreutils、iproute2、nftables、
  # curl 的写法，这三个系统都支持。别的系统不装：systemd 不认识的加固项只记一行警告就跳过，服务照样起来，却少了一层保护。
  local id='' ver=''
  if [ -r /etc/os-release ]; then
    id=$(sed -n 's/^ID=//p' /etc/os-release | tr -d '"')
    ver=$(sed -n 's/^VERSION_ID=//p' /etc/os-release | tr -d '"')
  fi
  case $id-$ver in
    debian-12 | debian-13 | ubuntu-24.04) ;;
    *) die "这个脚本支持 Debian 12、Debian 13、Ubuntu 24.04（x86-64，systemd），这台机器是 ${id:-未知} ${ver:-未知}。" ;;
  esac
  local c
  for c in curl ip ss flock sha256sum cmp od base64 timeout df find stat readlink mktemp nft dpkg-query journalctl sync; do
    command -v "$c" >/dev/null || die "缺少命令 $c。先装：sudo apt install curl iproute2 util-linux coreutils diffutils findutils nftables"
  done
  [ -x /usr/sbin/runuser ] || die "缺少 /usr/sbin/runuser（util-linux）。"
  if [ "$(uname -m)" != x86_64 ]; then die "发布包是 linux/amd64 的，这台机器是 $(uname -m)。"; fi
  if [ "$(timedatectl show -p NTPSynchronized --value 2>/dev/null || true)" != yes ]; then
    warn "系统时钟没有显示已同步（timedatectl）。动态验证码和证书都依赖准确的时间：检查 systemd-timesyncd 或 chrony。"
  fi
}

# 先拿锁，再读任何状态（install.conf、current、门禁、数据库）。描述符只读打开。
lock() {
  if [ ! -e "$LOCK" ]; then (umask 077 && : >>"$LOCK") || die "建不了锁文件 $LOCK。"; fi
  exec 9<"$LOCK"
  flock -n -x 9 || die "数据库正被别的命令使用（每日备份、arris-cli，或者另一个安装、恢复）：等它结束再运行。"
}

# trusted_path 路径：它和所有上级目录都归 root、组和其他人不可写、不是符号链接。
trusted_path() {
  local p=$1 st
  while :; do
    if [ -L "$p" ]; then return 1; fi
    st=$(stat -c '%u %a' -- "$p") || return 1
    [ "${st%% *}" = 0 ] || return 1
    (( (8#${st#* } & 8#022) == 0 )) || return 1
    if [ "$p" = / ]; then return 0; fi
    p=$(dirname -- "$p")
  done
}

find_package() {
  local here bad
  here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
  PKG=$(cd "$here/.." && pwd -P)
  trusted_path "$PKG" ||
    die "包要解在 root 私有的目录里（路径上每一级都归 root、别人不可写），见手册第 3 节。现在在 $PKG。"
  [ -f "$PKG/arris" ] || die "在 $PKG 下没找到可执行文件 arris：先解开发布包，再运行解出来的 deploy/install.sh。"
  [ -f "$PKG/VERSION" ] || die "在 $PKG 下没找到 VERSION 文件：包不完整，重新解开或重新出包。"
  NEW_VERSION=$(head -n1 "$PKG/VERSION" | tr -d '\r\n ')
  [[ $NEW_VERSION =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$ ]] || die "VERSION 文件的内容不对：「$NEW_VERSION」。"
  local f
  for f in deploy/install.sh deploy/arris.service deploy/caddy/10-arris-hardening.conf deploy/caddy/20-arris-relay.conf \
    deploy/vm/arris-health.sh deploy/vm/arris-health.service deploy/vm/arris-health.timer \
    deploy/vm/arris-backup.sh deploy/vm/arris-backup.service deploy/vm/arris-backup.timer \
    deploy/vm/alert.env.example deploy/vm/backup.env.example; do
    [ -f "$PKG/$f" ] || die "包里缺少 $f：包不完整，重新解开或重新出包。"
  done
  # 只应该有归 root、别人不可写的普通文件和目录（防止复制时指到系统文件上，或者被别人改过）。
  bad=$(find "$PKG" \( \( ! -type f ! -type d \) -o ! -user 0 -o -perm /022 \) -print -quit) ||
    die "检查 $PKG 里的文件失败。"
  [ -z "$bad" ] || die "包里有不归 root、别人可写或者不是普通文件的东西：$bad。按手册第 3 节用 root 重新解开。"
  # ELF 头：7f 45 4c 46、64 位（第 5 字节 02）、x86-64（第 19–20 字节 3e 00）。
  local head
  head=$(od -An -v -tx1 -N20 "$PKG/arris" | tr -d ' \n')
  if [ "${head:0:10}" != 7f454c4602 ] || [ "${head:36:4}" != 3e00 ]; then
    die "$PKG/arris 不是 linux/amd64 的可执行文件。"
  fi
}

check_caddy() {
  [ -x "$CADDY" ] || die "没找到 $CADDY。按手册 4.2 用 Caddy 官方的 apt 源安装（系统源里的 caddy 太旧）。"
  local out v owner frag
  out=$("$CADDY" version 2>/dev/null) || die "运行 caddy version 失败。"
  v=${out%%[[:space:]]*}
  v=${v#v}
  # 只接受正式版 x.y.z：带 -beta、-rc 之类后缀的不收。
  [[ $v =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]] || die "Caddy 的版本「$v」不是正式版：按手册 4.2 装官方源的稳定版。"
  local -a have=("${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}")
  [[ $CADDY_MIN =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]]
  local -a need=("${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}")
  local i newer=1
  for i in 0 1 2; do
    if (( 10#${have[i]} > 10#${need[i]} )); then break; fi
    if (( 10#${have[i]} < 10#${need[i]} )); then newer=0; break; fi
  done
  [ "$newer" = 1 ] || die "Caddy $v 太旧，至少要 $CADDY_MIN：按手册 4.2 换成官方源的版本。"
  owner=$(dpkg-query -S "$CADDY" 2>/dev/null | cut -d: -f1) || true
  [ "$owner" = caddy ] || die "$CADDY 不是 caddy 这个 deb 包装的：按手册 4.2 用官方 apt 源安装。"
  frag=$(systemctl show -p FragmentPath --value caddy.service 2>/dev/null || true)
  case $frag in
    /usr/lib/systemd/system/caddy.service | /lib/systemd/system/caddy.service) ;;
    '') die "没找到 caddy.service：按手册 4.2 安装 Caddy。" ;;
    *) die "caddy.service 用的是 $frag，不是官方包自带的那份。这个脚本只在官方单元上叠加加固设置：先把它移走（sudo mv $frag /root/），再运行。" ;;
  esac
  info "Caddy $v"
}

check_tunnel() {
  command -v wg >/dev/null || die "缺少命令 wg。先装：sudo apt install wireguard-tools"
  local addrs
  addrs=$(ip -o -4 addr show dev wg0 2>/dev/null | awk '{ split($4, a, "/"); print a[1] }' || true)
  [ -n "$addrs" ] || die "没找到 WireGuard 接口 wg0：先按 deploy/RELAY.md 第 6 节运行 deploy/vm/setup-wireguard.sh 接通隧道。"
  if ! grep -Fxq "$TUNNEL_ADDR" <<<"$addrs"; then
    die "wg0 上的地址是 $(tr '\n' ' ' <<<"$addrs")，不是 $TUNNEL_ADDR：核对命令里的本机隧道地址。"
  fi
  systemctl is-enabled -q wg-quick@wg0 2>/dev/null || die "wg-quick@wg0 没有设成开机启动：sudo systemctl enable wg-quick@wg0"
  local hs now
  hs=$(wg show wg0 latest-handshakes 2>/dev/null | awk 'NR == 1 { print $2 }' || true)
  now=$(date +%s)
  if [ -z "$hs" ] || [ "$hs" = 0 ] || (( now - hs > 180 )); then
    warn "隧道最近 3 分钟没有握手：证书要等隧道通了才签得下来，公网验收会不通过。"
  fi
}

# 中转接法里平台机器的防火墙（deploy/RELAY.md 第 7 节）必须先装好：局域网上的机器能不能连到隧道地址，取决于它。
# 这里只核对加载着的规则的样子（挂在 input、默认拒绝、有一条只给 wg0 的 HTTPS 放行）和开机加载；
# 实际挡不挡得住要按 deploy/RELAY.md 第 15 节第 8 步从局域网实测。
check_vm_firewall() {
  local chain
  chain=$(nft list chain inet arris input 2>/dev/null) ||
    die "没找到这台机器的防火墙（nftables 的 inet arris 表）：先按 deploy/RELAY.md 第 7 节装好。"
  grep -q 'hook input' <<<"$chain" || die "inet arris 表的 input 链没有挂在 input 上：按 deploy/RELAY.md 第 7 节重新装。"
  grep -q 'policy drop' <<<"$chain" || die "inet arris 表的 input 链不是默认拒绝（policy drop）：按 deploy/RELAY.md 第 7 节重新装。"
  grep -Eq "iifname \"wg0\".*tcp dport .*\\b$HTTPS_PORT\\b" <<<"$chain" ||
    die "inet arris 表里没有只给 wg0 放行 TCP $HTTPS_PORT 的规则：核对 /etc/nftables.d/arris.nft 的 arris_https_port（deploy/RELAY.md 第 7 节）。"
  systemctl is-enabled -q nftables 2>/dev/null || die "nftables 没有设成开机加载，重启后防火墙就没了：按 deploy/RELAY.md 第 7 节第 5 步。"
}

# 直连接法的防火墙（手册第 5 节，模板 deploy/direct/nftables.conf）也要先装好：这台服务器整个在公网上。
# 只核对加载着的规则的样子（挂在 input、默认拒绝、放行 TCP 80 和 HTTPS 端口）和开机加载。
check_direct_firewall() {
  local chain p
  chain=$(nft list chain inet arris input 2>/dev/null) ||
    die "没找到这台服务器的防火墙（nftables 的 inet arris 表）：先按手册第 5 节装好（模板 deploy/direct/nftables.conf）。"
  grep -q 'hook input' <<<"$chain" || die "inet arris 表的 input 链没有挂在 input 上：按手册第 5 节重新装。"
  grep -q 'policy drop' <<<"$chain" || die "inet arris 表的 input 链不是默认拒绝（policy drop）：按手册第 5 节重新装。"
  for p in 80 "$HTTPS_PORT"; do
    grep -Eq "tcp dport .*\\b$p\\b.*accept" <<<"$chain" ||
      die "inet arris 表里没有放行 TCP $p 的规则：核对 /etc/nftables.d/arris.nft 的 arris_https_port（手册第 5 节）。"
  done
  systemctl is-enabled -q nftables 2>/dev/null || die "nftables 没有设成开机加载，重启后防火墙就没了：按手册第 5 节。"
}

# 域名要在 DNS 里解析到这台服务器，Let's Encrypt 才签得下来。这里只看解析不解析得出来（解到哪是不是这台，从本机看不准：
# 云服务器的公网 IP 多半不在网卡上），解析不出来只提醒。
check_direct_dns() {
  if [ "$HOST_KIND" != domain ]; then return 0; fi
  local addrs
  addrs=$(getent ahosts "$PUBLIC_HOST" 2>/dev/null | awk '{ print $1 }' | sort -u | tr '\n' ' ' || true)
  if [ -z "$addrs" ]; then
    warn "域名 $PUBLIC_HOST 现在解析不出地址：在 DNS 里给它加一条指向这台服务器公网 IP 的 A 记录，证书才签得下来。"
  else
    info "$PUBLIC_HOST 解析到：$addrs"
  fi
}

# port_users 端口：在这个端口上监听的进程名（去重），一行一个；有监听却看不出是哪个进程时输出「?」。
port_users() {
  local out
  out=$(ss -Hltnp) || return 1
  awk -v suffix=":$1" '
    substr($4, length($4) - length(suffix) + 1) == suffix {
      s = $0; n = 0
      while (match(s, /\("[^"]+"/)) { print substr(s, RSTART + 2, RLENGTH - 3); s = substr(s, RSTART + RLENGTH); n++ }
      if (n == 0) print "?"
    }' <<<"$out" | sort -u
}

check_port() {  # check_port 端口 允许的进程名…
  local port=$1 names name
  shift
  names=$(port_users "$port") || die "运行 ss 失败，判断不了端口 $port 有没有被占用。"
  while IFS= read -r name; do
    if [ -z "$name" ]; then continue; fi
    if [ "$name" = '?' ]; then die "端口 $port 上有监听，但看不出是哪个程序：sudo ss -ltnp 'sport = :$port'"; fi
    case " $* " in
      *" $name "*) ;;
      *) die "端口 $port 已经被 $name 占用：先停掉它（sudo systemctl disable --now 它的服务）再安装。" ;;
    esac
  done <<<"$names"
}

ensure_user_and_dirs() {
  local pw
  if pw=$(getent passwd arris); then
    local uid home
    uid=$(cut -d: -f3 <<<"$pw") home=$(cut -d: -f6 <<<"$pw")
    if (( uid >= 1000 )) || [ "$home" != "$DATA" ]; then
      die "已经有一个叫 arris 的用户（uid $uid，家目录 $home），不像是这个脚本建的系统用户：先查明它是谁。"
    fi
  else
    useradd --system --home-dir "$DATA" --no-create-home --shell /usr/sbin/nologin arris
  fi
  if [ -e "$DATA" ] && [ "$(stat -c %U "$DATA")" != arris ]; then
    die "$DATA 已经存在、不归 arris：先查明它是什么。"
  fi
  install -d -m 700 -o arris -g arris "$DATA"
  install -d -m 755 -o root -g root "$APP" "$RELEASES"
  install -d -m 700 -o root -g root "$ETC"
}

# 这台机器装没装过：current、install.conf、首次安装记录、数据库四样一起看。装过的机器不能当新机重新建库。
classify_machine() {
  OLD_TARGET=$(readlink -e "$APP/current" 2>/dev/null || true)
  if [ -n "$OLD_TARGET" ]; then
    if [ -f "$OLD_TARGET/VERSION" ]; then OLD_VERSION=$(head -n1 "$OLD_TARGET/VERSION" | tr -d '\r\n '); fi
    FIRST_INSTALL=0
    return 0
  fi
  if [ -e "$CONF_FILE" ]; then
    die "$CONF_FILE 记着这台机器装过（$(sed -n 's/^VERSION=//p' "$CONF_FILE")），$APP/current 却不见了：不当成新机。先查明（手册第 14 节）。"
  fi
  if [ -e "$DB" ] && [ ! -e "$FIRST_MARK" ]; then
    die "数据库 $DB 已经存在，这台机器却没有安装记录：不当成新机。在恢复的话按手册 12.2 先安装、再 restore-db；先查明它是哪来的。"
  fi
  FIRST_INSTALL=1
}

# ---------------------------------------------------------------------------
# 改动系统：每个文件改之前留底，失败时照原样放回
# ---------------------------------------------------------------------------

declare -A SAVED=()
declare -a SAVED_ORDER=()

remember() {
  local p=$1 copy
  if [ -n "${SAVED[$p]+x}" ]; then return 0; fi
  if [ -e "$p" ] || [ -L "$p" ]; then
    copy="$STAGE/saved/${#SAVED_ORDER[@]}"
    cp -a -- "$p" "$copy"
    SAVED[$p]=$copy
  else
    SAVED[$p]=
  fi
  SAVED_ORDER+=("$p")
}

# 每一步都检查；放不回去的列出来，返回非 0。
restore_files() {
  local p rc=0
  for p in "${SAVED_ORDER[@]}"; do
    if [ -n "${SAVED[$p]}" ]; then
      # -T：目标是指向目录的符号链接（/opt/arris/current）时替换链接本身，而不是放进那个目录里。
      rm -rf -- "$p.arris-restore"
      if ! { cp -a -- "${SAVED[$p]}" "$p.arris-restore" && mv -Tf -- "$p.arris-restore" "$p"; }; then
        warn "没能放回 $p（原件在 ${SAVED[$p]}）。"
        rc=1
      fi
    elif ! rm -f -- "$p"; then
      warn "没能删掉 $p。"
      rc=1
    fi
  done
  return "$rc"
}

# 放回原件的命令：拿着维护锁、一条失败就停（sh -e）。cp 加 -T --remove-destination：current 是指向目录的链接，
# 要替换链接本身，不能复制进那个目录里。
saved_commands() {
  local p
  printf "    sudo flock -n -x %s sh -ec '\n" "$LOCK"
  for p in "${SAVED_ORDER[@]}"; do
    if [ -n "${SAVED[$p]}" ]; then
      printf '      cp -a -T --remove-destination %s %s\n' "${SAVED[$p]}" "$p"
    else
      printf '      rm -f %s\n' "$p"
    fi
  done
  printf "      systemctl daemon-reload'; echo \"退出码 \$?\"\n"
}

forget_saved() {
  SAVED=()
  SAVED_ORDER=()
}

# put_file 源 目标 权限：先写到同目录的临时文件再改名，读的一方不会读到写了一半的文件。
put_file() {
  local src=$1 dst=$2 mode=$3 tmp
  remember "$dst"
  tmp=$(mktemp "$(dirname "$dst")/.$(basename "$dst").XXXXXX")
  cat "$src" >"$tmp"
  chown root:root "$tmp"
  chmod "$mode" "$tmp"
  mv -Tf "$tmp" "$dst"
}

switch_current() {
  local tmp="$APP/.current.$$"
  ln -sfn "$1" "$tmp"
  mv -Tf "$tmp" "$APP/current"
}

tree_manifest() {
  (cd "$1" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum)
}

normalize_tree() {
  local dir=$1
  chown -R root:root "$dir"
  find "$dir" -type d -exec chmod 755 {} +
  find "$dir" -type f -exec chmod 644 {} +
  find "$dir" -type f -name '*.sh' -exec chmod 755 {} +
  chmod 755 "$dir/arris"
}

# check_clients 版本目录：成员下载的命令行工具（clients/，平台从版本目录里读、提供下载）。带了就逐项核对，对不上就停下——
# 平台宁可不给，也不能给错的；这时正在运行的平台还没动。旧版本的包没有 clients/，不算错（平台会说这一版没有带命令行工具）。
readonly -a ARRISCTL_FILES=(arrisctl-darwin-amd64 arrisctl-darwin-arm64 arrisctl-linux-amd64 arrisctl-windows-amd64.exe)
check_clients() {
  local dir=$1/clients f names want
  if [ ! -e "$dir" ] && [ ! -L "$dir" ]; then
    info "这一版没有带命令行工具（clients/）。"
    return 0
  fi
  if [ -L "$dir" ] || [ ! -d "$dir" ]; then die "$dir 不是目录。包不对，重新出包。"; fi
  [ "$(stat -c '%u %a' "$dir")" = "0 755" ] || die "$dir 的属主或权限不对（应为 root、755）。"
  # 目录里只有这四个程序和 SHA256SUMS、VERSION，都是归 root、644 的普通文件
  want=$(printf '%s\n' "${ARRISCTL_FILES[@]}" SHA256SUMS VERSION | LC_ALL=C sort)
  names=$(find "$dir" -mindepth 1 -maxdepth 1 -printf '%f\n' | LC_ALL=C sort) || die "列不出 $dir 里的文件。"
  [ "$names" = "$want" ] || die "$dir 里的文件不对：应该正好是 $(tr '\n' ' ' <<<"$want")；实际是 $(tr '\n' ' ' <<<"$names")。包不对，重新出包。"
  for f in "${ARRISCTL_FILES[@]}" SHA256SUMS VERSION; do
    if [ -L "$dir/$f" ] || [ ! -f "$dir/$f" ]; then die "$dir/$f 不是普通文件。"; fi
    [ "$(stat -c '%u %a' "$dir/$f")" = "0 644" ] || die "$dir/$f 的属主或权限不对（应为 root、644）。"
  done
  [ "$(head -n1 "$dir/VERSION" | tr -d '\r\n ')" = "$NEW_VERSION" ] ||
    die "$dir/VERSION 和这一版（$NEW_VERSION）对不上。包不对，重新出包。"
  # SHA256SUMS 正好列这四个，每个都对得上
  [ "$(cut -d' ' -f3- "$dir/SHA256SUMS" | LC_ALL=C sort)" = "$(printf '%s\n' "${ARRISCTL_FILES[@]}" | LC_ALL=C sort)" ] ||
    die "$dir/SHA256SUMS 列的文件不对。包不对，重新出包。"
  (cd "$dir" && sha256sum -c --strict --quiet SHA256SUMS) >/dev/null 2>&1 ||
    die "$dir 里的命令行工具和 SHA256SUMS 对不上：包被改过或者不完整，重新解开或重新出包。"
  info "命令行工具：4 个，SHA256SUMS 已核对（$dir）。"
}

install_release() {
  local target="$RELEASES/$NEW_VERSION" same=0 a b
  if [ "$PKG" != "$target" ] && [ -d "$target" ]; then
    a=$(tree_manifest "$PKG") || die "读不了 $PKG 里的文件。"
    b=$(tree_manifest "$target") || die "读不了 $target 里的文件。"
    if [ -n "$a" ] && [ "$a" = "$b" ]; then same=1; fi
  fi
  if [ "$PKG" = "$target" ]; then
    normalize_tree "$target"
  elif [ "$same" = 1 ]; then
    info "$target 已经是这个版本，直接用。"
    touch "$target"
  else
    if [ -e "$target" ]; then
      target="$RELEASES/$NEW_VERSION-$(date +%Y%m%d%H%M%S)"
      [ ! -e "$target" ] || die "$target 已经存在：过一秒再运行。"
    fi
    TMP_RELEASE=$(mktemp -d "$RELEASES/.incoming.XXXXXX")
    cp -R "$PKG/." "$TMP_RELEASE/"
    normalize_tree "$TMP_RELEASE"
    mv -T "$TMP_RELEASE" "$target"
    TMP_RELEASE=''
  fi
  NEW_RELEASE=$target
  local out
  out=$(as_arris "$NEW_RELEASE/arris" version 2>&1) || die "新版本的程序运行不了：$out"
  if [ "$out" != "arris $NEW_VERSION" ]; then
    die "程序自己报的版本（$out）和包里的 VERSION（$NEW_VERSION）对不上：包被改过？重新出包。"
  fi
  info "新版本：$NEW_VERSION（$NEW_RELEASE）"
  check_clients "$NEW_RELEASE"
}

# 改动之前，用新版本的程序和新的 arris.env 检查正在用的库：新版本能接手它才往下走。
precheck_db() {
  local rc=0 re='schema=([0-9]+) app_schema=([0-9]+)'
  db_check "$STAGE/arris.env" "$NEW_RELEASE/arris" || rc=$?
  case $rc in
    0)
      info "数据库：$DBCHECK_LINE"
      if [[ $DBCHECK_LINE =~ $re ]] && (( BASH_REMATCH[1] < BASH_REMATCH[2] )); then
        CROSS_SCHEMA=1
        info "新版本会把库的结构从 ${BASH_REMATCH[1]} 升到 ${BASH_REMATCH[2]}：升级前的备份单独保留（pre-migrate-*）。"
      fi
      ;;
    2)
      if [ "$FIRST_INSTALL" = 1 ]; then
        info "数据库：还没有，启动前在临时目录里新建、检查好再放上去。"
      else
        die "已经装过（$OLD_TARGET），数据库 $DB 却不存在。脚本不会新建空库：从备份恢复见手册第 12 节。"
      fi
      ;;
    3) die "数据库 $DB 没通过检查：$DBCHECK_OUT。什么都没有改；从备份恢复见手册第 12 节。" ;;
    4) die "数据库的结构版本比 $NEW_VERSION 新（$DBCHECK_OUT）：这是跨结构回退，按手册 11.3 做。什么都没有改。" ;;
    5) die "$ENV_FILE 里的服务器密钥和数据库对不上：$DBCHECK_OUT。什么都没有改；见手册第 14 节。" ;;
    *) die "数据库检查没能完成（arris db-check 退出码 $rc）：$DBCHECK_OUT。什么都没有改。" ;;
  esac
}

# 升级前备份要的空间：库加上 -wal，再留 64 MiB。
check_space() {
  [ -e "$DB" ] || return 0
  local need avail
  need=$(( $(stat -c %s "$DB") + $( [ -e "$DB-wal" ] && stat -c %s "$DB-wal" || echo 0 ) + 64 * 1024 * 1024 ))
  avail=$(df -B1 --output=avail "$DATA" | tail -n 1 | tr -d ' ') || die "读不出 $DATA 所在磁盘的剩余空间。"
  [[ $avail =~ ^[0-9]+$ ]] || die "读不出 $DATA 所在磁盘的剩余空间。"
  (( avail >= need )) || die "$DATA 所在的磁盘只剩 $((avail / 1048576)) MiB，升级前备份至少要 $((need / 1048576)) MiB。什么都没有改。"
}

arris_pids() {
  find /proc -mindepth 1 -maxdepth 1 -type d -name '[0-9]*' -user arris -printf '%f ' 2>/dev/null || true
}

# db_holders 库文件：开着这个库文件组（主文件、-wal、-shm、-journal）的进程号，不管是哪个用户的进程。
db_holders() {
  find /proc -mindepth 3 -maxdepth 3 -path '/proc/[0-9]*/fd/*' -lname "$1*" -printf '%h\n' 2>/dev/null |
    cut -d/ -f3 | sort -u | tr '\n' ' ' || true
}

# stop_arris 库文件：停服务，并等到没有以 arris 运行的进程、也没有任何进程开着库文件。第一次安装时还没有这个单元，不用停。
stop_arris() {
  if [ "$(systemctl show -p LoadState --value arris 2>/dev/null)" = loaded ]; then
    systemctl stop arris || return 1
  fi
  local _
  for _ in $(seq 1 30); do
    if [ -z "$(arris_pids)" ] && [ -z "$(db_holders "$1")" ]; then return 0; fi
    sleep 0.5
  done
  return 1
}

# 写临时名 → db-check → 改成正式名；对 backups/ 的读写都以 arris 的身份做。要改库结构的升级，备份叫 pre-migrate-*，
# 不被自动清理（它是回到旧版本的唯一退路）。
backup_before_switch() {
  [ -e "$DB" ] || return 0
  local bin=$NEW_RELEASE/arris envf=$STAGE/arris.env
  if [ -n "$OLD_TARGET" ] && [ -x "$OLD_TARGET/arris" ]; then bin=$OLD_TARGET/arris envf=$ENV_FILE; fi
  local kind=pre-upgrade name tmp rc=0
  if [ "$CROSS_SCHEMA" = 1 ]; then kind=pre-migrate; fi
  name="$kind-$(date +%Y%m%d-%H%M%S)-from-${OLD_VERSION:-none}-to-$NEW_VERSION.db"
  tmp="$BACKUPS/.partial-$name"
  say "备份数据库（升级前）"
  as_arris mkdir -p "$BACKUPS" || die "建不了 $BACKUPS。"
  if ! run_arris "$envf" "$bin" backup "$tmp"; then
    as_arris rm -f "$tmp" || true
    die "升级前备份数据库没有成功（原因见上面）。"
  fi
  db_check "$STAGE/arris.env" "$NEW_RELEASE/arris" "$tmp" || rc=$?
  if [ "$rc" != 0 ]; then
    as_arris rm -f "$tmp" || true
    die "升级前的备份没通过检查（db-check 退出码 $rc，$(db_check_reason "$rc")）：$DBCHECK_OUT"
  fi
  as_arris sync -- "$tmp" && as_arris mv -T "$tmp" "$BACKUPS/$name" && as_arris sync -- "$BACKUPS" ||
    die "没能把备份改成正式的文件名（$tmp）。"
  PRE_BACKUP=$BACKUPS/$name
  info "$PRE_BACKUP（$DBCHECK_LINE）"
}

# 首次安装建库：在数据目录里的临时目录里 init、db-check，通过了再把库文件组改名放到数据目录。
# 失败时临时目录整个删掉：数据目录里不会留下半成品（结构版本 0 的文件）。上次被杀留下的临时目录这里先清掉。
init_first_db() {
  local tmpd envf rc=0 f
  as_arris find "$DATA" -mindepth 1 -maxdepth 1 -type d -name '.init.*' -exec rm -rf -- {} + ||
    die "清不掉 $DATA 里上次留下的 .init.* 临时目录。"
  tmpd=$(as_arris mktemp -d "$DATA/.init.XXXXXX") || die "在 $DATA 里建不了临时目录。"
  envf=$STAGE/init.env
  { grep -v '^ARRIS_DATA_DIR=' "$ENV_FILE" && printf 'ARRIS_DATA_DIR=%s\n' "$tmpd"; } >"$envf" || die "写 $envf 失败。"
  say "建库（arris init，先建在 $tmpd）"
  if ! run_arris "$envf" "$NEW_RELEASE/arris" init; then
    as_arris rm -rf -- "$tmpd" || true
    die "arris init 没有成功（原因见上面），临时目录已删掉。"
  fi
  db_check "$envf" "$NEW_RELEASE/arris" "$tmpd/arris.db" || rc=$?
  if [ "$rc" != 0 ]; then
    as_arris rm -rf -- "$tmpd" || true
    die "arris init 建出来的库没通过检查（db-check 退出码 $rc，$(db_check_reason "$rc")）：$DBCHECK_OUT"
  fi
  [ ! -e "$DB" ] || die "$DB 在建库的过程中出现了：先查明。"
  # 没有 arris.db 却有它的日志文件：只能是上次放到一半留下的，留着会被当成新库的日志。挪进临时目录一起删掉。
  for f in arris.db-wal arris.db-shm arris.db-journal; do
    if as_arris test -e "$DATA/$f"; then
      as_arris mv -T "$DATA/$f" "$tmpd/stale-$f" || die "清不掉 $DATA/$f。"
    fi
  done
  # 日志文件先放、主文件最后放：中途失败时数据目录里没有 arris.db，重跑会从头再建。
  for f in arris.db-wal arris.db-shm arris.db-journal arris.db; do
    if as_arris test -e "$tmpd/$f"; then
      as_arris mv -T "$tmpd/$f" "$DATA/$f" || die "没能把 $tmpd/$f 放到 $DATA。"
    fi
  done
  as_arris sync -- "$DATA" || true
  as_arris rm -rf -- "$tmpd" || true
  info "$DBCHECK_LINE"
}

# health_ok 地址：本机健康检查回答 200（不接受跳转），回答里有 "ok":true。
health_ok() {
  local out
  out=$(curl -sS --max-time 3 --max-redirs 0 -o - -w '\n%{http_code}' "http://$1/api/health" 2>/dev/null) || return 1
  [ "${out##*$'\n'}" = 200 ] && [[ ${out%$'\n'*} == *'"ok":true'* ]]
}

# listening_pid 地址 进程号：在这个地址上监听的就是这个进程（不是别的占着端口的程序）。
listening_pid() {
  ss -Hltnp 2>/dev/null | awk -v a="$1" -v p="pid=$2," '$4 == a && index($0, p) { found = 1 } END { exit !found }'
}

# wait_arris 地址 秒数：等 arris 回答健康检查，确认回答的是它自己、几秒后还活着（没有起来又崩掉）。
wait_arris() {
  local listen=$1 limit=$2 deadline pid
  deadline=$((SECONDS + limit))
  while (( SECONDS < deadline )); do
    if systemctl is-active -q arris && health_ok "$listen"; then
      pid=$(systemctl show -p MainPID --value arris)
      if [ "$pid" != 0 ] && listening_pid "$listen" "$pid"; then
        sleep 3
        if [ "$(systemctl show -p MainPID --value arris)" = "$pid" ] && systemctl is-active -q arris && health_ok "$listen"; then
          return 0
        fi
      fi
    fi
    sleep 1
  done
  return 1
}

show_journal() {  # show_journal 单元 起始时间（Unix 秒）
  echo "---- journalctl -u $1（最近的日志）----" >&2
  journalctl -u "$1" --since "@$2" -n 40 --no-pager -o cat >&2 || true
  echo "----" >&2
}

old_listen() {
  local l=''
  if read_env_file "$ENV_FILE" 2>/dev/null; then l=$(env_get ARRIS_LISTEN || true); fi
  printf '%s' "${l:-$LOCAL_LISTEN}"
}

# 新版本没起来（或者中途出错）：放回原来的文件、链接和配置，用旧配置探测旧版本。数据库一律不动。
ROLLBACK_REASON='安装中途出错' ROLLBACK_EXIT=$EXIT_FAIL
rollback_arris() {
  set +e
  PHASE=rollback
  ROLLBACK_EXIT=$EXIT_FAIL
  warn "${ROLLBACK_REASON}：放回安装前的文件、链接和配置（不动数据库）……"
  if ! stop_arris "$DB"; then
    KEEP_STAGE=1
    ROLLBACK_EXIT=$EXIT_MANUAL
    {
      printf '错误：停不下新版本，或者还有进程开着数据库（arris 的进程：%s；开着库的进程：%s）。文件还没有放回去。\n' "$(arris_pids)" "$(db_holders "$DB")"
      printf '  查明、停掉这些进程以后，放回安装前的文件（拿着维护锁，一条失败就停）：\n'
      saved_commands
      printf '  然后 sudo arris-cli db-check; echo "退出码 $?"，0 再 sudo systemctl start arris。\n'
    } >&2
    return 0
  fi
  # 首次安装：先停用再删单元文件，不然 multi-user.target.wants 里会留一个指向空处的链接。
  if [ "$FIRST_INSTALL" = 1 ]; then systemctl disable -q arris >/dev/null 2>&1; fi
  local ok=1
  restore_files || ok=0
  systemctl daemon-reload || ok=0
  if [ "$ok" != 1 ]; then
    KEEP_STAGE=1
    ROLLBACK_EXIT=$EXIT_MANUAL
    {
      printf '错误：有文件没能放回去（见上面），服务停着。数据库没有动过。照下面的命令放回（拿着维护锁，一条失败就停）：\n'
      saved_commands
      printf '  然后 sudo arris-cli db-check; echo "退出码 $?"，0 再 sudo systemctl start arris。\n'
    } >&2
    return 0
  fi
  if [ "$FIRST_INSTALL" = 1 ]; then
    printf '错误：首次安装没有成功，服务已停用。留着的：服务器密钥（%s）、数据库（%s，如果已经建好）。修好上面的问题后重跑同一条命令。\n' "$ENV_FILE" "$DB" >&2
    return 0
  fi
  if [ "$GATE_RESTORED" = 1 ]; then
    printf '错误：%s 没有起来。维护门禁已放回（%s），服务停着，开机也不会起来；库是 restore-db 换好的那份，没有动过。\n' "$NEW_VERSION" "$GATE" >&2
    printf '  看上面的日志修好后，重跑同一条命令。\n' >&2
    return 0
  fi
  if [ "$WAS_ACTIVE" != 1 ]; then
    printf '错误：已放回旧版本 %s 的文件。安装前服务就没在运行，保持停止。脚本没有换过数据库（新版本可能启动过、升级过它的结构）。\n' "$OLD_VERSION" >&2
    return 0
  fi
  local listen t0
  listen=$(old_listen)
  systemctl reset-failed arris >/dev/null 2>&1
  t0=$(date +%s)
  if systemctl start arris && wait_arris "$listen" 30; then
    printf '错误：新版本 %s 没有装上，已回到旧版本 %s，服务正常（http://%s/api/health）。脚本没有换过数据库。\n' "$NEW_VERSION" "$OLD_VERSION" "$listen" >&2
    return 0
  fi
  show_journal arris "$t0"
  systemctl stop arris >/dev/null 2>&1
  ROLLBACK_EXIT=$EXIT_MANUAL
  {
    printf '错误：旧版本 %s 也没起来，服务现在停着。脚本没有换过数据库；新版本 %s 启动时可能已经把它升级到新的结构。\n' "$OLD_VERSION" "$NEW_VERSION"
    printf '  查原因：      sudo journalctl -u arris -n 100 --no-pager\n'
    printf '  检查数据库：  sudo arris-cli db-check; echo "退出码 $?"\n'
    printf '                （退出码 4：库的结构比旧版本新，新版本已经升级过它；5：arris.env 里的密钥不是这个库的那把）\n'
    if [ -n "$PRE_BACKUP" ]; then
      printf '  回到升级前的数据库并启动旧版本（升级之后写进库里的数据会丢；升级时服务是停着的，新版本起来过才会有）：\n'
      printf '    sudo bash %s/deploy/install.sh restore-db %s\n' "$OLD_TARGET" "$PRE_BACKUP"
      printf '  restore-db 自己拿维护锁、每一步检查；它用 arris.env 里现在的密钥，这份备份是在这把密钥下做的。\n'
    else
      printf '  这次没有做升级前备份（安装前没有数据库）。\n'
    fi
    printf '  不回退、修好后再装新版本：sudo bash %s/deploy/install.sh upgrade\n' "$NEW_RELEASE"
  } >&2
}

cleanup() {
  local status=$?
  set +e
  if [ "$status" != 0 ]; then
    case $PHASE in
      commit) rollback_arris; status=$ROLLBACK_EXIT ;;
      caddy) rollback_caddy; status=$EXIT_FAIL ;;
    esac
  fi
  if [ -n "$TMP_RELEASE" ]; then rm -rf "$TMP_RELEASE"; fi
  if [ -n "$STAGE" ] && [ "$KEEP_STAGE" != 1 ]; then rm -rf "$STAGE"; fi
  exit "$status"
}

# ---------------------------------------------------------------------------
# Caddy
# ---------------------------------------------------------------------------

CADDY_WAS_ACTIVE=0

validate_caddyfile() {
  local f=$1 home=$STAGE/caddy-home out
  mkdir -p "$home"
  # 排成 caddy fmt 的格式，免得 validate 提示"没有格式化"。失败也不要紧。
  HOME=$home "$CADDY" fmt --overwrite "$f" >/dev/null 2>&1 || true
  if ! out=$(HOME=$home XDG_DATA_HOME=$home/data XDG_CONFIG_HOME=$home/config \
    "$CADDY" validate --config "$f" --adapter caddyfile 2>&1); then
    printf '%s\n' "$out" | tail -n 20 >&2
    die "Caddy 认为生成的 Caddyfile 不对（上面是它的说明）。什么都没有改。"
  fi
}

# 本机核对 80 端口，输出"状态码 跳转地址"。relay：经隧道地址、带 PROXY 头；direct：连本机的 80。
http_probe() {
  local -a via=(--haproxy-protocol --connect-to "$PUBLIC_HOST:80:$TUNNEL_ADDR:80")
  if [ "$MODE" = direct ]; then via=(--connect-to "$PUBLIC_HOST:80:127.0.0.1:80"); fi
  curl -sS -o /dev/null -w '%{http_code} %{redirect_url}' --max-time 5 "${via[@]}" "http://$PUBLIC_HOST/" 2>/dev/null || true
}

# 这个接法要装的 Caddy 附加设置：都要 10-arris-hardening.conf；relay 另要 20-arris-relay.conf（等 WireGuard 接口起来再启动）。
caddy_dropins() {
  echo 10-arris-hardening.conf
  if [ "$MODE" = relay ]; then echo 20-arris-relay.conf; fi
}

# Caddy 加载着的配置对应的摘要：上一次按这几份文件重启、核对成功之后记下。文件和它对不上（上次写了文件却没重启成功），
# 即使文件没变、进程还在，也要重启。
caddy_files_digest() {
  local -a files=("$CADDYFILE")
  local f
  for f in $(caddy_dropins); do files+=("$CADDY_DROPINS/$f"); done
  cat "${files[@]}" 2>/dev/null | sha256sum | cut -d' ' -f1
}

rollback_caddy() {
  set +e
  PHASE=rollback
  warn "Caddy 没有按新配置起来，放回原来的 Caddy 配置……"
  local ok=1 st
  restore_files || ok=0
  systemctl daemon-reload || ok=0
  if [ "$CADDY_WAS_ACTIVE" = 1 ]; then systemctl restart caddy || ok=0; else systemctl stop caddy; fi
  rm -f "$CADDY_STAMP"
  st=$(systemctl is-active caddy 2>/dev/null)
  if [ "$ok" = 1 ]; then
    printf '错误：Caddy 的配置已放回原样（Caddy 现在：%s）。平台已经是 %s 并在运行。修好后重跑：sudo bash %s/deploy/install.sh upgrade\n' \
      "$st" "$NEW_VERSION" "$NEW_RELEASE" >&2
  else
    KEEP_STAGE=1
    printf '错误：放回 Caddy 的配置时出错（见上面），Caddy 现在：%s。平台已经是 %s 并在运行。放回原来的文件：\n' \
      "$st" "$NEW_VERSION" >&2
    saved_commands >&2
    printf '  然后 sudo systemctl restart caddy。\n' >&2
  fi
}

configure_caddy() {
  # 先记下 Caddy 原来在不在运行，出错时 rollback_caddy 才知道该恢复成什么样。
  if systemctl is-active -q caddy; then CADDY_WAS_ACTIVE=1; fi
  PHASE=caddy
  install -d -m 755 /etc/caddy "$CADDY_DROPINS"
  # 开机启用放在写文件之前：它失败时什么都还没改。
  systemctl enable -q caddy || die "没能把 caddy 设成开机启动。"
  local changed=0 t0 stamp f
  cmp -s "$STAGE/Caddyfile" "$CADDYFILE" || changed=1
  for f in $(caddy_dropins); do
    cmp -s "$NEW_RELEASE/deploy/caddy/$f" "$CADDY_DROPINS/$f" || changed=1
  done
  # 直连用不着中转的那份（以前按 relay 装过的机器上留着）：拿掉。
  if [ "$MODE" = direct ] && [ -e "$CADDY_DROPINS/20-arris-relay.conf" ]; then changed=1; fi
  stamp=$(cat "$CADDY_STAMP" 2>/dev/null || true)
  if [ "$changed" = 1 ] || [ "$CADDY_WAS_ACTIVE" != 1 ] || [ "$stamp" != "$(caddy_files_digest)" ]; then
    say "配置 Caddy"
    rm -f "$CADDY_STAMP"
    put_file "$STAGE/Caddyfile" "$CADDYFILE" 644
    for f in $(caddy_dropins); do
      put_file "$NEW_RELEASE/deploy/caddy/$f" "$CADDY_DROPINS/$f" 644
    done
    if [ "$MODE" = direct ] && [ -e "$CADDY_DROPINS/20-arris-relay.conf" ]; then
      remember "$CADDY_DROPINS/20-arris-relay.conf"
      rm -f "$CADDY_DROPINS/20-arris-relay.conf"
    fi
    systemctl daemon-reload
    # 管理接口的地址变了时 reload 连不上旧进程；配置变了一律重启（断开一两秒）。
    t0=$(date +%s)
    if ! systemctl restart caddy; then
      show_journal caddy "$t0"
      die "Caddy 没能按新配置启动（上面是它的日志）。"
    fi
  else
    info "Caddy 的配置没有变化，在运行的就是这份。"
  fi
  local deadline=$((SECONDS + 20)) got='' want="301 $ORIGIN/"
  while (( SECONDS < deadline )); do
    if systemctl is-active -q caddy; then
      got=$(http_probe)
      if [ "$got" = "$want" ]; then break; fi
    fi
    sleep 1
  done
  if [ "$got" != "$want" ]; then
    show_journal caddy "$(( $(date +%s) - 60 ))"
    die "Caddy 在 80 端口上的回答不对：应为「$want」，实际「${got:-没有回答}」。"
  fi
  if ! { caddy_files_digest >"$CADDY_STAMP.new" && mv -fT "$CADDY_STAMP.new" "$CADDY_STAMP"; }; then
    rm -f "$CADDY_STAMP.new"
    warn "写不了 $CADDY_STAMP：下次安装会重启一次 Caddy。"
  fi
  forget_saved
  PHASE=caddy-done
  info "Caddy 在运行，80 端口跳转到 $ORIGIN/。"
}

# ---------------------------------------------------------------------------
# 公网验收
# ---------------------------------------------------------------------------

PUBLIC_DETAIL=''

# 从这台机器经公网访问 $ORIGIN/api/health（relay：这台机器所在网络的宽带 → 中转 → 隧道 → Caddy → 平台；direct：本机的公网地址 → Caddy → 平台），
# 要 HTTP 200（不接受跳转）且回答里有 "ok":true。正式环境同时校验证书链和证书里的名字；测试环境的证书链校验不了，只看回答。
public_check() {
  local wait=$1 deadline dir rc code first=1
  dir=$(mktemp -d /run/arris-verify.XXXXXX) || die "建不了临时目录。"
  local -a opts=(-sS --max-time 10 --max-redirs 0 --proto =https -o "$dir/body" -w '%{http_code}')
  if [ "$STAGING" = 1 ]; then opts+=(-k); fi
  deadline=$((SECONDS + wait))
  while :; do
    rc=0
    code=$(curl "${opts[@]}" "$ORIGIN/api/health" 2>"$dir/err") || rc=$?
    if [ "$rc" = 0 ] && [ "$code" = 200 ] && grep -q '"ok":true' "$dir/body"; then
      PUBLIC_DETAIL='HTTP 200'
      rm -rf "$dir"
      return 0
    fi
    if [ "$rc" != 0 ]; then
      PUBLIC_DETAIL="curl 退出码 $rc：$(head -c 200 "$dir/err" | tr '\n' ' ')"
    else
      PUBLIC_DETAIL="HTTP $code"
    fi
    if (( SECONDS + 15 > deadline )); then break; fi
    if [ "$first" = 1 ]; then info "等公网 HTTPS（证书签发、链路），最多 $wait 秒……"; first=0; fi
    sleep 5
  done
  rm -rf "$dir"
  return 1
}

# 做公网验收，记下状态，打印结果，返回退出码。记状态失败时不报"已部署"。
verify_and_exit() {
  if [ "$MODE" = direct ]; then
    say "公网验收：$ORIGIN/api/health（从这台服务器经公网地址访问）"
  else
    say "公网验收：$ORIGIN/api/health（从这台机器经中转访问）"
  fi
  local state code
  if public_check "$1"; then
    if [ "$STAGING" = 1 ]; then state=public-staging code=$EXIT_STAGING; else state=public-verified code=0; fi
  else
    state=public-unverified code=$EXIT_PUBLIC
  fi
  if ! write_install_conf "$state"; then
    printf '错误：写不了 %s（公网验收的结果：%s，%s）。平台 %s 在运行；记录没更新，不算部署完成。\n' \
      "$CONF_FILE" "$state" "$PUBLIC_DETAIL" "$NEW_VERSION" >&2
    info "查明（磁盘满？只读？）后重跑：sudo bash /opt/arris/current/deploy/install.sh verify"
    return "$EXIT_FAIL"
  fi
  echo
  # 正式环境下 curl 核对的是证书链和证书里的名字：签给 IP 的是 IP，签给域名的是主机名。中转接法的步骤在 deploy/RELAY.md。
  local checked=' IP ' doc=手册 see='手册第 14 节'
  if [ "$HOST_KIND" = domain ]; then checked=主机名; fi
  if [ "$MODE" = relay ]; then doc=deploy/RELAY.md see='deploy/RELAY.md 第 14 节'; fi
  case $state in
    public-verified)
      say "已部署 $NEW_VERSION：$ORIGIN（公网 HTTPS：$PUBLIC_DETAIL，正式证书，证书链和${checked}校验通过）"
      ;;
    public-staging)
      say "$NEW_VERSION 在运行，经公网访问 $ORIGIN 正常（$PUBLIC_DETAIL）；证书是测试环境签的，没有校验。"
      info "还不能发给成员：去掉 ACME_STAGING 重新运行安装那条命令（$MODE，$doc 8.2）。"
      ;;
    public-unverified)
      printf '错误：公网 HTTPS 没有验收通过（最后一次：%s）。\n' "$PUBLIC_DETAIL" >&2
      info "平台 $NEW_VERSION 和 Caddy 已按新配置运行；不是已部署状态。"
      info "排查见$see；修好后：sudo bash /opt/arris/current/deploy/install.sh verify"
      ;;
  esac
  return "$code"
}

# verify：先核对实际在跑的就是 current 指的版本、配置是安装时生成的那份，再做公网验收。
cmd_verify() {
  local cur ver pid exe bad=0 tmp
  if [ -e "$GATE" ]; then die "维护门禁 $GATE 在（换库没做完）：先按手册 12.1 处理。"; fi
  cur=$(readlink -e "$APP/current" 2>/dev/null) || die "$APP/current 不见了。"
  ver=$(head -n1 "$cur/VERSION" 2>/dev/null | tr -d '\r\n ')
  if [ "$ver" != "$CONF_VERSION" ]; then
    printf '错误：%s/current 是 %s，%s 记的是 %s。\n' "$APP" "${ver:-未知}" "$CONF_FILE" "$CONF_VERSION" >&2
    bad=1
  fi
  pid=$(systemctl show -p MainPID --value arris 2>/dev/null || echo 0)
  if [ -z "$pid" ] || [ "$pid" = 0 ]; then
    printf '错误：arris 服务没有在运行（systemctl status arris）。\n' >&2
    bad=1
  else
    exe=$(readlink "/proc/$pid/exe" 2>/dev/null || true)
    if [ "$exe" != "$cur/arris" ]; then
      printf '错误：在跑的进程是 %s，不是 current 指的 %s：文件换过、服务没重启（sudo systemctl restart arris）。\n' "${exe:-未知}" "$cur/arris" >&2
      bad=1
    fi
  fi
  if ! health_ok "$LISTEN"; then
    printf '错误：本机 http://%s/api/health 没有回答 200 和 "ok":true。\n' "$LISTEN" >&2
    bad=1
  fi
  tmp=$(mktemp /run/arris-verify-caddyfile.XXXXXX) || die "建不了临时文件。"
  render_caddyfile >"$tmp"
  HOME=/run "$CADDY" fmt --overwrite "$tmp" >/dev/null 2>&1 || true
  if ! cmp -s "$tmp" "$CADDYFILE"; then
    printf '错误：%s 和按 %s 的参数生成的不一样（被手工改过？）：sudo diff %s %s\n' "$CADDYFILE" "$CONF_FILE" "$tmp" "$CADDYFILE" >&2
    bad=1
  else
    rm -f "$tmp"
  fi
  if [ "$bad" = 1 ]; then
    info "没有做公网验收。按上面处理后再运行 verify；配置不对的，重新运行 upgrade。"
    exit "$EXIT_FAIL"
  fi
  info "在跑的是 $ver（$cur/arris），本机健康检查正常，Caddyfile 是安装时生成的那份。"
  local code=0
  verify_and_exit 30 || code=$?
  exit "$code"
}

# ---------------------------------------------------------------------------
# 收尾
# ---------------------------------------------------------------------------

install_template() {  # 运维自己填的文件：不存在时从模板建一份（600），已有的不动。
  local src=$1 dst=$2
  if [ ! -e "$dst" ]; then
    install -m 600 -o root -g root "$src" "$dst"
    info "已创建 $dst（按里面的说明填写）。"
  fi
}

# 留下当前版本、上一个版本，再加最新的 KEEP_RELEASES-2 个；升级前的数据库备份（pre-upgrade-*）留最新的 KEEP_PRE_UPGRADE 份。
# 改库结构之前的备份（pre-migrate-*）不清理：它是回到旧版本的唯一退路，确认不再需要时手工删（手册 11.3）。
prune() {
  local n=0 line dir cur prev list
  cur=$(readlink -e "$APP/current" 2>/dev/null || true)
  prev=$OLD_TARGET
  if list=$(find "$RELEASES" -mindepth 1 -maxdepth 1 -type d ! -name '.*' -printf '%T@ %p\n' | sort -rn); then
    while IFS= read -r line; do
      if [ -z "$line" ]; then continue; fi
      dir=${line#* }
      if [ "$dir" = "$cur" ] || [ "$dir" = "$prev" ]; then continue; fi
      n=$((n + 1))
      if (( n > KEEP_RELEASES - 2 )); then rm -rf -- "$dir"; fi
    done <<<"$list"
  else
    warn "列不出 $RELEASES 里的版本，这次没有清理旧版本。"
  fi
  find "$RELEASES" -mindepth 1 -maxdepth 1 -type d -name '.incoming.*' -mmin +60 -exec rm -rf -- {} + 2>/dev/null || true
  if ! as_arris test -d "$BACKUPS"; then return 0; fi
  # backups/ 归 arris：清理以 arris 的身份做。文件名里的时间在前，按名字倒序就是按时间倒序。
  if ! as_arris find "$BACKUPS" -maxdepth 1 -type f -name 'pre-upgrade-*.db' -printf '%f\0' 2>/dev/null |
    sort -rz | tail -z -n +$((KEEP_PRE_UPGRADE + 1)) |
    (cd / && exec /usr/sbin/runuser -u arris -- xargs -0 -r -I{} rm -f -- "$BACKUPS/{}"); then
    warn "清理旧的升级前备份时出错（$BACKUPS）。"
  fi
  as_arris find "$BACKUPS" -maxdepth 1 -type f -name '.partial-*' -mmin +1440 -delete 2>/dev/null || true
}

finalize() {
  install_template "$NEW_RELEASE/deploy/vm/alert.env.example" "$ETC/alert.env"
  install_template "$NEW_RELEASE/deploy/vm/backup.env.example" "$ETC/backup.env"
  if ! systemctl enable -q --now arris-backup.timer arris-health.timer; then
    die "没能启用每日备份、健康检查的定时任务。平台 $NEW_VERSION 和 Caddy 已按新配置运行。手动：sudo systemctl enable --now arris-backup.timer arris-health.timer"
  fi
  prune
  if [ -n "$OLD_VERSION" ] && [ "$OLD_VERSION" != "$NEW_VERSION" ]; then
    info "上一个版本：$OLD_VERSION。回到它：sudo bash $OLD_TARGET/deploy/install.sh upgrade"
  fi
  if [ -n "$PRE_BACKUP" ]; then info "升级前的数据库备份：$PRE_BACKUP"; fi
  if [ "$FIRST_INSTALL" = 1 ]; then
    say "第一次安装，接下来："
    info "1. 服务器密钥：没按手册 8.0 事先放进去的，按 8.4 离线另存，不要和数据库备份放在一起。"
    info "2. 第一个管理员（手册 9.1）。"
    info "3. 告警：在 $ETC/alert.env 里填飞书群机器人的地址，按手册 10.1 试一次。"
  fi
}

# ---------------------------------------------------------------------------
# restore-db（人工命令）：整组改名加门禁。每一步都能从文件系统的样子判断做到了哪，重跑同一条命令接着做。
#
#   1. 备份复制进数据目录里的临时目录（只打开一次）、落盘、db-check。这一步服务照常运行，什么都没改。
#   2. 写门禁（落盘）：从这里起服务起不来，重启也起不来。
#   3. 停服务，等到没有 arris 的进程、没有任何进程开着库文件。
#   4. 建留底目录 replaced-时间/，把原来的库文件组（主文件、-wal、-shm、-journal）逐个挪进去。
#   5. 把检查过的副本改名成 arris.db，落盘。
#   6. 显式对换上去的文件再 db-check。
#   7. 去掉门禁、启动、探测（--no-start：门禁留着，见手册 11.3、12.1）。
# 数据目录取 arris.env 里实际生效的 ARRIS_DATA_DIR。
# ---------------------------------------------------------------------------

R_DATA='' R_DB='' R_BIN='' R_LISTEN=''

# 门禁期间出问题：打印现在的样子、接着做和放弃的命令，退出 5。
restore_stuck() {
  trap - EXIT
  local f placed=1 hold
  if [ -n "$G_STAGE" ] && as_arris test -e "$G_STAGE/arris.db"; then placed=0; fi
  hold="$R_DATA/from-backup-$(date +%Y%m%d-%H%M%S)"
  {
    printf '错误：%s\n' "$1"
    printf '  维护门禁 %s 在：服务起不来，重启也起不来。服务现在：%s。\n' "$GATE" "$(systemctl is-active arris 2>/dev/null)"
    printf '  接着做：查明上面的原因后，重跑同一条命令：sudo bash %s/deploy/install.sh restore-db %s\n' "$(readlink -e "$APP/current")" "$G_SOURCE"
    printf '  放弃这次恢复、放回原来的库（拿着维护锁，一条失败就停）：\n'
    printf "    sudo flock -n -x %s sh -ec '\n" "$LOCK"
    printf '      systemctl stop arris\n'
    if [ "$placed" = 1 ]; then
      printf '      runuser -u arris -- mkdir %s\n' "$hold"
      for f in $DB_GROUP; do
        if as_arris test -e "$R_DATA/$f"; then printf '      runuser -u arris -- mv -T %s %s\n' "$R_DATA/$f" "$hold/$f"; fi
      done
    fi
    for f in $DB_GROUP; do
      if [ -n "$G_ASIDE" ] && as_arris test -e "$G_ASIDE/$f"; then printf '      runuser -u arris -- mv -T %s %s\n' "$G_ASIDE/$f" "$R_DATA/$f"; fi
    done
    if [ "$placed" = 0 ]; then printf '      runuser -u arris -- rm -r %s\n' "$G_STAGE"; fi
    printf "    '; echo \"退出码 \$?\"\n"
    printf '    sudo arris-cli db-check; echo "退出码 $?"      # 0 才往下；5：arris.env 里的密钥要换回原来的库那把\n'
    printf '    sudo rm %s && sudo systemctl start arris\n' "$GATE"
  } >&2
  exit "$EXIT_MANUAL"
}

restore_read_env() {
  [ -x "$APP/current/arris" ] || die "没找到 $APP/current/arris：先装好平台，再恢复数据库。"
  check_env "$ENV_FILE"
  R_DATA=$(env_get ARRIS_DATA_DIR || true)
  [[ $R_DATA == /* ]] || die "$ENV_FILE 里没有写成绝对路径的 ARRIS_DATA_DIR。"
  R_DATA=${R_DATA%/}
  [ -d "$R_DATA" ] && [ ! -L "$R_DATA" ] && [ "$(stat -c %U "$R_DATA")" = arris ] ||
    die "数据目录 $R_DATA（arris.env 的 ARRIS_DATA_DIR）不存在、是链接或者不归 arris。"
  R_DB=$R_DATA/arris.db
  R_BIN=$(readlink -e "$APP/current")/arris
  R_LISTEN=$(env_get ARRIS_LISTEN || true)
  R_LISTEN=${R_LISTEN:-$LOCAL_LISTEN}
}

# 第 1 步：复制、检查，写门禁。返回时门禁已经在了。
restore_prepare() {
  local src=$1 real size avail stage f rc=0 inside=0
  [ -e "$src" ] || die "找不到 $src。"
  [ ! -L "$src" ] || die "$src 是符号链接：给实际的文件。"
  real=$(readlink -f -- "$src")
  case $real in "$R_DATA"/*) inside=1 ;; esac
  for f in $DB_GROUP; do
    if [ "$real" = "$R_DATA/$f" ]; then die "不能用正在使用的数据库文件本身来恢复。"; fi
  done
  # 只收独立的快照：arris backup 做出来的备份旁边没有 -wal、-journal。
  if [ -e "$real-wal" ] || [ -e "$real-journal" ]; then
    die "$real 旁边有 -wal 或 -journal：不是独立的快照，不能用。用 arris backup 做出来的备份。"
  fi
  if [ "$inside" = 0 ]; then
    trusted_path "$(dirname -- "$real")" ||
      die "备份要放在 root 私有的目录里（路径上每一级都归 root、别人不可写，例如 /root/restore/），或者数据目录里。现在在 $(dirname -- "$real")。"
  fi
  # 上次没写门禁就停下的临时目录：清掉。
  as_arris find "$R_DATA" -mindepth 1 -maxdepth 1 -type d -name 'restore-incoming.*' -exec rm -rf -- {} + ||
    die "清不掉 $R_DATA 里上次留下的 restore-incoming.* 临时目录。"
  say "复制并检查 $real（这一步服务照常运行，什么都没改）"
  stage=$(as_arris mktemp -d "$R_DATA/restore-incoming.XXXXXX") || die "在 $R_DATA 里建不了临时目录。"
  if [ "$inside" = 1 ]; then
    # 数据目录里的备份：以 arris 的身份打开（一次）、复制。
    size=$(as_arris stat -L -c %s -- "$real") || { as_arris rm -rf -- "$stage"; die "读不了 $real。"; }
  else
    # root 私有目录里的备份：root 只打开一次，后面都用这个文件描述符。
    { exec 3<"$real"; } 2>/dev/null || { as_arris rm -rf -- "$stage"; die "打不开 $real。"; }
    [ -f /dev/fd/3 ] || { exec 3<&-; as_arris rm -rf -- "$stage"; die "$real 不是普通文件。"; }
    size=$(stat -L -c %s /dev/fd/3)
  fi
  avail=$(df -B1 --output=avail "$R_DATA" | tail -n 1 | tr -d ' ')
  if ! [[ $avail =~ ^[0-9]+$ ]] || (( avail < size + 64 * 1024 * 1024 )); then
    if [ "$inside" = 0 ]; then exec 3<&-; fi
    as_arris rm -rf -- "$stage"
    die "$R_DATA 所在的磁盘放不下这份备份的副本（$((size / 1048576)) MiB，再留 64 MiB）。什么都没有改。"
  fi
  if [ "$inside" = 1 ]; then
    as_arris /bin/sh -c 'umask 077 && cat -- "$1" >"$2" && sync -- "$2"' sh "$real" "$stage/arris.db" || rc=1
  else
    as_arris /bin/sh -c 'umask 077 && cat >"$1" && sync -- "$1"' sh "$stage/arris.db" <&3 || rc=1
    exec 3<&-
  fi
  if [ "$rc" != 0 ]; then
    as_arris rm -rf -- "$stage" || true
    die "复制 $real 失败。什么都没有改。"
  fi
  db_check "$ENV_FILE" "$R_BIN" "$stage/arris.db" || rc=$?
  if [ "$rc" != 0 ]; then
    as_arris rm -rf -- "$stage" || true
    case $rc in
      4) die "这份备份的结构版本比现在的程序（$(head -n1 "$APP/current/VERSION" 2>/dev/null)）新：先装能读它的版本。什么都没有改。" ;;
      5) die "$ENV_FILE 里的服务器密钥和这份备份对不上：先把这份备份那时候的密钥写回去（手册 12.1）。什么都没有改。" ;;
      *) die "这份备份没通过检查（db-check 退出码 $rc，$(db_check_reason "$rc")）：$DBCHECK_OUT。什么都没有改。" ;;
    esac
  fi
  info "备份检查通过：$DBCHECK_LINE"
  info "$(key_meaning)"
  # 留底目录的名字现在定下、记进门禁；目录在第 4 步才建。
  local aside base n=0
  base="$R_DATA/replaced-$(date +%Y%m%d-%H%M%S)"
  aside=$base
  while as_arris test -e "$aside"; do n=$((n + 1)); aside="$base-$n"; done
  G_OP=restore-db G_DATA=$R_DATA G_SOURCE=$real G_STAGE=$stage G_ASIDE=$aside G_STARTED=$(date -Iseconds)
  if ! gate_write prepared; then
    as_arris rm -rf -- "$stage" || true
    die "写不了维护门禁 $GATE。什么都没有改。"
  fi
  info "维护门禁已写好（$GATE）：从这里起服务起不来，中途出事重跑同一条命令接着做。"
}

# 第 3–6 步。门禁 PHASE=prepared 时调用；每一步都先看文件系统的样子，做过的不再做。
restore_swap() {
  local f staged=0 rc=0
  if as_arris test -e "$G_STAGE/arris.db"; then staged=1; fi
  if [ "$staged" = 1 ]; then
    # 重跑时副本放了一段时间：再检查一次再动原来的库。
    db_check "$ENV_FILE" "$R_BIN" "$G_STAGE/arris.db" || rc=$?
    [ "$rc" = 0 ] || restore_stuck "复制好的备份 $G_STAGE/arris.db 没通过检查（db-check 退出码 $rc，$(db_check_reason "$rc")）：$DBCHECK_OUT"
  fi
  say "停服务"
  stop_arris "$R_DB" ||
    restore_stuck "停不下服务，或者还有进程开着数据库（arris 的进程：$(arris_pids)；开着库的进程：$(db_holders "$R_DB")）。"
  if [ "$staged" = 1 ]; then
    if ! as_arris test -d "$G_ASIDE"; then
      as_arris mkdir "$G_ASIDE" && as_arris sync -- "$R_DATA" || restore_stuck "建不了留底目录 $G_ASIDE。"
    fi
    say "原来的库文件组挪进 $G_ASIDE/"
    for f in $DB_GROUP; do
      if as_arris test -e "$R_DATA/$f"; then
        if as_arris test -e "$G_ASIDE/$f"; then restore_stuck "$R_DATA/$f 和 $G_ASIDE/$f 都在：不知道哪个是原来的，先查明。"; fi
        as_arris mv -T "$R_DATA/$f" "$G_ASIDE/$f" || restore_stuck "没能把 $R_DATA/$f 挪进 $G_ASIDE/。"
      fi
    done
    as_arris sync -- "$G_ASIDE" && as_arris sync -- "$R_DATA" || restore_stuck "留底目录落盘失败。"
    say "换上检查过的副本"
    if as_arris test -e "$R_DB"; then restore_stuck "$R_DB 在原来的库挪走之后又出现了：先查明。"; fi
    as_arris mv -T "$G_STAGE/arris.db" "$R_DB" || restore_stuck "没能把 $G_STAGE/arris.db 放到 $R_DB。"
    as_arris sync -- "$R_DATA" || restore_stuck "$R_DATA 落盘失败。"
    as_arris rmdir -- "$G_STAGE" 2>/dev/null || true
  else
    # 副本已经不在临时目录里：上次已经放到了 arris.db。
    as_arris test -e "$R_DB" || restore_stuck "门禁记着正在恢复，但复制好的副本和 $R_DB 都不在：先查明（sudo cat $GATE）。"
    as_arris rmdir -- "$G_STAGE" 2>/dev/null || true
    info "上次已经换上了副本，接着检查。"
  fi
}

# 第 6、7 步：显式检查换上去的文件；去掉门禁、启动（或者按 --no-start 留着门禁）。
restore_finish() {
  local no_start=$1 rc=0 t0
  db_check "$ENV_FILE" "$R_BIN" "$R_DB" || rc=$?
  [ "$rc" = 0 ] || restore_stuck "换上去的库没通过检查（db-check 退出码 $rc，$(db_check_reason "$rc")）：$DBCHECK_OUT"
  info "换上去的库：$DBCHECK_LINE"
  if [ "$no_start" = 1 ]; then
    gate_write restored || restore_stuck "写不了门禁 $GATE。"
    trap - EXIT
    say "已换上 $G_SOURCE。原来的库在 $G_ASIDE/。"
    info "服务停着，维护门禁留着（开机也不会起来）。接下来二选一："
    info "  跨结构回退：sudo bash /opt/arris/releases/旧版本/deploy/install.sh upgrade（它检查这个库、去掉门禁、启动旧版本）"
    info "  就用现在的版本：重跑这条命令，不加 --no-start"
    return 0
  fi
  gate_remove || restore_stuck "删不掉门禁 $GATE。"
  systemctl reset-failed arris >/dev/null 2>&1 || true
  t0=$(date +%s)
  if systemctl start arris && wait_arris "$R_LISTEN" "$START_WAIT"; then
    trap - EXIT
    say "已恢复，服务正常。原来的库在 $G_ASIDE/：核对无误后删掉（sudo rm -r $G_ASIDE）。"
    return 0
  fi
  show_journal arris "$t0"
  systemctl stop arris >/dev/null 2>&1 || true
  gate_write restored || true
  restore_stuck "用换上去的库启动失败（日志在上面），服务已停下，门禁已放回。库已经换好、检查过：修好后重跑同一条命令会直接启动。"
}

cmd_restore_db() {
  local no_start=0
  if [ "${1:-}" = --no-start ]; then
    no_start=1
    shift
  fi
  [ $# -eq 1 ] || usage
  local src=$1
  restore_read_env
  if [ -e "$GATE" ]; then
    gate_load
    [ "$G_DATA" = "$R_DATA" ] || die "门禁记的数据目录 $G_DATA 和 arris.env 的 $R_DATA 不一样：先查明。"
    if [ "$(readlink -f -- "$src")" != "$G_SOURCE" ]; then
      die "上一次恢复（$G_STARTED 开始，备份 $G_SOURCE）没做完：用同一个备份重跑接着做，或者按手册 12.1 放弃。"
    fi
    say "接着做上一次的恢复（$G_STARTED 开始，阶段 $G_PHASE）"
  else
    restore_prepare "$src"
  fi
  # 门禁已经在了：从这里起出错、被打断都打印接着做和放弃的命令。
  trap 'restore_stuck "中途出错或被打断。"' EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  if [ "$G_PHASE" = prepared ]; then restore_swap; fi
  restore_finish "$no_start"
}

# ---------------------------------------------------------------------------

install_flow() {
  trap cleanup EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM

  say "检查"
  if [ -e "$GATE" ]; then
    gate_load
    if [ "$G_PHASE" = restored ] && [ "$G_DATA" = "$DATA" ]; then
      GATE_RESTORED=1
      info "维护门禁：restore-db --no-start 换好的库（$G_SOURCE）。这次安装检查它、去掉门禁、启动。"
    else
      die "维护门禁 $GATE 在：数据库恢复没做完（$G_STARTED 开始，备份 $G_SOURCE）。先按手册 12.1 接着做或者放弃。"
    fi
  fi
  find_package
  check_caddy
  if [ "$MODE" = direct ]; then
    check_direct_firewall
    check_direct_dns
  else
    check_tunnel
    check_vm_firewall
  fi
  check_port "${LISTEN##*:}" arris
  check_port 80 caddy
  check_port "$HTTPS_PORT" caddy
  # Caddyfile 只取决于参数：先生成、先检查，不对就在建用户、目录、复制版本之前停下。
  STAGE=$(mktemp -d /run/arris-install.XXXXXX)
  mkdir "$STAGE/saved"
  render_caddyfile >"$STAGE/Caddyfile"
  validate_caddyfile "$STAGE/Caddyfile"

  ensure_user_and_dirs
  classify_machine
  if [ ! -f "$ENV_FILE" ] && [ -e "$DB" ]; then
    die "数据库 $DB 已经存在，却没有 $ENV_FILE（服务器密钥在里面）。在恢复的话，先按手册第 12 节把原来的密钥放回 $ENV_FILE。"
  fi
  install_release

  # 所有要写的文件先在临时目录里生成、检查好，再动正在运行的东西。
  ensure_secret_key
  check_env "$ENV_FILE"
  render_env "$STAGE/arris.env"
  check_env "$STAGE/arris.env"
  render_cli "$STAGE/arris-cli"
  render_health_conf "$STAGE/health.conf"
  precheck_db
  check_space
  INSTALLED_AT=$(date -Iseconds)

  # 首次安装的记录：重跑时据此认出"上次没装完的就是这台"，允许它沿用自己建的库。装好（install.conf 写好）后删掉。
  if [ "$FIRST_INSTALL" = 1 ] && [ ! -e "$FIRST_MARK" ]; then
    { printf 'STARTED=%s\nVERSION=%s\n' "$INSTALLED_AT" "$NEW_VERSION" >"$FIRST_MARK" && sync -- "$FIRST_MARK" && sync -- "$ETC"; } ||
      die "写不了 $FIRST_MARK。什么都没有改。"
  fi

  # 从这里开始改动正在运行的系统；出错时 cleanup 放回原来的文件和版本（不动数据库）。
  PHASE=commit
  if systemctl is-active -q arris; then WAS_ACTIVE=1; fi
  if [ -n "$OLD_TARGET" ]; then say "停止服务（${OLD_VERSION:-旧版本}）"; fi
  if ! stop_arris "$DB"; then
    ROLLBACK_REASON="停不下服务，或者还有进程开着数据库（arris 的进程：$(arris_pids)；开着库的进程：$(db_holders "$DB")）"
    die "停不下服务，或者还有进程开着数据库。"
  fi
  ROLLBACK_REASON='升级前备份没有成功'
  backup_before_switch
  ROLLBACK_REASON='安装文件时出错'
  say "安装文件"
  put_file "$STAGE/arris.env" "$ENV_FILE" 600
  put_file "$STAGE/arris-cli" "$CLI" 755
  put_file "$STAGE/health.conf" "$HEALTH_CONF" 644
  put_file "$NEW_RELEASE/deploy/arris.service" "$UNIT_DIR/arris.service" 644
  local u
  for u in arris-backup.service arris-backup.timer arris-health.service arris-health.timer; do
    put_file "$NEW_RELEASE/deploy/vm/$u" "$UNIT_DIR/$u" 644
  done
  remember "$APP/current"
  switch_current "$NEW_RELEASE"
  systemctl daemon-reload
  systemctl enable -q arris
  if [ "$FIRST_INSTALL" = 1 ]; then
    ROLLBACK_REASON='建库没有成功'
    if [ -e "$DB" ]; then
      # 上次首次安装自己建好的库（首次安装记录在、检查已通过）：init 只升级。
      run_arris "$ENV_FILE" "$NEW_RELEASE/arris" init || die "arris init 没有成功（原因见上面）。"
    else
      init_first_db
    fi
  fi
  if [ "$GATE_RESTORED" = 1 ]; then
    # restore-db --no-start 换好的库刚由 precheck_db 用这个版本的程序检查过。门禁留底：启动失败、回滚时放回去。
    remember "$GATE"
    gate_remove || die "删不掉维护门禁 $GATE。"
  fi
  say "启动 $NEW_VERSION"
  local t0
  systemctl reset-failed arris >/dev/null 2>&1 || true
  t0=$(date +%s)
  ROLLBACK_REASON="新版本 $NEW_VERSION 没有正常启动（上面是它的日志）"
  if ! systemctl start arris || ! wait_arris "$LISTEN" "$START_WAIT"; then
    show_journal arris "$t0"
    die "新版本 $NEW_VERSION 没有正常启动。"
  fi
  # 平台这一步已经成功：从这里起出错不再回滚平台（文件、链接都已经是一致的新版本）。
  forget_saved
  PHASE=installed
  if ! write_install_conf platform-switched; then
    die "平台 $NEW_VERSION 已经在运行，但写不了 $CONF_FILE（安装参数和状态）。查明（磁盘满？只读？）后重跑：$(install_command)"
  fi
  if [ -e "$FIRST_MARK" ] && ! { rm -f "$FIRST_MARK" && sync -- "$ETC"; }; then
    warn "删不掉 $FIRST_MARK（不影响运行）：sudo rm $FIRST_MARK"
  fi
  info "平台已启动，http://$LISTEN/api/health 正常。"

  configure_caddy
  PHASE=finalize
  finalize
  PHASE=done
  local code=0
  verify_and_exit "$PUBLIC_WAIT" || code=$?
  exit "$code"
}

main() {
  [ $# -ge 1 ] || usage
  local cmd=$1
  shift
  case $cmd in
    -h | --help | help) usage 0 ;;
    print-caddyfile)
      ALLOW_EXAMPLE=1
      # 不写接法时是 relay（以前的写法：print-caddyfile 中转公网IP 本机隧道地址 [HTTPS端口]）。
      case ${1:-} in
        direct) shift; parse_direct_args "$@" ;;
        relay) shift; parse_relay_args "$@" ;;
        *) parse_relay_args "$@" ;;
      esac
      read_staging 0
      render_caddyfile
      exit 0
      ;;
    verify)
      [ $# -eq 0 ] || usage
      preflight
      lock
      load_install_conf
      NEW_VERSION=$CONF_VERSION OLD_VERSION=$CONF_PREVIOUS INSTALLED_AT=$CONF_INSTALLED_AT
      cmd_verify
      ;;
    restore-db)
      preflight
      lock
      cmd_restore_db "$@"
      exit 0
      ;;
    upgrade)
      [ $# -eq 0 ] || usage
      preflight
      lock
      load_install_conf
      ;;
    relay)
      parse_relay_args "$@"
      read_staging 0
      preflight
      lock
      ;;
    direct)
      parse_direct_args "$@"
      read_staging 0
      preflight
      lock
      ;;
    *) usage ;;
  esac
  install_flow
}

main "$@"
