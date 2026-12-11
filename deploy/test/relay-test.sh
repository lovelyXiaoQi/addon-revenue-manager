#!/usr/bin/env bash
# 中转配置的静态检查（重点是"网易接口经中转"那一段，deploy/RELAY.md 5.4）：不联网、不要 root、不要 Docker、不要 nginx 和 nft。
# Windows 的 Git Bash 和 Linux 上都能跑。
#
#   bash deploy/test/relay-test.sh
#
# 查这些：
#   - deploy/relay/nginx.conf 的放行名单和平台里经中转的主机（internal/netease/egress.go 的 relayHosts）一模一样；
#     只有完整的主机名、没有通配；网易的文件服务器不在里面
#   - 网易接口那段：只在隧道地址上监听，不带 PROXY 头，连接超时是个位数秒，空闲超时长过平台的空闲连接（90 秒），
#     DNS 只要 IPv4、有缓存时间，回程限速，单独的日志
#   - nginx.conf 里的每个 @名字@，install-relay.sh 和 chain-test.sh 都会填上
#   - 三份防火墙模板（中转、虚拟机、直连服务器）里没有要查 /etc/protocols、/etc/services 的名字（最小化的系统里没有，nft 会报错）；
#     中转的防火墙只让虚拟机经 wg0 连网易接口的端口，这个端口不在对全世界开放的那条里
# 真正的 nginx -t、nft -c 和监听、放行名单的实际效果在 chain-test.sh 里（CI 的链路测试任务）。
set -euo pipefail
export LC_ALL=C

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
NGINX=$ROOT/deploy/relay/nginx.conf
INSTALL=$ROOT/deploy/relay/install-relay.sh
CHAIN=$ROOT/deploy/test/chain-test.sh
RELAY_NFT=$ROOT/deploy/relay/nftables.conf
VM_NFT=$ROOT/deploy/vm/nftables.conf
DIRECT_NFT=$ROOT/deploy/direct/nftables.conf
EGRESS=$ROOT/internal/netease/egress.go
for f in "$NGINX" "$INSTALL" "$CHAIN" "$RELAY_NFT" "$VM_NFT" "$DIRECT_NFT" "$EGRESS"; do
  [ -f "$f" ] || { echo "找不到 $f" >&2; exit 1; }
done

PASSES=0 FAILS=0
pass() { PASSES=$((PASSES + 1)); printf '  [通过] %s\n' "$1"; }
fail() { FAILS=$((FAILS + 1)); printf '  [失败] %s：%s\n' "$1" "$2"; }
check() {  # check 说明 命令…：命令成功算通过
  local what=$1
  shift
  if "$@"; then pass "$what"; else fail "$what" "不满足"; fi
}
matches() { [[ $1 =~ $2 ]]; }  # matches 文本 正则
oneline() { paste -sd' ' -; }

# ---------------------------------------------------------------------------
echo "==> 放行名单"

# 平台经中转的主机：egress.go 里 var relayHosts = [...]string{…} 的每一项（字符串，或者 internal/netease 里非测试文件的常量）。
go_hosts() {
  local line item v f
  local -a items=() srcs=()
  line=$(grep -E '^var relayHosts = \[\.\.\.\]string\{.*\}' "$EGRESS") || return 1
  line=${line#*\{}
  line=${line%\}*}
  IFS=, read -r -a items <<<"$line"
  for f in "$ROOT"/internal/netease/*.go; do
    case $f in *_test.go) ;; *) srcs+=("$f") ;; esac
  done
  for item in "${items[@]}"; do
    item=$(printf '%s' "$item" | tr -d '[:space:]')
    if [[ $item =~ ^\"([^\"]+)\"$ ]]; then
      printf '%s\n' "${BASH_REMATCH[1]}"
      continue
    fi
    [[ $item =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || return 1
    v=$(grep -hE "^[[:space:]]*(const[[:space:]]+)?${item}[[:space:]]*=[[:space:]]*\"[^\"]+\"" "${srcs[@]}" |
      sed -E 's/^[^"]*"([^"]+)".*/\1/' | sort -u)
    [ -n "$v" ] && [ "$(printf '%s\n' "$v" | wc -l | tr -d ' ')" = 1 ] || return 1
    printf '%s\n' "$v"
  done
}

# nginx 的放行名单：map $ssl_preread_server_name $arris_netease_host { … } 里去掉注释、空行后的每一行。
map_lines() {
  awk '
    /^[[:space:]]*map[[:space:]]+\$ssl_preread_server_name[[:space:]]+\$arris_netease_host[[:space:]]*\{/ { inmap = 1; next }
    inmap && /^[[:space:]]*\}/ { inmap = 0; next }
    inmap { sub(/#.*/, ""); if ($0 !~ /^[[:space:]]*$/) print }
  ' "$NGINX"
}

if want=$(go_hosts | sort); then
  if [ -n "$want" ]; then pass "读出平台经中转的主机：$(oneline <<<"$want")"; else fail "读出平台经中转的主机" "一个都没有"; fi
else
  want=''
  fail "读出平台经中转的主机" "解析不了 $EGRESS 的 relayHosts（写法变了就改这个检查）"
fi

lines=$(map_lines)
keys='' bad_lines='' default_line=''
host_re='^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$'
while IFS= read -r l; do
  [ -n "$l" ] || continue
  read -r k v rest <<<"$l"
  if [ "$k" = default ]; then default_line="$v${rest:+ $rest}"; continue; fi
  # 每一行都是"主机名 同一个主机名;"：值就是要连的主机，写错一个字母就连到别处去了
  if [ -n "$rest" ] || [ "$v" != "$k;" ] || ! matches "$k" "$host_re"; then
    bad_lines+="「$l」"
  fi
  keys+="$k"$'\n'
done <<<"$lines"
keys=$(printf '%s' "$keys" | sort)

if [ -z "$bad_lines" ]; then
  pass "名单的每一行都是「完整主机名 同一个主机名;」，没有通配、正则和别的参数"
else
  fail "名单的写法" "$bad_lines"
fi
check "名单外映射成空（default \"\";）" [ "$default_line" = '"";' ]
if [ -n "$want" ] && [ "$keys" = "$want" ]; then
  pass "nginx 的放行名单和 relayHosts 一致"
else
  fail "nginx 的放行名单和 relayHosts 一致" "nginx：$(oneline <<<"$keys")；relayHosts：$(oneline <<<"$want")"
fi
fs=''
for h in fp.ps.netease.com pfp.ps.netease.com x19.fp.ps.netease.com; do
  if grep -qxF "$h" <<<"$keys"; then fs+=" $h"; fi
done
check "网易的文件服务器不在名单里" [ -z "$fs" ]

# ---------------------------------------------------------------------------
echo "==> 网易接口那段 server"

# 含 ssl_preread 的那个 server 块（按花括号配对取出来）
block=$(awk '
  /^[[:space:]]*server[[:space:]]*\{/ && !cap { cap = 1; depth = 0; buf = "" }
  cap {
    buf = buf $0 "\n"
    line = $0; sub(/#.*/, "", line)
    depth += gsub(/\{/, "{", line) - gsub(/\}/, "}", line)
    if (depth == 0) { if (buf ~ /ssl_preread on;/) printf "%s", buf; cap = 0 }
  }
' "$NGINX" | sed -e 's/#.*//' -e '/^[[:space:]]*$/d')
directive() { grep -E "^[[:space:]]*$1([[:space:]]|;)" <<<"$block" | sed -E 's/^[[:space:]]+//; s/[[:space:]]+$//' || true; }

check "有且只有一个带 ssl_preread 的 server" [ "$(grep -c 'ssl_preread on;' <<<"$block")" = 1 ]
check "只在隧道地址上监听：listen @RELAY_ADDR@:@NETEASE_PORT@;" [ "$(directive listen)" = 'listen @RELAY_ADDR@:@NETEASE_PORT@;' ]
check "转到名单映射出的主机的 443" [ "$(directive proxy_pass)" = 'proxy_pass $arris_netease_host:443;' ]
check "不给网易写 PROXY 头" [ -z "$(directive proxy_protocol)" ]
resolver_ok() {
  local r
  r=$(directive resolver)
  matches "$r" '^resolver @RESOLVERS@ [^;]*;$' && matches "$r" ' valid=[0-9]+[sm][ ;]' && matches "$r" ' ipv6=off[ ;]'
}
check "DNS 是安装时填的、只要 IPv4、有缓存时间" resolver_ok
check "连接超时是个位数秒" matches "$(directive proxy_connect_timeout)" '^proxy_connect_timeout [1-9]s;$'
t=$(directive proxy_timeout)
secs=0
if [[ $t =~ ^proxy_timeout\ ([0-9]+)([sm])\;$ ]]; then
  secs=${BASH_REMATCH[1]}
  if [ "${BASH_REMATCH[2]}" = m ]; then secs=$((secs * 60)); fi
fi
check "空闲超时长过平台保留空闲连接的 90 秒（实际：${t:-没写}）" [ "$secs" -gt 90 ]
check "回程限速（proxy_download_rate）" matches "$(directive proxy_download_rate)" '^proxy_download_rate [0-9]+[km];$'
check "上行不限速（没有 proxy_upload_rate）" [ -z "$(directive proxy_upload_rate)" ]
check "单独的日志 /var/log/nginx/netease.log" [ "$(directive access_log)" = 'access_log /var/log/nginx/netease.log netease;' ]
fmt=$(grep -E '^[[:space:]]*log_format netease ' "$NGINX" || true)
check "日志格式只有时间、状态、SNI、上游地址、字节数、耗时" \
  [ "$fmt" = "    log_format netease '[\$time_local] \$status \$ssl_preread_server_name \$upstream_addr \$bytes_sent \$bytes_received \$session_time';" ]

# ---------------------------------------------------------------------------
echo "==> 模板的 @名字@"

names=$(grep -oE '@[A-Z_]+@' "$NGINX" | tr -d @ | sort -u)
miss_install='' miss_chain=''
while IFS= read -r n; do
  [ -n "$n" ] || continue
  grep -qF "$n=\"\$" "$INSTALL" || miss_install+=" $n"
  grep -qF "s/@$n@/" "$CHAIN" || miss_chain+=" $n"
done <<<"$names"
check "install-relay.sh 填了 nginx.conf 的全部 @名字@（$(oneline <<<"$names")）" [ -z "$miss_install" ]
check "chain-test.sh 填了 nginx.conf 的全部 @名字@" [ -z "$miss_chain" ]

# ---------------------------------------------------------------------------
echo "==> 防火墙模板"

# dport、sport、l4proto 这些后面只能是数字、$变量或者它们的集合：名字要查 /etc/services、/etc/protocols
names_ok() {
  local f=$1 v badv=''
  local re='^(\{[[:space:]]*)?(\$[a-z_]+|[0-9]+)([[:space:]]*,[[:space:]]*(\$[a-z_]+|[0-9]+))*([[:space:]]*\})?$'
  while IFS= read -r v; do
    [ -n "$v" ] || continue
    v=${v#* }
    matches "$v" "$re" || badv+="「$v」"
  done < <(sed 's/#.*//' "$f" | grep -oE '\b(dport|sport|l4proto|protocol|nexthdr)[[:space:]]+(\{[^}]*\}|[^[:space:];]+)' || true)
  [ -z "$badv" ] || { printf '    %s：%s\n' "${f#"$ROOT"/}" "$badv"; return 1; }
}
check "中转的防火墙不用协议名、服务名" names_ok "$RELAY_NFT"
check "虚拟机的防火墙不用协议名、服务名" names_ok "$VM_NFT"
check "直连服务器的防火墙不用协议名、服务名" names_ok "$DIRECT_NFT"

nft_def() { sed -nE "s/^define $1 = (.*)$/\\1/p" "$RELAY_NFT"; }
default_of() { grep -oE "(^| )$1=[^ ]+" "$INSTALL" | head -n1 | sed -E 's/^ ?[A-Z_]+=//'; }
same_default() {  # same_default 防火墙的define 安装脚本的变量
  local a
  a=$(nft_def "$1")
  [ -n "$a" ] && [ "$a" = "$(default_of "$2")" ]
}
check "中转防火墙的 arris_netease_port 和 install-relay.sh 的默认 --netease-port 一样" same_default arris_netease_port NETEASE_PORT
check "中转防火墙的 arris_vm_tunnel 和 install-relay.sh 的默认 --vm-addr 一样" same_default arris_vm_tunnel VM_ADDR
rules=$(sed 's/#.*//' "$RELAY_NFT")
check "只让虚拟机经 wg0 连网易接口的端口" \
  grep -qE '^[[:space:]]*iifname "wg0" ip saddr \$arris_vm_tunnel tcp dport \$arris_netease_port accept$' <<<"$rules"
check "网易接口的端口只出现在那一条规则里" [ "$(grep -c 'arris_netease_port' <<<"$rules")" = 2 ]

echo
printf '通过 %s 项，失败 %s 项\n' "$PASSES" "$FAILS"
[ "$FAILS" = 0 ]
