#!/usr/bin/env bash
# 虚拟机这一侧的 WireGuard 隧道（虚拟机主动连到中转）。分两步，中间要去中转上装一次：
#
#   第一步  sudo bash setup-wireguard.sh
#           生成本机的密钥（已有就不动），打印本机公钥。把公钥抄给中转：install-relay.sh 这个公钥
#   第二步  sudo bash setup-wireguard.sh 中转公网IP 中转公钥
#           写 /etc/wireguard/wg0.conf，启动隧道并设成开机自启，等一次新的握手，ping 中转的隧道地址。
#
# 可选参数（写在最后）：--vm-addr 10.8.0.2  --relay-addr 10.8.0.1  --port 51820  --mtu 1380
# --port 要和中转上 install-relay.sh 的 --wg-port 一致。
# 两步都先把 TCP 拥塞控制设成 BBR：写 /etc/sysctl.d/99-zz-arris-bbr.conf（没变不动），套用后读回核对；内核不接受时只提醒。
# 重复运行没有副作用；配置没变就不重启隧道。私钥在 /etc/wireguard/wg0.key（只有 root 能读），不要发给任何人。
# 新配置起不来时放回原来的配置、按原来的配置重启，然后停下。
set -euo pipefail
umask 077
export LC_ALL=C.UTF-8 PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

readonly KEY=/etc/wireguard/wg0.key
readonly CONF=/etc/wireguard/wg0.conf
readonly PREV=/etc/wireguard/.wg0.conf.prev
readonly LOADED=/etc/wireguard/.wg0.loaded
readonly MARK='# 由 deploy/vm/setup-wireguard.sh 生成'
readonly BBR_FILE=/etc/sysctl.d/99-zz-arris-bbr.conf

die() { printf '错误：%s\n' "$*" >&2; exit 1; }
say() { printf '==> %s\n' "$*"; }
warn() { printf '注意：%s\n' "$*" >&2; }

usage() {
  cat <<'EOF'
用法：
  sudo bash setup-wireguard.sh                        第一步：生成本机密钥，打印本机公钥
  sudo bash setup-wireguard.sh 中转公网IP 中转公钥      第二步：写配置、启动隧道、等握手
可选参数（写在最后）：--vm-addr 10.8.0.2  --relay-addr 10.8.0.1  --port 51820  --mtu 1380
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
# WireGuard 公钥：32 字节的标准 Base64，44 个字符，最后一个是 =。
is_wg_key() { [[ $1 =~ ^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw480]=$ ]]; }
is_port() { [[ $1 =~ ^[1-9][0-9]{0,4}$ ]] && (($1 <= 65535)); }

VM_ADDR=10.8.0.2 RELAY_ADDR=10.8.0.1 PORT=51820 MTU=1380
declare -a POS=()
while [ $# -gt 0 ]; do
  case $1 in
    -h | --help) usage ;;
    --vm-addr | --relay-addr | --port | --mtu)
      [ $# -ge 2 ] || die "$1 后面要跟一个值。"
      case $1 in
        --vm-addr) VM_ADDR=$2 ;;
        --relay-addr) RELAY_ADDR=$2 ;;
        --port) PORT=$2 ;;
        --mtu) MTU=$2 ;;
      esac
      shift 2
      ;;
    -*) die "不认识的选项 $1（见 --help）" ;;
    *) POS+=("$1"); shift ;;
  esac
done
is_tunnel_ipv4 "$VM_ADDR" || die "--vm-addr 应该是内网 IPv4 地址（10.x、172.16–31.x、192.168.x 或 100.64–127.x），实际是「$VM_ADDR」。"
is_tunnel_ipv4 "$RELAY_ADDR" || die "--relay-addr 应该是内网 IPv4 地址（10.x、172.16–31.x、192.168.x 或 100.64–127.x），实际是「$RELAY_ADDR」。"
is_port "$PORT" || die "--port 应该是 1–65535 的整数，实际是「$PORT」。"
[[ $MTU =~ ^[0-9]{3,4}$ ]] && ((MTU >= 1280 && MTU <= 1500)) || die "--mtu 应该在 1280–1500 之间，实际是「$MTU」。"
if [ "$VM_ADDR" = "$RELAY_ADDR" ]; then die "--vm-addr 和 --relay-addr 不能相同。"; fi

[ "$(id -u)" = 0 ] || die "请用 root 运行：sudo bash $0 …"
# 脚本和它所在的每一级目录都要归 root、别人不可写（包解在 root 私有的目录里，手册第 3 节）。
p=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
while :; do
  st=$(stat -c '%u %a' -- "$p") || die "读不了 $p。"
  if [ -L "$p" ] || [ "${st%% *}" != 0 ] || (((8#${st#* } & 8#022) != 0)); then
    die "包要解在 root 私有的目录里（路径上每一级都归 root、别人不可写），见手册第 3 节。$p 不符合。"
  fi
  if [ "$p" = / ]; then break; fi
  p=$(dirname -- "$p")
done
command -v wg >/dev/null || die "没有 wg 命令：先 sudo apt install wireguard-tools"
command -v flock >/dev/null || die "没有 flock 命令（util-linux）。"

exec 9>/run/arris-wireguard.lock
flock -n 9 || die "另一个 setup-wireguard.sh 正在运行。"

install -d -m 700 -o root -g root /etc/wireguard
if [ -e "$KEY" ] && [ ! -s "$KEY" ]; then die "$KEY 是空文件：先查明原因（sudo ls -l $KEY）。"; fi
if [ ! -e "$KEY" ]; then
  tmp=$(mktemp /etc/wireguard/.wg0.key.XXXXXX) || die "建不了临时文件。"
  if ! { wg genkey >"$tmp" && mv -T "$tmp" "$KEY"; }; then rm -f "$tmp"; die "生成本机的私钥失败。"; fi
  say "已生成本机的 WireGuard 私钥：$KEY"
fi
[ "$(stat -c %u "$KEY")" = 0 ] || die "$KEY 不归 root：先查明原因。"
chmod 600 "$KEY"
MY_PUB=$(wg pubkey <"$KEY") || die "从 $KEY 算不出公钥：文件内容不对。"

# 文件写不了才停下；内核不接受（没有 tcp_bbr 模块、在容器里不让改内核参数）只提醒，接着往下做。
# 文件名和中转上 install-relay.sh 写的一样：已经手工加过同名文件的，内容一样不动，不一样换成这一份。
BBR_ON=0
setup_bbr() {
  local tmp had=0 cc qdisc
  [ -d /etc/sysctl.d ] || install -d -m 755 -o root -g root /etc/sysctl.d || die "建不了目录 /etc/sysctl.d。"
  tmp=$(mktemp /etc/sysctl.d/.99-zz-arris-bbr.conf.XXXXXX) || die "在 /etc/sysctl.d 里建不了临时文件。"
  cat >"$tmp" <<'EOF' || { rm -f "$tmp"; die "写临时文件 $tmp 失败。"; }
# 由 setup-wireguard.sh 生成。跨境隧道丢包时默认的 CUBIC 很慢，改用 BBR（配 fq 队列）。
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr
EOF
  if [ -f "$BBR_FILE" ] && [ ! -L "$BBR_FILE" ] && cmp -s "$tmp" "$BBR_FILE"; then
    rm -f "$tmp"
    if [ "$(stat -c '%u %a' "$BBR_FILE")" != "0 644" ]; then
      chown root:root "$BBR_FILE" && chmod 644 "$BBR_FILE" || die "改不了 $BBR_FILE 的属主和权限。"
    fi
  else
    if [ -e "$BBR_FILE" ]; then had=1; fi
    if ! { chown root:root "$tmp" && chmod 644 "$tmp" && mv -fT "$tmp" "$BBR_FILE"; }; then
      rm -f "$tmp"
      die "写 $BBR_FILE 失败，原来的文件没有动。"
    fi
    if [ "$had" = 1 ]; then say "$BBR_FILE 原来的内容不一样，已换成脚本的。"; else say "已写入 $BBR_FILE"; fi
  fi
  # 只套用这一个文件：sysctl --system 会把别的配置文件也重读一遍。设成 bbr、fq 时内核自己加载 tcp_bbr、sch_fq 模块；
  # 设不上的原因 sysctl 自己会打印。
  sysctl -q -p "$BBR_FILE" >/dev/null || true
  cc=$(sysctl -n net.ipv4.tcp_congestion_control 2>/dev/null) || cc=''
  qdisc=$(sysctl -n net.core.default_qdisc 2>/dev/null) || qdisc=''
  if [ "$cc" = bbr ] && [ "$qdisc" = fq ]; then
    BBR_ON=1
    say "TCP 拥塞控制 bbr，默认队列 fq。"
  else
    warn "BBR 没有生效：内核里拥塞控制是「${cc:-读不到}」、默认队列是「${qdisc:-读不到}」（要的是 bbr、fq）。$BBR_FILE 已写好，脚本接着往下做。查原因：sudo modprobe tcp_bbr && sudo sysctl -p $BBR_FILE"
  fi
}
setup_bbr

if [ ${#POS[@]} -eq 0 ]; then
  say "本机（虚拟机）的 WireGuard 公钥："
  echo
  echo "    $MY_PUB"
  echo
  echo "下一步：装中转（在中转上：sudo bash 包/deploy/relay/install-relay.sh $MY_PUB），"
  echo "它最后打印中转的公钥。然后回到这里：sudo bash $0 中转公网IP 中转公钥"
  exit 0
fi
[ ${#POS[@]} -eq 2 ] || usage

RELAY_IP=${POS[0]} RELAY_PUB=${POS[1]}
is_ipv4 "$RELAY_IP" || die "中转公网IP 应该是 IPv4 地址（如 203.0.113.10），实际是「$RELAY_IP」。Endpoint 写 IP 不写域名：wg-quick 只在启动时解析一次域名。"
is_wg_key "$RELAY_PUB" || die "中转公钥的格式不对（应该是 44 个字符、以 = 结尾，中转上 install-relay.sh 最后打印的那一串）。"
if [ "$RELAY_PUB" = "$MY_PUB" ]; then die "这是本机自己的公钥，不是中转的。要填中转上 install-relay.sh 最后打印的那一串。"; fi
if [ -e "$CONF" ] && ! head -n 1 "$CONF" | grep -qF "$MARK"; then
  die "$CONF 已经存在、不是这个脚本生成的：先把它挪走（sudo mv $CONF /root/）。"
fi

new=$(mktemp /etc/wireguard/.wg0.conf.XXXXXX) || die "建不了临时文件。"
trap 'rm -f "$new"' EXIT
cat >"$new" <<EOF
$MARK，重新运行会覆盖。权限 600：里面有本机的私钥。
[Interface]
# 本机在隧道里的地址
Address = $VM_ADDR/32
PrivateKey = $(cat "$KEY")
# 宽带是 PPPoE 时，比默认的 1420 小一些更稳，免得大页面传到一半卡住
MTU = $MTU

[Peer]
# 中转服务器
PublicKey = $RELAY_PUB
# 写 IP，不写域名：wg-quick 只在启动时解析一次域名
Endpoint = $RELAY_IP:$PORT
# 只有中转本身走隧道；网易等其它流量照常走本机所在网络的宽带
AllowedIPs = $RELAY_ADDR/32
# 本机在 NAT 后面：每 25 秒保活一次，宽带重拨换了地址，中转也会跟着更新
PersistentKeepalive = 25
EOF
[ -s "$new" ] || die "写临时配置失败。"

# 开机启用放在写文件之前：它失败时什么都还没改。
systemctl enable -q wg-quick@wg0 || die "没能把 wg-quick@wg0 设成开机启动。"
changed=1
if [ -f "$CONF" ] && cmp -s "$new" "$CONF"; then changed=0; fi
if [ "$changed" = 1 ]; then
  rm -f "$PREV" "$PREV.absent"
  if [ -e "$CONF" ]; then cp -a "$CONF" "$PREV" || die "没能留底 $CONF。"; else : >"$PREV.absent"; fi
  chmod 600 "$new"
  mv -fT "$new" "$CONF" || die "写 $CONF 失败。"
  say "已写入 $CONF"
fi
chown root:root "$CONF"
chmod 600 "$CONF"

# 隧道上一次按哪份配置启动成功：摘要记在 $LOADED。和现在的文件对不上（上次写了文件、没重启成功）就重启。
conf_digest() { sha256sum <"$CONF" | cut -d' ' -f1; }
mark_loaded() {
  if ! { conf_digest >"$LOADED.new" && mv -fT "$LOADED.new" "$LOADED"; }; then
    rm -f "$LOADED.new"
    echo "注意：写不了 $LOADED：下次运行会多重启一次隧道。" >&2
  fi
}

# 新配置起来了、但对端、握手或 ping 不对时：不自动改回（多半是中转那边还没配好），给出回到上一份配置的命令。
back_hint() {
  if [ "$changed" != 1 ]; then return 0; fi
  if [ -e "$PREV" ]; then
    echo "  新配置在用。要回到上一份配置：sudo cp -a $PREV $CONF && sudo systemctl restart wg-quick@wg0" >&2
  elif [ -e "$PREV.absent" ]; then
    echo "  这是第一次写配置；要停掉隧道：sudo systemctl stop wg-quick@wg0" >&2
  fi
}

restore_prev() {
  if [ -e "$PREV.absent" ]; then
    rm -f "$CONF"
    systemctl stop wg-quick@wg0 || true
  elif [ -e "$PREV" ]; then
    cp -a "$PREV" "$CONF.arris-restore" && mv -fT "$CONF.arris-restore" "$CONF" || return 1
    systemctl restart wg-quick@wg0 || true
  fi
}

started=$(date +%s)
action=''
if ! systemctl is-active -q wg-quick@wg0; then
  action=start
elif [ "$changed" = 1 ] || [ "$(cat "$LOADED" 2>/dev/null)" != "$(conf_digest)" ]; then
  action=restart
fi
if [ -n "$action" ]; then
  say "$( [ "$action" = start ] && echo 启动 || echo 重启 )隧道"
  if ! systemctl "$action" wg-quick@wg0; then
    rm -f "$LOADED"
    if [ "$changed" = 1 ] && restore_prev; then
      die "隧道没能按新配置启动：已放回原来的配置（wg-quick@wg0 现在：$(systemctl is-active wg-quick@wg0)）。看 sudo journalctl -u wg-quick@wg0 -n 30"
    fi
    die "隧道没能启动：sudo journalctl -u wg-quick@wg0 -n 30"
  fi
fi
mark_loaded

peer=$(wg show wg0 peers 2>/dev/null || true)
if [ "$peer" != "$RELAY_PUB" ]; then
  printf '错误：wg0 上的对端是「%s」，不是 %s：sudo wg show wg0\n' "$peer" "$RELAY_PUB" >&2
  back_hint
  exit 1
fi

# 要一次新的握手：重启过的，握手时间要晚于这次启动；没重启的，要在最近 3 分钟以内。
fresh_after=$started
if [ -z "$action" ]; then fresh_after=$((started - 180)); fi
say "等待和中转握手（最多 30 秒）……"
ok=0
for _ in $(seq 1 30); do
  hs=$(wg show wg0 latest-handshakes 2>/dev/null | awk 'NR == 1 { print $2 }' || true)
  if [[ $hs =~ ^[0-9]+$ ]] && ((hs >= fresh_after)); then ok=1; break; fi
  sleep 1
done
if [ "$ok" = 0 ]; then
  echo
  echo "还没有握手成功。逐项检查："
  echo "  1. 中转上 install-relay.sh 已经运行，并且用的是本机公钥 $MY_PUB"
  echo "  2. 中转的云安全组放行了 UDP $PORT（中转上：sudo ss -lun | grep $PORT 只能说明它在监听）"
  echo "  3. 上面填的中转公网 IP 和中转公钥没有抄错（sudo wg show wg0 可以看到当前设置）"
  echo "  4. 本机所在的网络没有拦 UDP（换手机热点试一次可以排除）"
  back_hint
  exit 1
fi
say "隧道已握手。"
command -v ping >/dev/null || die "没有 ping 命令：sudo apt install iputils-ping，再运行一次。"
if ! ping -c 3 -W 2 "$RELAY_ADDR" >/dev/null 2>&1; then
  printf '错误：握手成功但 ping 不通中转的隧道地址 %s：核对两边的 --relay-addr、--vm-addr，以及中转的防火墙。\n' "$RELAY_ADDR" >&2
  back_hint
  exit 1
fi
say "能 ping 通中转 $RELAY_ADDR。"
if [ "$BBR_ON" = 1 ]; then
  echo "TCP 拥塞控制：bbr（默认队列 fq）。"
else
  echo "TCP 拥塞控制：BBR 没有生效，见上面的「注意」。"
fi
echo
echo "再测一下 MTU 合不合适（$MTU - 28 = $((MTU - 28))，丢包或者报 message too long 就把 --mtu 调小 20，两边都改，再运行一次）："
echo "    ping -c 3 -M do -s $((MTU - 28)) $RELAY_ADDR"
