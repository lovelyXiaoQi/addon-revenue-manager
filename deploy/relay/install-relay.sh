#!/usr/bin/env bash
# 中转服务器（固定公网 IPv4、Debian 13）的安装脚本。步骤见 deploy/RELAY.md 第 5 节。
#
#   sudo bash 包/deploy/relay/install-relay.sh 虚拟机的WireGuard公钥 [选项]     （包：手册第 3 节解开的目录）
#
# 做这些事（重复运行没有副作用，没变的部分不动）：
#   1. 装 wireguard-tools、nginx（只用它的四层转发）、nftables、unattended-upgrades
#   2. 生成中转的 WireGuard 密钥（已有就不动），写 /etc/wireguard/wg0.conf，启动隧道并设成开机自启
#   3. nginx 只留 stream 段：TCP HTTPS 端口和 80 原样转给虚拟机，每条连接开头加 PROXY 头（来访 IP）；
#      隧道地址上的 TCP 8443 读 SNI，把平台连网易接口的连接原样转到网易主机的 443（deploy/RELAY.md 5.4）。
#      nginx -t 通过才换配置；nginx 在运行时重载（正在用的连接不断开），没在运行时启动；新配置没生效就放回原来的。
#      nginx 开机时排在隧道之后（/etc/systemd/system/nginx.service.d/20-arris-wg.conf）
#   4. 停用 IP 转发；TCP 拥塞控制改用 BBR（/etc/sysctl.d/99-zz-arris-bbr.conf，内核不接受时只提醒）；启用自动安全更新
#   5. 打印中转的公钥
# 防火墙和 SSH 加固不在这里，也没有脚本：按 deploy/RELAY.md 5.2、5.3 的人工步骤做（保留当前连接，从新连接验证后才保留）。
# 某一步失败时，那一步改过的文件放回原样、服务按原来的配置重启（nginx 是重载），然后停下；之前完成的步骤保留。
# 每个服务上一次按哪份配置启动成功，记在 /var/lib/arris-relay/loaded-*：配置文件和它对不上时（上次写了文件、没重启成功），
# 即使文件没变、进程还在也重启。
#
# 选项：
#   --https-port 443        对外的 HTTPS 端口，要和虚拟机上 install.sh relay 的端口一致
#   --wg-port 51820         WireGuard 监听的 UDP 端口，要和虚拟机上 setup-wireguard.sh 的 --port 一致
#   --relay-addr 10.8.0.1   中转在隧道里的地址
#   --vm-addr 10.8.0.2      虚拟机在隧道里的地址
#   --mtu 1380
#   --netease-port 8443     网易接口经中转的端口，只在 --relay-addr 上监听；虚拟机的 ARRIS_NETEASE_RELAY 写「隧道地址:这个端口」
#   --resolver 'IP …'       转发网易接口时查主机名用的 DNS（IPv4，空格分开，最多 3 个）；不写时取 /etc/resolv.conf 里的
#
# 中转上只放中转自己的 WireGuard 私钥：没有平台的服务器密钥、证书私钥和备份。
set -euo pipefail
shopt -u patsub_replacement 2>/dev/null || true
umask 022
export LC_ALL=C.UTF-8 PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin DEBIAN_FRONTEND=noninteractive

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
readonly HERE
readonly STATE=/var/lib/arris-relay
readonly WG_KEY=/etc/wireguard/wg0.key
readonly WG_CONF=/etc/wireguard/wg0.conf
readonly NGINX_CONF=/etc/nginx/nginx.conf
readonly NGINX_DROPIN=/etc/systemd/system/nginx.service.d/20-arris-wg.conf
readonly SYSCTL_FILE=/etc/sysctl.d/99-zz-arris-relay.conf
readonly BBR_FILE=/etc/sysctl.d/99-zz-arris-bbr.conf
readonly MARK='# 由 deploy/relay/install-relay.sh 生成'

say() { printf '==> %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }
warn() { printf '注意：%s\n' "$*" >&2; }
die() { printf '错误：%s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
用法：sudo bash install-relay.sh 虚拟机的WireGuard公钥 [选项]
  虚拟机的公钥：在虚拟机上运行 deploy/vm/setup-wireguard.sh 打印出来的那一串。
选项：
  --https-port 443        对外的 HTTPS 端口（和虚拟机上 install.sh relay 的端口一致）
  --wg-port 51820         WireGuard 监听的 UDP 端口（和虚拟机上 setup-wireguard.sh 的 --port 一致）
  --relay-addr 10.8.0.1   中转在隧道里的地址
  --vm-addr 10.8.0.2      虚拟机在隧道里的地址
  --mtu 1380
  --netease-port 8443     网易接口经中转的端口（只在隧道地址上监听）
  --resolver 'IP …'       转发网易接口用的 DNS（IPv4，空格分开）；不写取 /etc/resolv.conf 里的
EOF
  exit 2
}

is_ipv4() {
  [[ $1 =~ ^(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})$ ]] || return 1
  local i
  for i in 1 2 3 4; do
    if ((BASH_REMATCH[i] > 255)); then return 1; fi
  done
}
# 隧道地址只能是内网（10/8、172.16/12、192.168/16）或运营商级 NAT（100.64/10）的地址：填了公网地址，wg-quick 会把它加进路由表。
is_tunnel_ipv4() {
  is_ipv4 "$1" || return 1
  local a b
  IFS=. read -r a b _ _ <<<"$1"
  ((a == 10)) || ((a == 172 && b >= 16 && b <= 31)) || ((a == 192 && b == 168)) || ((a == 100 && b >= 64 && b <= 127))
}
is_port() { [[ $1 =~ ^[1-9][0-9]{0,4}$ ]] && (($1 <= 65535)); }
is_wg_key() { [[ $1 =~ ^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw480]=$ ]]; }

# ---------------------------------------------------------------------------
# 参数
# ---------------------------------------------------------------------------

HTTPS_PORT=443 WG_PORT=51820 RELAY_ADDR=10.8.0.1 VM_ADDR=10.8.0.2 MTU=1380 VM_PUB='' NETEASE_PORT=8443 RESOLVER_OPT=''
while [ $# -gt 0 ]; do
  case $1 in
    -h | --help) usage ;;
    --https-port | --wg-port | --relay-addr | --vm-addr | --mtu | --netease-port | --resolver)
      [ $# -ge 2 ] || die "$1 后面要跟一个值。"
      case $1 in
        --https-port) HTTPS_PORT=$2 ;;
        --wg-port) WG_PORT=$2 ;;
        --relay-addr) RELAY_ADDR=$2 ;;
        --vm-addr) VM_ADDR=$2 ;;
        --mtu) MTU=$2 ;;
        --netease-port) NETEASE_PORT=$2 ;;
        --resolver) RESOLVER_OPT=$2 ;;
      esac
      shift 2
      ;;
    -*) die "不认识的选项 $1（见 --help）。" ;;
    *)
      [ -z "$VM_PUB" ] || usage
      VM_PUB=$1
      shift
      ;;
  esac
done
[ -n "$VM_PUB" ] || usage
is_wg_key "$VM_PUB" || die "虚拟机公钥的格式不对（应该是 44 个字符、以 = 结尾，虚拟机上 setup-wireguard.sh 打印的那一串）。"
is_port "$HTTPS_PORT" || die "--https-port 应该是 1–65535 的整数，实际是「$HTTPS_PORT」。"
if [ "$HTTPS_PORT" != 443 ] && { ((HTTPS_PORT < 1024)) || [ "$HTTPS_PORT" = 8000 ]; }; then
  die "--https-port 用 443，或者 1024–65535 之间的端口（不能是 8000），和虚拟机上 install.sh relay 的端口一致。"
fi
is_port "$WG_PORT" || die "--wg-port 应该是 1–65535 的整数，实际是「$WG_PORT」。"
is_tunnel_ipv4 "$RELAY_ADDR" || die "--relay-addr 应该是内网 IPv4 地址（10.x、172.16–31.x、192.168.x 或 100.64–127.x），实际是「$RELAY_ADDR」。"
is_tunnel_ipv4 "$VM_ADDR" || die "--vm-addr 应该是内网 IPv4 地址（10.x、172.16–31.x、192.168.x 或 100.64–127.x），实际是「$VM_ADDR」。"
if [ "$VM_ADDR" = "$RELAY_ADDR" ]; then die "--vm-addr 和 --relay-addr 不能相同。"; fi
[[ $MTU =~ ^[0-9]{3,4}$ ]] && ((MTU >= 1280 && MTU <= 1500)) || die "--mtu 应该在 1280–1500 之间，实际是「$MTU」。"
is_port "$NETEASE_PORT" && ((NETEASE_PORT >= 1024)) || die "--netease-port 用 1024–65535 之间的端口，实际是「$NETEASE_PORT」。"
if [ "$NETEASE_PORT" = "$HTTPS_PORT" ]; then die "--netease-port 不能和 --https-port 相同（$HTTPS_PORT 对全世界开放）。"; fi

# ---------------------------------------------------------------------------
# 工具
# ---------------------------------------------------------------------------

# render 模板 输出 名字=值…：把模板里的 @名字@ 换成值（原样替换，不解释任何特殊字符）。
render() {
  local tmpl=$1 out=$2 text pair
  shift 2
  text=$(<"$tmpl") || die "读不了 $tmpl。"
  for pair in "$@"; do
    text=${text//"@${pair%%=*}@"/"${pair#*=}"}
  done
  if [[ $text == *@[A-Z_]*@* ]]; then die "模板 $tmpl 里还有没有填的 @名字@。"; fi
  printf '%s\n' "$text" >"$out" || die "写不了 $out。"
}

# put 源 目标 权限：把目标换成源的内容（同目录的临时文件 + 改名），属主 root、权限按给的。
# 结果在 PUT_RESULT：same（内容、属主、权限都没变）、fixed（内容没变，改了属主或权限）、changed（换了内容）。
# 任何一步失败都直接停下，原来的目标文件不动。
PUT_RESULT=''
put() {
  local src=$1 dst=$2 mode=$3 tmp
  [ -f "$src" ] || die "内部错误：$src 不存在。"
  if [ -f "$dst" ] && [ ! -L "$dst" ] && cmp -s "$src" "$dst"; then
    if [ "$(stat -c '%u %a' "$dst")" = "0 $mode" ]; then PUT_RESULT=same; return 0; fi
    chown root:root "$dst" && chmod "$mode" "$dst" || die "改不了 $dst 的属主和权限。"
    PUT_RESULT=fixed
    return 0
  fi
  tmp=$(mktemp "$(dirname "$dst")/.$(basename "$dst").XXXXXX") || die "在 $(dirname "$dst") 里建不了临时文件。"
  if ! { cat "$src" >"$tmp" && chown root:root "$tmp" && chmod "$mode" "$tmp" && mv -fT "$tmp" "$dst"; }; then
    rm -f "$tmp"
    die "写 $dst 失败，原来的文件没有动。"
  fi
  PUT_RESULT=changed
}

# loaded_is 名字 文件：这个服务上一次启动成功时加载的，就是现在这份文件（按摘要比）。
loaded_is() {
  local want
  want=$(sha256sum <"$2" | cut -d' ' -f1) || return 1
  [ "$(cat "$STATE/loaded-$1" 2>/dev/null)" = "$want" ]
}

# mark_loaded 名字 文件：服务按这份文件启动成功了，记下它的摘要。写不了只提醒：下次会多重启一次。
mark_loaded() {
  if ! { sha256sum <"$2" | cut -d' ' -f1 >"$STATE/loaded-$1.new" && mv -fT "$STATE/loaded-$1.new" "$STATE/loaded-$1"; }; then
    rm -f "$STATE/loaded-$1.new"
    warn "写不了 $STATE/loaded-$1：下次运行会多重启一次 $1。"
  fi
}

# save_copy 文件 名字：改之前把原件存进 $STATE/prev/（root 私有）。原来没有时记一个空标记。
save_copy() {
  local src=$1 name=$2
  rm -f "$STATE/prev/$name" "$STATE/prev/$name.absent"
  if [ -e "$src" ]; then
    cp -a "$src" "$STATE/prev/$name" || die "没能留底 $src。"
  else
    : >"$STATE/prev/$name.absent" || die "没能留底 $src。"
  fi
}

# restore_copy 文件 名字：放回 save_copy 留的原件。返回非 0 表示没放回去。
restore_copy() {
  local dst=$1 name=$2
  if [ -e "$STATE/prev/$name.absent" ]; then
    rm -f "$dst"
  else
    cp -a "$STATE/prev/$name" "$dst.arris-restore" && mv -fT "$dst.arris-restore" "$dst"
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

check_port() {  # check_port 端口：被 nginx 以外的程序占着就停下
  local names name
  names=$(port_users "$1") || die "运行 ss 失败，判断不了端口 $1 有没有被占用。"
  while IFS= read -r name; do
    if [ -z "$name" ] || [ "$name" = nginx ]; then continue; fi
    if [ "$name" = '?' ]; then die "端口 $1 上有监听，但看不出是哪个程序：sudo ss -ltnp 'sport = :$1'"; fi
    die "端口 $1 已经被 $name 占用：这台机器要专门做中转，先停掉它（sudo systemctl disable --now 它的服务）。"
  done <<<"$names"
}

# listen_addrs 端口：在这个端口上监听的本地地址（去重），一行一个，例如 10.8.0.1:8443、0.0.0.0:443。
listen_addrs() {
  local out
  out=$(ss -Hltn) || return 1
  awk -v suffix=":$1" 'substr($4, length($4) - length(suffix) + 1) == suffix { print $4 }' <<<"$out" | sort -u
}

# nginx_ready：生成的配置里的监听都在、都是 nginx：80、HTTPS 端口，和只在隧道地址上的网易接口端口。
nginx_ready() {
  local p names
  for p in 80 "$HTTPS_PORT" "$NETEASE_PORT"; do
    names=$(port_users "$p") || return 1
    [ "$names" = nginx ] || return 1
  done
  [ "$(listen_addrs "$NETEASE_PORT")" = "$RELAY_ADDR:$NETEASE_PORT" ]
}

# 重载是异步的（systemctl reload 只是给 nginx 发信号）：等新配置的监听出现，最多 10 秒。
wait_nginx_ready() {
  local i
  for i in 1 2 3 4 5 6 7 8 9 10; do
    if nginx_ready; then return 0; fi
    if [ "$i" != 10 ]; then sleep 1; fi
  done
  return 1
}

# pick_resolvers：转发网易接口时 nginx 用的 DNS，放在 RESOLVERS（空格分开）。--resolver 给了就用它，
# 否则取 /etc/resolv.conf 里 IPv4 的 nameserver。nginx 自己查 DNS、不读 resolv.conf，所以要写进配置。
RESOLVERS=''
pick_resolvers() {
  local -a list=() parts=()
  local a key
  if [ -n "$RESOLVER_OPT" ]; then
    read -r -a parts <<<"${RESOLVER_OPT//,/ }"
    for a in "${parts[@]}"; do
      is_ipv4 "$a" || die "--resolver 里的「$a」不是 IPv4 地址。"
      list+=("$a")
    done
  else
    [ -r /etc/resolv.conf ] || die "读不了 /etc/resolv.conf：用 --resolver 指定 DNS。"
    while read -r key a _ || [ -n "$key" ]; do
      if [ "$key" = nameserver ] && is_ipv4 "$a"; then list+=("$a"); fi
    done </etc/resolv.conf
  fi
  [ ${#list[@]} -gt 0 ] ||
    die "没有可用的 DNS（/etc/resolv.conf 里没有 IPv4 的 nameserver）：用 --resolver 指定，例如阿里云内网 DNS --resolver '100.100.2.136 100.100.2.138'。"
  if [ ${#list[@]} -gt 3 ]; then list=("${list[@]:0:3}"); fi
  RESOLVERS="${list[*]}"
}

# trusted_path 路径：它和所有上级目录都归 root、组和其他人不可写、不是符号链接。
trusted_path() {
  local p=$1 st
  while :; do
    if [ -L "$p" ]; then return 1; fi
    st=$(stat -c '%u %a' -- "$p") || return 1
    [ "${st%% *}" = 0 ] || return 1
    (((8#${st#* } & 8#022) == 0)) || return 1
    if [ "$p" = / ]; then return 0; fi
    p=$(dirname -- "$p")
  done
}

# ---------------------------------------------------------------------------
# 1–4
# ---------------------------------------------------------------------------

preflight() {
  [ "$(id -u)" = 0 ] || die "请用 root 运行：sudo bash $0 …"
  if ! command -v systemctl >/dev/null || [ ! -d /run/systemd/system ]; then die "这台机器没有在用 systemd。"; fi
  local c
  for c in ss flock cmp stat mktemp apt-get; do
    command -v "$c" >/dev/null || die "缺少命令 $c。先装：sudo apt install iproute2 util-linux coreutils diffutils"
  done
  trusted_path "$HERE" ||
    die "包要解在 root 私有的目录里（路径上每一级都归 root、别人不可写），见手册第 3 节。现在在 $HERE。"
  local f
  for f in nginx.conf wg0.conf 20-arris-wg.conf; do
    [ -f "$HERE/$f" ] || die "没找到 $HERE/$f：在解开的发布包里运行这个脚本。"
  done
  local id='' ver=''
  if [ -r /etc/os-release ]; then
    id=$(sed -n 's/^ID=//p' /etc/os-release | tr -d '"')
    ver=$(sed -n 's/^VERSION_ID=//p' /etc/os-release | tr -d '"')
  fi
  if [ "$id" != debian ] || [ "$ver" != 13 ]; then
    warn "这个脚本按 Debian 13 写的，这台机器是 ${id:-未知} ${ver}，继续，但没有验证过。"
  fi
  exec 9>/run/arris-relay-install.lock
  flock -n 9 || die "另一个 install-relay.sh 正在运行。"
  install -d -m 700 "$STATE" "$STATE/prev"
}

install_packages() {
  say "安装软件"
  check_port 80
  check_port "$HTTPS_PORT"
  check_port "$NETEASE_PORT"
  apt-get update -q || die "apt-get update 失败。"
  apt-get install -y -q wireguard-tools nginx libnginx-mod-stream nftables unattended-upgrades curl ||
    die "装软件失败（上面是 apt 的输出）。"
}

setup_wireguard() {
  say "WireGuard"
  install -d -m 700 -o root -g root /etc/wireguard
  if [ -e "$WG_KEY" ] && [ ! -s "$WG_KEY" ]; then die "$WG_KEY 是空文件：先查明原因（sudo ls -l $WG_KEY）。"; fi
  if [ ! -e "$WG_KEY" ]; then
    local tmp
    tmp=$(umask 077 && mktemp /etc/wireguard/.wg0.key.XXXXXX) || die "建不了临时文件。"
    if ! { wg genkey >"$tmp" && mv -T "$tmp" "$WG_KEY"; }; then rm -f "$tmp"; die "生成中转的私钥失败。"; fi
    info "已生成中转的私钥：$WG_KEY"
  fi
  [ "$(stat -c '%u' "$WG_KEY")" = 0 ] || die "$WG_KEY 不归 root：先查明原因。"
  chmod 600 "$WG_KEY"
  RELAY_PUB=$(wg pubkey <"$WG_KEY") || die "从 $WG_KEY 算不出公钥：文件内容不对。"
  if [ "$RELAY_PUB" = "$VM_PUB" ]; then die "填的是中转自己的公钥，不是虚拟机的。"; fi
  if [ -e "$WG_CONF" ] && ! head -n1 "$WG_CONF" | grep -qF "$MARK"; then
    die "$WG_CONF 已经存在、不是这个脚本生成的：这台机器要专门做中转，先把它挪走（sudo mv $WG_CONF /root/）。"
  fi
  local new
  new=$(umask 077 && mktemp "$STATE/wg0.conf.XXXXXX")
  render "$HERE/wg0.conf" "$new" RELAY_ADDR="$RELAY_ADDR" WG_PORT="$WG_PORT" PRIVATE_KEY="$(cat "$WG_KEY")" \
    MTU="$MTU" VM_PUBLIC_KEY="$VM_PUB" VM_ADDR="$VM_ADDR"
  # 开机启用放在写文件之前：它失败时什么都还没改。
  systemctl enable -q wg-quick@wg0 || { rm -f "$new"; die "没能把 wg-quick@wg0 设成开机启动。"; }
  save_copy "$WG_CONF" wg0.conf
  put "$new" "$WG_CONF" 600
  rm -f "$new"
  local action=''
  if ! systemctl is-active -q wg-quick@wg0; then
    action=start
  elif [ "$PUT_RESULT" = changed ] || ! loaded_is wg0 "$WG_CONF"; then
    action=restart
  fi
  if [ -z "$action" ] || systemctl "$action" wg-quick@wg0; then
    mark_loaded wg0 "$WG_CONF"
  else
    rm -f "$STATE/loaded-wg0"
    warn "隧道没能按新配置启动，放回原来的配置……"
    if restore_copy "$WG_CONF" wg0.conf; then
      if [ -e "$WG_CONF" ]; then systemctl restart wg-quick@wg0 || true; else systemctl stop wg-quick@wg0 || true; fi
      die "隧道没能按新配置启动：已放回原来的 $WG_CONF（wg-quick@wg0 现在：$(systemctl is-active wg-quick@wg0)）。看 sudo journalctl -u wg-quick@wg0 -n 30"
    fi
    die "隧道没能按新配置启动，放回原来的 $WG_CONF 也失败了：原件在 $STATE/prev/wg0.conf。"
  fi
  info "隧道已启动（中转 $RELAY_ADDR ⇄ 虚拟机 $VM_ADDR，UDP $WG_PORT）。"
}

setup_nginx() {
  say "nginx（只做四层转发）"
  local new
  new=$(mktemp "$STATE/nginx.conf.XXXXXX")
  render "$HERE/nginx.conf" "$new" HTTPS_PORT="$HTTPS_PORT" VM_ADDR="$VM_ADDR" RELAY_ADDR="$RELAY_ADDR" \
    NETEASE_PORT="$NETEASE_PORT" RESOLVERS="$RESOLVERS"
  if ! nginx -t -q -c "$new" 2>"$STATE/nginx-test.log"; then
    cat "$STATE/nginx-test.log" >&2
    rm -f "$new"
    die "生成的 nginx 配置没有通过 nginx -t（上面是原因），nginx 没有改。"
  fi
  if [ ! -e /etc/nginx/nginx.conf.orig-arris ] && [ -f "$NGINX_CONF" ]; then
    cp -a "$NGINX_CONF" /etc/nginx/nginx.conf.orig-arris || die "没能留底 $NGINX_CONF。"
  fi
  systemctl enable -q nginx || { rm -f "$new"; die "没能把 nginx 设成开机启动。"; }
  # 开机时排在隧道之后：新配置有一段绑定在隧道地址上（20-arris-wg.conf 里写了原因）。只影响开机和自动重试，不影响现在的进程。
  install -d -m 755 "$(dirname "$NGINX_DROPIN")" || { rm -f "$new"; die "建不了 $(dirname "$NGINX_DROPIN")。"; }
  put "$HERE/20-arris-wg.conf" "$NGINX_DROPIN" 644
  if [ "$PUT_RESULT" = changed ]; then
    systemctl daemon-reload || { rm -f "$new"; die "systemctl daemon-reload 失败。"; }
  fi
  save_copy "$NGINX_CONF" nginx.conf
  put "$new" "$NGINX_CONF" 644
  rm -f "$new"
  if [ "$PUT_RESULT" = changed ] || ! systemctl is-active -q nginx || ! loaded_is nginx "$NGINX_CONF" || ! nginx_ready; then
    # 在运行的就重载：网页、拉取正在用的连接不断开，新配置没能生效时旧的照常在跑。没在运行的才启动。
    local action=restart
    if systemctl is-active -q nginx; then action=reload; fi
    if systemctl "$action" nginx && wait_nginx_ready; then
      mark_loaded nginx "$NGINX_CONF"
    else
      rm -f "$STATE/loaded-nginx"
      warn "nginx 没能按新配置运行（$action），放回原来的配置……"
      if restore_copy "$NGINX_CONF" nginx.conf; then
        if systemctl is-active -q nginx; then systemctl reload nginx || true; else systemctl restart nginx || true; fi
        die "nginx 没能按新配置运行：已放回原来的 $NGINX_CONF（nginx 现在：$(systemctl is-active nginx)）。看 sudo journalctl -u nginx -n 30、sudo tail -n 30 /var/log/nginx/error.log；隧道地址 $RELAY_ADDR 要在 wg0 上（ip -4 addr show wg0）"
      fi
      die "nginx 没能按新配置运行，放回原来的配置也失败了：原件在 $STATE/prev/nginx.conf。"
    fi
  fi
  info "TCP $HTTPS_PORT、80 → $VM_ADDR（每条连接带 PROXY 头）。"
  info "网易接口：隧道 $RELAY_ADDR:$NETEASE_PORT，按 SNI 转到网易主机的 443（DNS $RESOLVERS）。"
}

setup_sysctl() {
  say "停用 IP 转发"
  local new
  new=$(mktemp "$STATE/sysctl.XXXXXX")
  cat >"$new" <<'EOF'
# 由 install-relay.sh 生成。中转只由 nginx 发起新连接，不转发数据包。
net.ipv4.ip_forward = 0
net.ipv6.conf.all.forwarding = 0
EOF
  put "$new" "$SYSCTL_FILE" 644
  rm -f "$new"
  # 只套用这一个文件：sysctl --system 会把别的配置文件也重读一遍。
  sysctl -q -p "$SYSCTL_FILE" >/dev/null || die "sysctl -p $SYSCTL_FILE 失败。"
  if [ "$(sysctl -n net.ipv4.ip_forward)" != 0 ]; then
    warn "net.ipv4.ip_forward 仍然是 1：另有配置启用了它（grep -r ip_forward /etc/sysctl.conf /etc/sysctl.d/）。"
  fi
}

# 文件写不了才停下（put）；内核不接受（没有 tcp_bbr 模块、在容器里不让改内核参数）只提醒，接着往下做。
# 文件名和虚拟机上 setup-wireguard.sh 写的一样：已经手工加过同名文件的，内容一样不动，不一样换成这一份。
BBR_ON=0
setup_bbr() {
  say "TCP 拥塞控制改用 BBR"
  local new had=0 cc qdisc
  new=$(mktemp "$STATE/bbr.XXXXXX")
  cat >"$new" <<'EOF'
# 由 install-relay.sh 生成。跨境隧道丢包时默认的 CUBIC 很慢，改用 BBR（配 fq 队列）。
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr
EOF
  if [ -e "$BBR_FILE" ]; then had=1; fi
  put "$new" "$BBR_FILE" 644
  rm -f "$new"
  if [ "$PUT_RESULT" = changed ]; then
    if [ "$had" = 1 ]; then info "$BBR_FILE 原来的内容不一样，已换成脚本的。"; else info "已写入 $BBR_FILE"; fi
  fi
  # 只套用这一个文件（同上）。设成 bbr、fq 时内核自己加载 tcp_bbr、sch_fq 模块；设不上的原因 sysctl 自己会打印。
  sysctl -q -p "$BBR_FILE" >/dev/null || true
  cc=$(sysctl -n net.ipv4.tcp_congestion_control 2>/dev/null) || cc=''
  qdisc=$(sysctl -n net.core.default_qdisc 2>/dev/null) || qdisc=''
  if [ "$cc" = bbr ] && [ "$qdisc" = fq ]; then
    BBR_ON=1
    info "拥塞控制 bbr，默认队列 fq。"
  else
    warn "BBR 没有生效：内核里拥塞控制是「${cc:-读不到}」、默认队列是「${qdisc:-读不到}」（要的是 bbr、fq）。$BBR_FILE 已写好，安装接着往下做。查原因：sudo modprobe tcp_bbr && sudo sysctl -p $BBR_FILE"
  fi
}

setup_auto_updates() {
  say "自动安全更新"
  # 和 dpkg-reconfigure unattended-upgrades 回答"是"的效果一样；默认只自动装安全更新。
  local new
  new=$(mktemp "$STATE/auto.XXXXXX")
  printf 'APT::Periodic::Update-Package-Lists "1";\nAPT::Periodic::Unattended-Upgrade "1";\n' >"$new"
  put "$new" /etc/apt/apt.conf.d/20auto-upgrades 644
  rm -f "$new"
  info "已启用（内核更新后要找时间重启，WireGuard 跟着内核走）。"
}

# ---------------------------------------------------------------------------

RELAY_PUB=''
preflight
pick_resolvers
install_packages
setup_wireguard
setup_nginx
setup_sysctl
setup_bbr
setup_auto_updates

echo
say "中转装好了。中转的 WireGuard 公钥："
echo
echo "    $RELAY_PUB"
echo
if [ "$BBR_ON" = 1 ]; then
  echo "TCP 拥塞控制：bbr（默认队列 fq）。"
else
  echo "TCP 拥塞控制：BBR 没有生效，见上面的「注意」。"
fi
echo
echo "接下来："
echo "  1. 云服务商的安全组放行入站：TCP 80、TCP $HTTPS_PORT、UDP $WG_PORT；SSH 只放行管理员的 IP。"
echo "  2. 在虚拟机上接通隧道：sudo bash 包/deploy/vm/setup-wireguard.sh 中转公网IP $RELAY_PUB（deploy/RELAY.md 第 6 节）"
echo "  3. 中转的防火墙（deploy/RELAY.md 5.2）、SSH 加固（deploy/RELAY.md 5.3）：人工步骤，保留当前连接，从新连接验证后才保留。"
echo "  4. 网易接口经中转（可选，deploy/RELAY.md 5.4）：防火墙要是这一版的模板（放行虚拟机经隧道连 TCP $NETEASE_PORT）；"
echo "     虚拟机的 /etc/arris/arris.env 加 ARRIS_NETEASE_RELAY=$RELAY_ADDR:$NETEASE_PORT、重启平台，再在平台里把出口改成经中转。"
