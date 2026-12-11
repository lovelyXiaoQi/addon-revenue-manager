#!/usr/bin/env bash
# 用 Docker 验证"中转 nginx（写 PROXY 头）→ Caddy（fallback_policy require）→ 平台"这条链，以及生成的配置能通过各自的检查。
#
#   bash deploy/test/chain-test.sh release/arris-版本/arris-版本-linux-amd64.tar.gz
#
# 需要：能运行 linux/amd64 容器的 Docker；容器里能访问 Debian 的软件源和 Caddy 的官方源（dl.cloudsmith.io）。
# 国内网络慢时换 Debian 镜像：DEBIAN_MIRROR=mirrors.tuna.tsinghua.edu.cn bash deploy/test/chain-test.sh …
#
# 每次运行的容器、网络都用这次独有的名字（arris-ct-时间-进程号-…）和标签 arris.chain-test=这次的名字，
# 跑完按创建时拿到的 ID 删掉；不按名字删任何东西，不碰别人的容器和网络。镜像留着（docker image rm debian:trixie 可删）。
# 网段每次随机取（隧道 10.x.y.0/24，"公网"从三个文档专用网段里挑一个），和已有的 Docker 网络冲突时直接停下。
#
# 模拟的拓扑：
#   client ──(公网)──▶ relay：nginx stream，写 PROXY 头
#   relay ──(代替 WireGuard 隧道的 bridge 网络)──▶ vm：Caddy → 127.0.0.1:8000 平台
# Caddyfile 用 install.sh print-caddyfile 生成的那份，只把证书换成 Caddy 自签（tls internal）。
#
# 检查：
#   - Caddy 版本（只收正式版）、caddy validate（443 / 非 443、正式 / 测试环境；中转接法和直连接法）、caddy adapt 的结果
#   - nginx -t、nft -c（中转、虚拟机、直连服务器的防火墙模板）、systemd-analyze verify（平台、备份、健康检查、Caddy 加固）
#   - 直连 Caddy 的 443、80：正例和负例用同一个 URL、同一个连接目标，只差 PROXY 头。正例要成功（443 上的登录新增一条审计）；
#     负例只认连接被断开的那几种 curl 错误，而且平台没有新增审计——TLS 自己失败、连不上都不算负例通过
#   - 经中转访问：健康检查、80 端口跳转
#   - 每次登录请求各对应一条新的审计（按审计编号递增核对），里面的来访 IP 是客户端的真实 IP；
#     客户端自带的 X-Forwarded-For 不起作用；客户端自己塞的 PROXY 头不起作用
#   - 网易接口经中转：只在中转的隧道地址上监听、公网连不到；名单里的主机名原样转过去（容器里的 DNS 把它们指到
#     客户端容器里的测试 TLS 服务，一路握手到那里），名单外的（含网易的文件服务器）被断开、连 DNS 都不查。不向网易发请求
#
# 验证不了的（要上真机）：实际的 UID、PID 1、systemd 的沙箱、ACME 签发、WireGuard、重启。
# 镜像没有按摘要固定：输出里记下这次用的镜像摘要和 Caddy 版本。
set -euo pipefail

die() { printf '错误：%s\n' "$*" >&2; exit 1; }

[ $# -eq 1 ] || die "用法：bash deploy/test/chain-test.sh release/arris-版本/arris-版本-linux-amd64.tar.gz"
[ -f "$1" ] || die "找不到 $1"
PKG=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
# Git Bash 会把"容器名:/路径"这样的参数当成路径改写，docker cp 会出错：关掉改写，宿主机上的路径自己转成 Windows 写法。
if command -v cygpath >/dev/null 2>&1; then
  PKG=$(cygpath -w "$PKG")
  export MSYS_NO_PATHCONV=1
fi
command -v docker >/dev/null || die "没有 docker 命令。"
docker info >/dev/null 2>&1 || die "连不上 Docker（Docker Desktop 没开？）。"

readonly IMAGE=debian:trixie PLATFORM=linux/amd64
RUN=arris-ct-$(date +%Y%m%d%H%M%S)-$$-$RANDOM
readonly RUN LABEL="arris.chain-test=$RUN"
readonly MIRROR=${DEBIAN_MIRROR:-}

# 网段：隧道 10.(20–219).(0–249).0/24；"公网"从三个文档网段里挑。
t2=$((RANDOM % 200 + 20)) t3=$((RANDOM % 250))
readonly TUN_SUBNET=10.$t2.$t3.0/24 TUN_GW=10.$t2.$t3.254 RELAY_TUN_IP=10.$t2.$t3.1 VM_TUN_IP=10.$t2.$t3.2
pubs=(192.0.2 198.51.100 203.0.113)
p=${pubs[$((RANDOM % 3))]}
readonly PUB_SUBNET=$p.0/24 PUB_GW=$p.254 RELAY_PUB_IP=$p.10 CLIENT_IP=$p.20

declare -a CTRS=() NETS=()
cleanup() {
  local id
  for id in "${CTRS[@]}"; do docker rm -f "$id" >/dev/null 2>&1 || echo "注意：没能删掉容器 $id" >&2; done
  for id in "${NETS[@]}"; do docker network rm "$id" >/dev/null 2>&1 || echo "注意：没能删掉网络 $id" >&2; done
}
trap cleanup EXIT

net_create() {  # net_create 名字 网段 网关
  local id
  id=$(docker network create --label "$LABEL" --subnet "$2" --gateway "$3" "$RUN-$1") ||
    die "建不了网络 $2（多半和已有的 Docker 网络冲突，再跑一次会换一个网段）。"
  NETS+=("$id")
}

CTR=''
ctr_run() {  # ctr_run 名字 额外的 docker run 参数…：容器 ID 放在 CTR（不用 $(…)：那样 CTRS 记不下来）
  local name=$1
  shift
  CTR=$(docker run -d --platform "$PLATFORM" --label "$LABEL" --name "$RUN-$name" --network bridge "$@" "$IMAGE" sleep infinity) ||
    die "起不了容器 $RUN-$name。"
  CTRS+=("$CTR")
}

PASS=0 FAIL=0
declare -a RESULTS=()
ok() { PASS=$((PASS + 1)); RESULTS+=("通过  $1"); printf '  [通过] %s\n' "$1"; }
bad() { FAIL=$((FAIL + 1)); RESULTS+=("失败  $1：$2"); printf '  [失败] %s：%s\n' "$1" "$2"; }

# 在容器里用 bash 跑一段脚本（脚本从标准输入读，变量用 -e 传进去，免得多层引号）。
run_in() {
  local ctr=$1
  shift
  docker exec -i "$@" "$ctr" bash -euo pipefail -s
}

apt_install() {  # apt_install 容器 软件包…
  local ctr=$1
  shift
  run_in "$ctr" -e MIRROR="$MIRROR" -e PKGS="$*" <<'EOF'
export DEBIAN_FRONTEND=noninteractive
if [ -n "$MIRROR" ]; then sed -i "s#deb.debian.org#$MIRROR#g" /etc/apt/sources.list.d/debian.sources; fi
apt-get update -q >/dev/null
apt-get install -y -q --no-install-recommends $PKGS >/dev/null
EOF
}

echo "==> 这次运行：$RUN（隧道 $TUN_SUBNET，公网 $PUB_SUBNET）"
docker pull -q --platform "$PLATFORM" "$IMAGE" >/dev/null
echo "    镜像：$(docker image inspect --format '{{index .RepoDigests 0}}' "$IMAGE" 2>/dev/null || echo 未知)"
net_create public "$PUB_SUBNET" "$PUB_GW"
net_create tunnel "$TUN_SUBNET" "$TUN_GW"
# 先接默认网络（装软件要上网），再接两个模拟网络。
ctr_run vm
VM=$CTR
docker network connect --ip "$VM_TUN_IP" "$RUN-tunnel" "$VM"
ctr_run relay --cap-add NET_ADMIN
RELAY=$CTR
docker network connect --ip "$RELAY_PUB_IP" "$RUN-public" "$RELAY"
docker network connect --ip "$RELAY_TUN_IP" "$RUN-tunnel" "$RELAY"
ctr_run client
CLIENT=$CTR
docker network connect --ip "$CLIENT_IP" "$RUN-public" "$CLIENT"

echo "==> 装软件（几分钟）"
# openssl：客户端容器里起一个测试用的 TLS 服务；dnsmasq-base：中转容器里只认放行名单的 DNS（网易接口那几项检查用，只装程序、不起服务）
apt_install "$CLIENT" curl ca-certificates openssl
apt_install "$RELAY" nginx libnginx-mod-stream nftables curl ca-certificates iproute2 dnsmasq-base
apt_install "$VM" curl ca-certificates gnupg sqlite3 jq systemd iproute2 nftables
run_in "$VM" <<'EOF'
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' >/etc/apt/sources.list.d/caddy-stable.list
chmod o+r /usr/share/keyrings/caddy-stable-archive-keyring.gpg /etc/apt/sources.list.d/caddy-stable.list
apt-get update -q >/dev/null
DEBIAN_FRONTEND=noninteractive apt-get install -y -q caddy >/dev/null
EOF

echo "==> 放上发布包"
for c in "$VM" "$RELAY"; do
  docker cp "$PKG" "$c:/root/pkg.tar.gz"
  run_in "$c" <<'EOF'
mkdir -p /root/pkg && tar -xzf /root/pkg.tar.gz -C /root/pkg --strip-components=1 --no-same-owner
EOF
done

echo "==> 检查生成的配置"
v=$(docker exec "$VM" caddy version | awk '{ print $1 }')
v=${v#v}
echo "    Caddy：$v"
if [[ $v =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]] &&
  { ((BASH_REMATCH[1] > 2)) || { ((BASH_REMATCH[1] == 2)) && { ((BASH_REMATCH[2] > 11)) || { ((BASH_REMATCH[2] == 11)) && ((BASH_REMATCH[3] >= 1)); }; }; }; }; then
  ok "Caddy 版本 $v ≥ 2.11.1（正式版）"
else
  bad "Caddy 版本" "$v 不是 ≥ 2.11.1 的正式版"
fi

validate() {  # validate 说明 install.sh print-caddyfile 的参数…（前面可以加 STAGING=1）
  local what=$1 out
  shift
  if out=$(run_in "$VM" -e ARGS="$*" -e STAGING="${STAGING:-}" <<'EOF' 2>&1
env ${STAGING:+ACME_STAGING=$STAGING} bash /root/pkg/deploy/install.sh print-caddyfile $ARGS >/tmp/check.Caddyfile
caddy validate --config /tmp/check.Caddyfile --adapter caddyfile
EOF
  ); then ok "caddy validate：$what"; else bad "caddy validate：$what" "$(printf '%s' "$out" | tail -n 3)"; fi
}
validate "正式 443" "$RELAY_PUB_IP" "$VM_TUN_IP"
STAGING=1 validate "测试环境 8443" "$RELAY_PUB_IP" "$VM_TUN_IP" 8443
# 直连接法（install.sh direct）：域名和 IP 各一份。示例域名、示例地址只有 print-caddyfile 收。
validate "直连 域名 443" direct arris.example.com
STAGING=1 validate "直连 IP 测试环境 8443" direct "$RELAY_PUB_IP" 8443

# adapt：PROXY 头的监听包装器要挂在 隧道地址:443 和 :80 两个服务器上，并且是 REQUIRE。
if out=$(run_in "$VM" -e PUB="$RELAY_PUB_IP" -e TUN="$VM_TUN_IP" <<'EOF' 2>&1
bash /root/pkg/deploy/install.sh print-caddyfile "$PUB" "$TUN" >/root/Caddyfile.orig
caddy adapt --config /root/Caddyfile.orig --adapter caddyfile >/root/caddy.json
for port in 443 80; do
  jq -e --arg l "$TUN:$port" '[.apps.http.servers[] | select(.listen == [$l])
    | .listener_wrappers[0] | select(.wrapper == "proxy_protocol" and .fallback_policy == "REQUIRE")] | length == 1' \
    /root/caddy.json >/dev/null || { echo "$TUN:$port 上没有 REQUIRE 的 proxy_protocol"; exit 1; }
done
jq -e --arg l "$TUN:443" '[.apps.http.servers[] | select(.listen == [$l]) | .listener_wrappers[-1].wrapper] == ["tls"]' \
  /root/caddy.json >/dev/null || { echo "443 上 tls 不是最后一个包装器"; exit 1; }
EOF
); then ok "caddy adapt：PROXY 头包装器挂在 $VM_TUN_IP:443 和 :80 上（REQUIRE，在 tls 之前）"; else bad "caddy adapt" "$out"; fi

# 直连：听本机所有地址的 :443 和 :80，哪个服务器上都没有 PROXY 头的包装器。
if out=$(run_in "$VM" <<'EOF2' 2>&1
bash /root/pkg/deploy/install.sh print-caddyfile direct arris.example.com >/root/Caddyfile.direct
caddy adapt --config /root/Caddyfile.direct --adapter caddyfile >/root/caddy.direct.json
for l in :443 :80; do
  jq -e --arg l "$l" '[.apps.http.servers[] | select(.listen == [$l])] | length == 1' /root/caddy.direct.json >/dev/null ||
    { echo "没有只听 $l 的服务器"; exit 1; }
done
jq -e '[.apps.http.servers[] | (.listener_wrappers // [])[] | select(.wrapper == "proxy_protocol")] | length == 0' \
  /root/caddy.direct.json >/dev/null || { echo "直连的配置里有 proxy_protocol"; exit 1; }
EOF2
); then ok "caddy adapt（直连）：听本机所有地址的 :443 和 :80，不收 PROXY 头"; else bad "caddy adapt（直连）" "$out"; fi

# 网易接口转发的 DNS 填 127.0.0.1：后面在中转容器里起一个只认放行名单的 dnsmasq（不往外转发），不向网易发请求。
if out=$(run_in "$RELAY" -e TUN="$VM_TUN_IP" -e RTUN="$RELAY_TUN_IP" <<'EOF' 2>&1
sed -e 's/@HTTPS_PORT@/443/g' -e "s/@VM_ADDR@/$TUN/g" -e "s/@RELAY_ADDR@/$RTUN/g" -e 's/@NETEASE_PORT@/8443/g' \
  -e 's/@RESOLVERS@/127.0.0.1/g' /root/pkg/deploy/relay/nginx.conf >/etc/nginx/nginx.conf
if grep -n '@[A-Z_]*@' /etc/nginx/nginx.conf; then echo "上面这些 @名字@ 没有填"; exit 1; fi
nginx -t
EOF
); then ok "nginx -t（中转的 nginx.conf）"; else bad "nginx -t" "$(printf '%s' "$out" | tail -n 3)"; fi

if out=$(run_in "$RELAY" <<'EOF' 2>&1
# 三份模板都是改 define 用的：照默认值检查；中转的那份再照一组非默认端口检查一次。
nft -c -f /root/pkg/deploy/relay/nftables.conf
nft -c -f /root/pkg/deploy/vm/nftables.conf
nft -c -f /root/pkg/deploy/direct/nftables.conf
sed -e 's/^define arris_ssh_ports = .*/define arris_ssh_ports = { 22, 2222 }/' -e 's/^define arris_https_port = .*/define arris_https_port = 8443/' \
  /root/pkg/deploy/relay/nftables.conf >/tmp/relay.nft
nft -c -f /tmp/relay.nft
EOF
); then ok "nft -c（中转、虚拟机和直连服务器的防火墙模板）"; else bad "nft -c" "$(printf '%s' "$out" | tail -n 3)"; fi

if out=$(run_in "$VM" <<'EOF' 2>&1
useradd --system --home-dir /var/lib/arris --no-create-home --shell /usr/sbin/nologin arris 2>/dev/null || true
mkdir -p /opt/arris/releases /etc/arris /etc/systemd/system/caddy.service.d
ln -sfn /root/pkg /opt/arris/current
touch /etc/arris/arris.env
cp /root/pkg/deploy/arris.service /root/pkg/deploy/vm/arris-*.service /root/pkg/deploy/vm/arris-*.timer /etc/systemd/system/
cp /root/pkg/deploy/caddy/*.conf /etc/systemd/system/caddy.service.d/
cd /etc/systemd/system
# caddy.service 用官方包装在 /usr/lib 下的那份，/etc 下的 drop-in 会一起读进来。
systemd-analyze verify arris.service arris-backup.service arris-backup.timer arris-health.service arris-health.timer \
  /usr/lib/systemd/system/caddy.service
EOF
); then ok "systemd-analyze verify（平台、备份、健康检查、Caddy 加固）"; else bad "systemd-analyze verify" "$(printf '%s' "$out" | tail -n 5)"; fi

echo "==> 起平台、Caddy、nginx"
run_in "$VM" -e PUB="$RELAY_PUB_IP" -e TUN="$VM_TUN_IP" <<'EOF'
mkdir -p /var/lib/arris /run/caddy
# 证书换成 Caddy 自签（tls internal），不装进系统信任库；其余和生成的一样。
awk '/^\ttls \{$/ { print "\ttls internal"; skip = 1; next }
     skip && /^\t\}$/ { skip = 0; next }
     skip { next }
     { print }
     /^\tadmin / { print "\tskip_install_trust" }' /root/Caddyfile.orig >/etc/caddy/Caddyfile
export ARRIS_DATA_DIR=/var/lib/arris ARRIS_PUBLIC_ORIGIN="https://$PUB" ARRIS_LISTEN=127.0.0.1:8000
export ARRIS_TRUSTED_PROXIES=127.0.0.1,::1 ARRIS_SECRET_KEY="$(head -c 48 /dev/urandom | base64 -w0)"
# serve 在没有库时拒绝启动：先 init（和 install.sh 首次安装一样）。
/root/pkg/arris init >/var/log/arris-init.log 2>&1 || { cat /var/log/arris-init.log; exit 1; }
nohup /root/pkg/arris serve >/var/log/arris.log 2>&1 &
# 等平台起来：还没起来时的连接失败不打印，下一行最后那次检查照旧报错。
for _ in $(seq 1 30); do curl -fs -o /dev/null http://127.0.0.1:8000/api/health && break; sleep 1; done
curl -fsS -o /dev/null http://127.0.0.1:8000/api/health || { tail -n 30 /var/log/arris.log; exit 1; }
nohup caddy run --config /etc/caddy/Caddyfile --adapter caddyfile >/var/log/caddy.log 2>&1 &
for _ in $(seq 1 30); do
  case $(ss -Hltn) in *"$TUN:443"*) break ;; esac
  sleep 1
done
case $(ss -Hltn) in *"$TUN:443"*) ;; *) tail -n 30 /var/log/caddy.log; exit 1 ;; esac
EOF
run_in "$RELAY" <<'EOF'
nginx
EOF
sleep 2

echo "==> 链路检查"
# curl_rc 容器 参数…：curl 的退出码（0 = 成功）。
curl_rc() {
  local ctr=$1 rc=0
  shift
  docker exec "$ctr" curl "$@" >/dev/null 2>&1 || rc=$?
  printf '%s' "$rc"
}
# 被断开的连接：35 TLS 握手失败、52 没有回答、56 收数据失败。7（连不上）、28（超时）说明根本没连到 Caddy，不算。
refused() { case $1 in 35 | 52 | 56) return 0 ;; *) return 1 ;; esac; }

# 登录失败写一行 auth.login_failed 审计，里面的 ip 就是平台认定的来访 IP。每次请求前记下审计编号，
# 请求后只看编号更大的行：正例必须正好多出一行，负例一行都不能多（平台根本没收到这个请求）。
audit_max() { docker exec "$VM" sqlite3 /var/lib/arris/arris.db "SELECT COALESCE(MAX(id), 0) FROM audit_log;"; }
audit_new_ips() {
  docker exec "$VM" sqlite3 /var/lib/arris/arris.db     "SELECT ip FROM audit_log WHERE id > $1 AND action = 'auth.login_failed' ORDER BY id;"
}
# login_from 容器 URL 额外的 curl 参数…：发一次错误的登录，输出"curl退出码 HTTP状态"。
login_from() {
  local ctr=$1 url=$2 rc=0 code
  shift 2
  code=$(docker exec "$ctr" curl -sk --max-time 10 -o /dev/null -w '%{http_code}' -X POST     -H 'Content-Type: application/json' --data '{"username":"probe-user","password":"wrong-password-123"}'     "$@" "$url") || rc=$?
  printf '%s %s' "$rc" "$code"
}
# pair 说明 容器 URL 正例多加的参数 -- 两边都加的参数…：同一个 URL、同一个连接目标，正例和负例只差一项。
# 正例：curl 成功、4xx（不是 429）、正好新增一条审计；负例：连接被断开（35/52/56）、没有新增审计。
pair() {
  local what=$1 ctr=$2 url=$3 extra=$4 before res rc code n
  shift 5
  before=$(audit_max) || { bad "$what" "读不了审计"; return; }
  res=$(login_from "$ctr" "$url" "$extra" "$@")
  rc=${res%% *} code=${res#* }
  n=$(audit_new_ips "$before" | grep -c . || true)
  if [ "$rc" != 0 ] || ! [[ $code =~ ^4[0-9][0-9]$ ]] || [ "$code" = 429 ] || [ "$n" != 1 ]; then
    bad "$what（正例，带 $extra）" "curl $rc，HTTP $code，新增审计 $n 条"
    return
  fi
  before=$(audit_max) || { bad "$what" "读不了审计"; return; }
  res=$(login_from "$ctr" "$url" "$@")
  rc=${res%% *}
  n=$(audit_new_ips "$before" | grep -c . || true)
  if refused "$rc" && [ "$n" = 0 ]; then
    ok "$what（正例 HTTP $code；负例被断开 curl $rc，平台没收到）"
  else
    bad "$what（负例，不带 $extra）" "curl $rc，新增审计 $n 条"
  fi
}

# 直连 Caddy 的 443：URL 和连接目标（隧道地址）都一样，只差 PROXY 头。
pair "直连 $VM_TUN_IP:443 必须带 PROXY 头" "$RELAY" "https://$RELAY_PUB_IP/api/auth/login" --haproxy-protocol --   --connect-to "$RELAY_PUB_IP:443:$VM_TUN_IP:443"

# 直连 Caddy 的 80：同一个 URL，带 PROXY 头的回答 301，不带的被断开。
redir=$(docker exec "$RELAY" curl -s --max-time 5 -o /dev/null -w '%{http_code} %{redirect_url}' --haproxy-protocol   --connect-to "$RELAY_PUB_IP:80:$VM_TUN_IP:80" "http://$RELAY_PUB_IP/" || true)
rc=$(curl_rc "$RELAY" -s --max-time 5 -o /dev/null --connect-to "$RELAY_PUB_IP:80:$VM_TUN_IP:80" "http://$RELAY_PUB_IP/")
if [ "$redir" = "301 https://$RELAY_PUB_IP/" ] && refused "$rc"; then
  ok "直连 $VM_TUN_IP:80 必须带 PROXY 头（正例 301；负例被断开 curl $rc）"
else
  bad "直连 $VM_TUN_IP:80" "正例「$redir」，负例 curl $rc"
fi

body=$(docker exec "$CLIENT" curl -sk --max-time 10 --max-redirs 0 -w '
%{http_code}' "https://$RELAY_PUB_IP/api/health" || true)
if [ "${body##*$'
'}" = 200 ] && [[ ${body%$'
'*} == *'"ok":true'* ]]; then
  ok "客户端经中转访问 /api/health：200"
else
  bad "客户端经中转访问 /api/health" "回答：$body"
fi

redir=$(docker exec "$CLIENT" curl -s --max-time 10 -o /dev/null -w '%{http_code} %{redirect_url}' "http://$RELAY_PUB_IP/some/path" || true)
if [ "$redir" = "301 https://$RELAY_PUB_IP/some/path" ]; then ok "80 端口经中转跳转到 https"; else bad "80 端口跳转" "回答：$redir"; fi

login_check() {  # login_check 说明 额外的 curl 参数…
  local what=$1 before res rc code ips
  shift
  before=$(audit_max) || { bad "$what" "读不了审计"; return; }
  res=$(login_from "$CLIENT" "https://$RELAY_PUB_IP/api/auth/login" "$@")
  rc=${res%% *} code=${res#* }
  ips=$(audit_new_ips "$before" || true)
  if [ "$rc" != 0 ] || ! [[ $code =~ ^4[0-9][0-9]$ ]] || [ "$code" = 429 ]; then
    bad "$what" "登录请求 curl $rc、HTTP $code（应是 4xx 的登录失败，不是 429）"
  elif [ "$ips" != "$CLIENT_IP" ]; then
    bad "$what" "这次请求新增的审计里的 IP 是「$(tr '
' ' ' <<<"$ips")」，应为正好一行 $CLIENT_IP（HTTP $code）"
  else
    ok "$what（HTTP $code，新增一条审计，IP $CLIENT_IP）"
  fi
}
login_check "平台看到的来访 IP 是客户端的 $CLIENT_IP"
login_check "客户端自带的 X-Forwarded-For: 198.51.100.77 不起作用" -H 'X-Forwarded-For: 198.51.100.77'

# 客户端自己在连接开头塞一行 PROXY 头：中转不读它，它排在中转写的头后面，被 Caddy 当成 TLS 数据，握手失败。
# 同一个 URL 不带它就是上面通过了的正例；这里负例要被断开、平台没有新增审计。
before=$(audit_max)
res=$(login_from "$CLIENT" "https://$RELAY_PUB_IP/api/auth/login" --haproxy-protocol --haproxy-clientip 198.51.100.77)
rc=${res%% *}
n=$(audit_new_ips "$before" | grep -c . || true)
if refused "$rc" && [ "$n" = 0 ]; then
  ok "客户端自己塞的 PROXY 头不起作用（curl $rc，平台没收到）"
else
  bad "客户端自己塞 PROXY 头" "curl $rc，新增审计 $n 条（curl 0 = 居然成功了：查 nginx 的 listen 有没有开 proxy_protocol）"
fi

# 网易接口经中转（deploy/RELAY.md 5.4）。不向网易发任何请求：中转容器里起一个 dnsmasq，只回答放行名单里的主机名、都指到客户端容器里的
# 测试 TLS 服务（openssl s_server），别的名字不回答、也不往外转发（--no-resolv）；这里 nginx 的 resolver 是 127.0.0.1。
# 这样两种结果都是确定的，不靠跑道能不能解析外面的域名，也不靠查不到时 nginx 记成哪个状态：
#   名单里的：一路握手到测试服务（curl 成功、HTTP 200），netease.log 状态 200、上游是测试服务，dnsmasq 收到过它的查询；
#   名单外的：连接被断开，netease.log 状态 500、没有连上游，dnsmasq 没收到过它的查询（在放行名单这一步就挡掉了）。
NETEASE_ALLOW=(mc-launcher.webapp.163.com dl.reg.163.com mcdev.webapp.163.com)
NETEASE_DENY=(example.com fp.ps.netease.com)
if ! out=$(run_in "$CLIENT" <<'EOF' 2>&1
cd /root
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=chain-test -keyout tls.key -out tls.crt 2>/dev/null
nohup openssl s_server -accept 443 -cert tls.crt -key tls.key -www -quiet >/var/log/s_server.log 2>&1 &
for _ in $(seq 1 20); do
  if (exec 3<>/dev/tcp/127.0.0.1/443) 2>/dev/null; then exit 0; fi
  sleep 0.5
done
echo "测试 TLS 服务没起来："; cat /var/log/s_server.log; exit 1
EOF
); then bad "起测试用的 TLS 服务（客户端容器）" "$out"; fi
if ! out=$(run_in "$RELAY" -e CIP="$CLIENT_IP" -e HOSTS="${NETEASE_ALLOW[*]}" <<'EOF' 2>&1
args=()
for h in $HOSTS; do args+=("--address=/$h/$CIP"); done
nohup dnsmasq --keep-in-foreground --conf-file=/dev/null --no-resolv --no-hosts --user=root --group=root \
  --listen-address=127.0.0.1 --bind-interfaces --port=53 --log-queries --log-facility=/var/log/dnsmasq.log \
  "${args[@]}" >/var/log/dnsmasq.out 2>&1 &
for _ in $(seq 1 20); do
  case $(ss -Hlun) in *127.0.0.1:53*) exit 0 ;; esac
  sleep 0.5
done
echo "dnsmasq 没起来："; cat /var/log/dnsmasq.out /var/log/dnsmasq.log 2>/dev/null; exit 1
EOF
); then bad "起只认放行名单的 DNS（中转容器）" "$out"; fi

listen=$(docker exec "$RELAY" ss -Hltn | awk '{ print $4 }' | grep -E ':8443$' | sort -u | paste -sd' ' || true)
if [ "$listen" = "$RELAY_TUN_IP:8443" ]; then
  ok "网易接口的转发只在隧道地址 $RELAY_TUN_IP:8443 上监听"
else
  bad "网易接口转发的监听" "应只有 $RELAY_TUN_IP:8443，实际：${listen:-没有}"
fi
rc=$(curl_rc "$CLIENT" -sk --max-time 5 -o /dev/null "https://$RELAY_PUB_IP:8443/")
if [ "$rc" = 7 ]; then ok "从公网连 $RELAY_PUB_IP:8443 不通（curl 7）"; else bad "从公网连 $RELAY_PUB_IP:8443" "curl $rc（应为 7：连不上）"; fi

# sni_try 主机名：从虚拟机经隧道发一次带这个 SNI 的 HTTPS 请求（--connect-to：虚拟机这边不查这个主机名的 DNS），输出
# "curl退出码 HTTP状态 日志状态 上游地址 DNS查询次数"。日志状态、上游取 netease.log 里这个主机名的最后一条（格式见中转的 nginx.conf：
# [时间] 状态 SNI 上游 …，时间里有一个空格，所以状态是第 3 列、SNI 第 4 列、上游第 5 列）；没有就是「无」。
sni_try() {
  local rc=0 code st up q
  code=$(docker exec "$VM" curl -sk --max-time 10 -o /dev/null -w '%{http_code}' \
    --connect-to "$1:443:$RELAY_TUN_IP:8443" "https://$1/" 2>/dev/null) || rc=$?
  sleep 1
  read -r st up < <(docker exec "$RELAY" awk -v h="$1" '$4 == h { s = $3; u = $5 } END { print (s == "" ? "无" : s), (u == "" ? "无" : u) }' \
    /var/log/nginx/netease.log 2>/dev/null || echo '无 无') || true
  q=$(docker exec "$RELAY" grep -cF "query[A] $1 " /var/log/dnsmasq.log 2>/dev/null || true)
  printf '%s %s %s %s %s' "$rc" "${code:-000}" "${st:-无}" "${up:-无}" "${q:-0}"
}
for h in "${NETEASE_ALLOW[@]}"; do
  read -r rc code st up q <<<"$(sni_try "$h")"
  if [ "$rc" = 0 ] && [ "$code" = 200 ] && [ "$st" = 200 ] && [ "$up" = "$CLIENT_IP:443" ] && [ "$q" -gt 0 ]; then
    ok "名单里的 $h 原样转过去了（握手到测试服务 $CLIENT_IP:443，HTTP 200，日志状态 200）"
  else
    bad "名单里的 $h 应原样转过去" \
      "curl $rc，HTTP $code，日志状态 $st，上游 $up，DNS 查询 $q 次（应为 curl 0、HTTP 200、状态 200、上游 $CLIENT_IP:443、查过 DNS）"
  fi
done
for h in "${NETEASE_DENY[@]}"; do
  read -r rc code st up q <<<"$(sni_try "$h")"
  if refused "$rc" && [ "$st" = 500 ] && [ "$up" != "$CLIENT_IP:443" ] && [ "$q" = 0 ]; then
    ok "名单外的 $h 被断开（curl $rc，日志状态 500，没查 DNS、没连上游）"
  else
    bad "名单外的 $h 应被断开" \
      "curl $rc，日志状态 $st，上游 $up，DNS 查询 $q 次（应为被断开、状态 500、没有上游、没查过 DNS）"
  fi
done

echo
echo "==> 结果：通过 $PASS 项，失败 $FAIL 项（$RUN）"
printf '    %s\n' "${RESULTS[@]}"
if [ "$FAIL" != 0 ]; then
  echo
  echo "---- 平台日志（最后 20 行）"; docker exec "$VM" tail -n 20 /var/log/arris.log || true
  echo "---- Caddy 日志（最后 20 行）"; docker exec "$VM" tail -n 20 /var/log/caddy.log || true
  echo "---- 中转 nginx 的 error.log（最后 20 行）"; docker exec "$RELAY" tail -n 20 /var/log/nginx/error.log || true
  echo "---- 中转 netease.log（最后 10 行）"; docker exec "$RELAY" tail -n 10 /var/log/nginx/netease.log || true
  echo "---- 中转 dnsmasq（最后 10 行）"; docker exec "$RELAY" tail -n 10 /var/log/dnsmasq.log || true
  exit 1
fi
