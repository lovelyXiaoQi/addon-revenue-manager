#!/usr/bin/env bash
# 健康检查：arris-health.timer 每 5 分钟运行一次（root，在 arris-health.service 的沙箱里）。
#
# 检查这几项，同一个故障只报一次（连续失败 FAIL_THRESHOLD 次才报），恢复时再报一次：
#   配置      /etc/arris/health.conf 读得到、必需的字段都在（缺了算故障，不跳过那一项）
#   告警渠道  配置了飞书群机器人（没配时任何告警都送不到人）
#   维护门禁  /etc/arris/db-maintenance 不在（在的时候服务起不来：换库没做完，或者在等人确认）
#   平台      本机直接访问平台的健康检查接口：精确的 200、回答里有 "ok":true，跳转不算
#   隧道      WireGuard 最近一次握手的时间（只有经中转的接法 relay 有；直连 direct 不查）
#   整条链路  relay：从这台机器访问对外地址：这台机器所在网络的宽带 → 中转 → 隧道 → Caddy → 平台，整条都走一遍（同样要精确的 200 和正文）
#   公网访问  direct：从这台服务器经它的公网地址（域名或 IP）访问，DNS → Caddy → 平台（同上）
#   证书      对外地址上的证书还剩多少小时（读不到证书也算故障）。阈值是 alert.env 的 CERT_MIN_HOURS；没写时按证书的总有效期定：
#             10 天以内的（签给 IP 的）36 小时，更长的（签给域名的）240 小时
#   证书续期  最近 6 小时 Caddy 的续期出错次数（证书过期之前提前报）
#   备份      定时任务启用着、上一次没失败、最近一份正式名的备份不太旧；第一份没做出来之前，过了 BACKUP_MAX_AGE_HOURS 也算故障
#   磁盘      数据目录所在磁盘的使用率（读不出来也算故障）
# 每一项的结果只有两种：ok、fail。检查函数自己出错、输出不对，一律算 fail。
# 告警发到飞书群机器人；没配置时只写日志，不算"已送达"，配置上以后还在故障的项会补发。标题是「ALERT_TITLE｜事由」：
# ALERT_TITLE 在 alert.env 里（团队名称），没写时是 Arris；写得不合规时按 Arris 发，"告警渠道"这一项报配置错误。
# 有故障的项，或者有没送达的告警，这次运行的退出码就不是 0（systemctl --failed 看得到）。
# 设置在 /etc/arris/health.conf（install.sh 生成）和 /etc/arris/alert.env（自己填，权限 600）。
#
# 手动跑一次：  sudo systemctl start arris-health.service && journalctl -u arris-health -n 30 --no-pager
# 发测试消息：  sudo /opt/arris/current/deploy/vm/arris-health.sh --test
#
# 这台机器宕机、断网（中转接法还有中转宕机）、健康检查自己停了时，这里报不出来，要另配一个外部拨测（见 deploy/README.md 10.2）。
set -euo pipefail
shopt -u patsub_replacement 2>/dev/null || true
export LC_ALL=C.UTF-8 PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
umask 077

readonly HEALTH_CONF=/etc/arris/health.conf
readonly ALERT_ENV=/etc/arris/alert.env
readonly STATE_DIR=${STATE_DIRECTORY:-/var/lib/arris-health}
readonly DATA_DIR=/var/lib/arris
readonly BACKUP_DIR=/var/lib/arris/backups
readonly GATE=/etc/arris/db-maintenance

MODE='' LOCAL_URL='' PUBLIC_URL='' TLS_ADDR='' WG_INTERFACE='' ACME_STAGING=0
FEISHU_WEBHOOK='' FEISHU_SECRET='' ALERT_TITLE=''
CERT_MIN_HOURS='' RENEW_ERRORS_MAX=3 HANDSHAKE_MAX_SECONDS=180 FAIL_THRESHOLD=2 DISK_MAX_PERCENT=90 BACKUP_MAX_AGE_HOURS=26
# 告警标题的前缀。默认值带着 Arris：以前装的机器上 alert.env 没有 ALERT_TITLE，飞书机器人的关键词是 Arris，升级后照样发得出去。
readonly TITLE_DEFAULT=Arris TITLE_MAX=40
TITLE=$TITLE_DEFAULT TITLE_PROBLEM=''
# 证书剩余时间的告警阈值（小时），alert.env 里没写 CERT_MIN_HOURS 时用：总有效期不超过 CERT_SHORT_LIFETIME_HOURS（10 天，
# 签给 IP 的 160 小时证书）的用 CERT_MIN_SHORT；更长的（签给域名的 90 天证书，Caddy 在剩约 30 天时续期）用 CERT_MIN_LONG。
readonly CERT_SHORT_LIFETIME_HOURS=240 CERT_MIN_SHORT=36 CERT_MIN_LONG=240

log() { printf '%s\n' "$*"; }

# read_conf 文件 允许的名字…：逐行读「名字=值」，只认列出的名字，不当作脚本执行；值两边的空白和成对的引号去掉。
read_conf() {
  local file=$1 line key value
  shift
  if [ ! -r "$file" ]; then return 0; fi
  while IFS= read -r line || [ -n "$line" ]; do
    line=${line%$'\r'}
    case $line in '' | '#'*) continue ;; esac
    key=${line%%=*}
    value=${line#*=}
    if [ "$key" = "$line" ]; then continue; fi
    key=${key//[[:space:]]/}
    value=${value#"${value%%[![:space:]]*}"}
    value=${value%"${value##*[![:space:]]}"}
    case $value in
      \"*\" | \'*\') value=${value:1:${#value}-2} ;;
    esac
    case " $* " in
      *" $key "*) printf -v "$key" '%s' "$value" ;;
    esac
  done <"$file"
}

int_or_default() {  # int_or_default 名字 默认值：不是正整数就用默认值
  local name=$1 def=$2
  if ! [[ ${!name} =~ ^[1-9][0-9]{0,6}$ ]]; then
    log "注意：$ALERT_ENV 里的 $name=${!name} 不是正整数，按 $def 算"
    printf -v "$name" '%s' "$def"
  fi
}

load() {
  read_conf "$HEALTH_CONF" MODE LOCAL_URL PUBLIC_URL TLS_ADDR WG_INTERFACE ACME_STAGING
  if [ -e "$ALERT_ENV" ]; then
    local perm
    perm=$(stat -c %a "$ALERT_ENV")
    if [ "$perm" != 600 ] && [ "$perm" != 400 ]; then
      log "注意：$ALERT_ENV 的权限是 $perm，应该是 600（里面的地址本身就是凭据）：sudo chmod 600 $ALERT_ENV"
    fi
  fi
  load_alert_env "$ALERT_ENV"
}

# load_alert_env 文件：读告警设置（deploy/test/health-test.sh 拿别的文件测它）。
load_alert_env() {
  read_conf "$1" FEISHU_WEBHOOK FEISHU_SECRET ALERT_TITLE CERT_MIN_HOURS RENEW_ERRORS_MAX HANDSHAKE_MAX_SECONDS FAIL_THRESHOLD \
    DISK_MAX_PERCENT BACKUP_MAX_AGE_HOURS
  # 没写时留空，check_cert 按证书的有效期定；写了但不是正整数的也一样（提醒一句）。
  if [ -n "$CERT_MIN_HOURS" ] && ! [[ $CERT_MIN_HOURS =~ ^[1-9][0-9]{0,6}$ ]]; then
    log "注意：$ALERT_ENV 里的 CERT_MIN_HOURS=$CERT_MIN_HOURS 不是正整数，按证书的有效期定（10 天以内 $CERT_MIN_SHORT 小时，更长的 $CERT_MIN_LONG 小时）"
    CERT_MIN_HOURS=''
  fi
  int_or_default RENEW_ERRORS_MAX 3
  int_or_default HANDSHAKE_MAX_SECONDS 180
  int_or_default FAIL_THRESHOLD 2
  int_or_default DISK_MAX_PERCENT 90
  int_or_default BACKUP_MAX_AGE_HOURS 26
  resolve_alert_title
}

# resolve_alert_title：ALERT_TITLE 去掉首尾空白（引号里面的也去）之后，空的用默认的 Arris；有控制字符（制表符、回车之类）或者
# 超过 TITLE_MAX 个字的不用，按默认的发，原因放在 TITLE_PROBLEM（"告警渠道"一项据此报配置错误）。
resolve_alert_title() {
  local v=$ALERT_TITLE
  v=${v#"${v%%[![:space:]]*}"}
  v=${v%"${v##*[![:space:]]}"}
  TITLE=$TITLE_DEFAULT TITLE_PROBLEM=''
  if [ -z "$v" ]; then return 0; fi
  if [[ $v == *[[:cntrl:]]* ]]; then
    TITLE_PROBLEM="$ALERT_ENV 里的 ALERT_TITLE 有控制字符（制表符之类）"
  elif ((${#v} > TITLE_MAX)); then
    TITLE_PROBLEM="$ALERT_ENV 里的 ALERT_TITLE 有 ${#v} 个字，最多 $TITLE_MAX 个"
  else
    TITLE=$v
  fi
}

# 缺字段时的那一行结果（不跳过，算故障）。
missing() { printf 'fail\t%s 里没有 %s：重新运行 sudo bash /opt/arris/current/deploy/install.sh upgrade\n' "$HEALTH_CONF" "$1"; }

# http_ok 地址 [curl 的额外参数…]：精确的 HTTP 200（不跟随、不接受跳转），回答里有 "ok":true。失败时把原因写到标准输出。
http_ok() {
  local url=$1 out rc=0 code body
  shift
  out=$(curl -sS --max-time 15 --max-redirs 0 "$@" -o - -w '\n%{http_code}' "$url" 2>&1) || rc=$?
  code=${out##*$'\n'}
  body=${out%$'\n'*}
  if [ "$rc" = 0 ] && [ "$code" = 200 ] && [[ $body == *'"ok":true'* ]]; then return 0; fi
  if [ "$rc" != 0 ]; then
    printf 'curl 退出码 %s：%s' "$rc" "$(printf '%s' "$out" | head -c 150 | tr '\n' ' ')"
  else
    printf 'HTTP %s，回答里没有 "ok":true' "$code"
  fi
  return 1
}

# ---------------------------------------------------------------------------
# 飞书群机器人
# ---------------------------------------------------------------------------

# 和平台允许的一样：只能是飞书或 Lark 的群机器人地址。
valid_webhook() {
  [[ $1 =~ ^https://open\.(feishu\.cn|larksuite\.com)/open-apis/bot/v2/hook/[A-Za-z0-9_-]{8,128}$ ]]
}

# hmac_sha256_base64 密钥 消息：HMAC-SHA256（RFC 2104），结果用标准 Base64。
# 密钥只经过 bash 内部和管道，不出现在任何进程的命令行里（openssl dgst -hmac 要把密钥写在命令行上）。
hmac_sha256_base64() {
  local key=$1 msg=$2 khex i b hex ipad='' opad=''
  khex=$(printf '%s' "$key" | od -An -v -tx1 | tr -d ' \n')
  if ((${#khex} > 128)); then
    khex=$(printf '%s' "$key" | openssl dgst -sha256 -binary | od -An -v -tx1 | tr -d ' \n')
  fi
  while ((${#khex} < 128)); do khex+=00; done
  for ((i = 0; i < 128; i += 2)); do
    b=$((16#${khex:i:2}))
    printf -v hex '\\x%02x' $((b ^ 0x36))
    ipad+=$hex
    printf -v hex '\\x%02x' $((b ^ 0x5c))
    opad+=$hex
  done
  {
    printf "$opad"
    {
      printf "$ipad"
      printf '%s' "$msg"
    } | openssl dgst -sha256 -binary
  } | openssl dgst -sha256 -binary | base64 -w0
}

# 飞书的签名：以"时间戳 + 换行 + 签名密钥"为密钥、对空消息算 HMAC-SHA256，再 Base64（同 internal/notify 的 feishuSign）。
feishu_sign() { hmac_sha256_base64 "$1"$'\n'"$2" ''; }

json_escape() {
  local s=$1
  s=${s//\\/\\\\}
  s=${s//\"/\\\"}
  s=${s//$'\n'/\\n}
  s=${s//$'\t'/\\t}
  s=${s//$'\r'/}
  printf '%s' "$s" | tr -d '\000-\010\013\014\016-\037'
}

# send_feishu 正文：成功返回 0。Webhook 地址只经过 curl 的配置文件，不出现在命令行里；日志里不写地址和签名密钥。
send_feishu() {
  local text=$1 ts sign body tmp resp
  if ! valid_webhook "$FEISHU_WEBHOOK"; then
    log "错误：$ALERT_ENV 里的 FEISHU_WEBHOOK 不是飞书群机器人的地址（应形如 https://open.feishu.cn/open-apis/bot/v2/hook/xxxx），没有发出去"
    return 1
  fi
  ts=$(date +%s)
  body='{'
  if [ -n "$FEISHU_SECRET" ]; then
    if ! [[ $FEISHU_SECRET =~ ^[!-~]{1,128}$ ]]; then
      log "错误：$ALERT_ENV 里的 FEISHU_SECRET 不对（应是机器人安全设置里给的那串字符，不含空格），没有发出去"
      return 1
    fi
    sign=$(feishu_sign "$ts" "$FEISHU_SECRET")
    body+="\"timestamp\":\"$ts\",\"sign\":\"$sign\","
  fi
  body+="\"msg_type\":\"text\",\"content\":{\"text\":\"$(json_escape "$text")\"}}"
  tmp=$(mktemp -d)
  printf '%s' "$body" >"$tmp/body.json"
  printf 'url = "%s"\n' "$FEISHU_WEBHOOK" >"$tmp/curl.conf"
  if ! resp=$(curl -sS --max-time 15 --proto =https --max-redirs 0 -K "$tmp/curl.conf" \
    -H 'Content-Type: application/json; charset=utf-8' --data-binary "@$tmp/body.json" 2>&1); then
    rm -rf "$tmp"
    log "发往飞书失败：$(printf '%s' "$resp" | head -c 200 | sed 's#/hook/[A-Za-z0-9_-]*#/hook/…#g')"
    return 1
  fi
  rm -rf "$tmp"
  # 成功的回答是 {"code":0,...}；旧格式是 {"StatusCode":0,...}。HTTP 200 不等于成功。
  if [[ $resp =~ \"(code|StatusCode)\":[[:space:]]*0[,}] ]]; then return 0; fi
  case $resp in
    *19021*) log "飞书说签名不对：核对 FEISHU_SECRET，或者这台机器的时间不准" ;;
    *19024*) log "飞书说消息里没有机器人设置的关键词：关键词要是 $ALERT_ENV 里 ALERT_TITLE 的一部分（没写时标题是 Arris）" ;;
    *) log "飞书拒绝了这条消息：$(printf '%s' "$resp" | head -c 300)" ;;
  esac
  return 1
}

# notify 标题 详情：0 已送达；1 发送失败；2 没有配置飞书（只写了日志，不算送达）。
notify() {
  local title=$1 detail=$2 text
  text="$TITLE｜$title
$detail
主机：$(hostname)　时间：$(date '+%Y-%m-%d %H:%M:%S %Z')"
  log "$title：$detail"
  if [ -z "$FEISHU_WEBHOOK" ]; then
    log "（没有配置飞书机器人，没有送达：在 $ALERT_ENV 里填 FEISHU_WEBHOOK）"
    return 2
  fi
  send_feishu "$text"
}

# ---------------------------------------------------------------------------
# 状态：每一项一个文件，记着现在是否故障、从什么时候开始、连续失败几次、报过没有
# ---------------------------------------------------------------------------

st_status=ok st_since=0 st_count=0 st_notified=0
declare -a FAILING=()
UNDELIVERED=0

load_state() {
  st_status=ok st_since=0 st_count=0 st_notified=0
  read_conf "$STATE_DIR/$1" st_status st_since st_count st_notified
  [[ $st_since =~ ^[0-9]+$ ]] || st_since=0
  [[ $st_count =~ ^[0-9]+$ ]] || st_count=0
}

save_state() {
  local tmp
  tmp=$(mktemp "$STATE_DIR/.$1.XXXXXX")
  printf 'st_status=%s\nst_since=%s\nst_count=%s\nst_notified=%s\n' "$st_status" "$st_since" "$st_count" "$st_notified" >"$tmp"
  mv -f "$tmp" "$STATE_DIR/$1"
}

duration() {  # 秒数 → "2 小时 5 分"
  local s=$1
  if ((s < 3600)); then
    printf '%d 分钟' $(((s + 59) / 60))
  elif ((s < 86400)); then
    printf '%d 小时 %d 分' $((s / 3600)) $((s % 3600 / 60))
  else
    printf '%d 天 %d 小时' $((s / 86400)) $((s % 86400 / 3600))
  fi
}

# process 名字 标题 结果(ok|fail|off) 详情
process() {
  local name=$1 title=$2 result=$3 detail=$4 now rc
  now=$(date +%s)
  load_state "$name"
  if [ "$result" = fail ]; then
    FAILING+=("$title")
    if [ "$st_status" != fail ]; then st_status=fail st_since=$now st_count=0 st_notified=0; fi
    st_count=$((st_count + 1))
    log "[$title] 失败（连续第 $st_count 次）：$detail"
    if [ "$st_notified" != 1 ] && ((st_count >= FAIL_THRESHOLD)); then
      rc=0
      notify "【故障】$title" "$detail（$(date -d "@$st_since" '+%m-%d %H:%M') 第一次发现，连续 $st_count 次检查都失败）" || rc=$?
      if [ "$rc" = 0 ]; then st_notified=1; else UNDELIVERED=$((UNDELIVERED + 1)); fi
    fi
  else
    log "[$title] 正常"
    if [ "$st_status" = fail ] && [ "$st_notified" = 1 ]; then
      # 恢复的消息发不出去时保持原状，下次再发。
      rc=0
      notify "【恢复】$title" "已经恢复正常，故障持续了约 $(duration $((now - st_since)))。" || rc=$?
      if [ "$rc" = 0 ]; then
        st_status=ok st_since=0 st_count=0 st_notified=0
      else
        UNDELIVERED=$((UNDELIVERED + 1))
      fi
    else
      st_status=ok st_since=0 st_count=0 st_notified=0
    fi
  fi
  save_state "$name"
}

# ---------------------------------------------------------------------------
# 各项检查：输出一行"结果<TAB>详情"，结果是 ok 或 fail
# ---------------------------------------------------------------------------

check_config() {
  if [ ! -r "$HEALTH_CONF" ]; then
    printf 'fail\t读不到 %s：重新运行 sudo bash /opt/arris/current/deploy/install.sh upgrade\n' "$HEALTH_CONF"
    return
  fi
  local name lack=''
  local -a need=(MODE LOCAL_URL PUBLIC_URL TLS_ADDR)
  # 只有经中转的接法有隧道。
  if [ "$MODE" = relay ]; then need+=(WG_INTERFACE); fi
  for name in "${need[@]}"; do
    if [ -z "${!name}" ]; then lack+=" $name"; fi
  done
  if [ -n "$lack" ]; then
    printf 'fail\t%s 里缺少%s：重新运行 sudo bash /opt/arris/current/deploy/install.sh upgrade\n' "$HEALTH_CONF" "$lack"
  elif [ "$MODE" != relay ] && [ "$MODE" != direct ]; then
    printf 'fail\t%s 的 MODE 是「%s」，只认 relay、direct\n' "$HEALTH_CONF" "$MODE"
  else
    printf 'ok\t\n'
  fi
}

check_alerting() {
  if [ -z "$FEISHU_WEBHOOK" ]; then
    printf 'fail\t没有配置告警渠道：在 %s 里填 FEISHU_WEBHOOK（手册 10.1）\n' "$ALERT_ENV"
  elif [ -n "$TITLE_PROBLEM" ]; then
    printf 'fail\t%s：改好之前告警标题按 %s 发\n' "$TITLE_PROBLEM" "$TITLE_DEFAULT"
  else
    printf 'ok\t\n'
  fi
}

check_gate() {
  if [ -e "$GATE" ]; then
    printf 'fail\t维护门禁 %s 在：数据库恢复没做完或者在等人确认，服务起不来（手册 12.1）\n' "$GATE"
  else
    printf 'ok\t\n'
  fi
}

check_platform() {
  if [ -z "$LOCAL_URL" ]; then missing LOCAL_URL; return; fi
  local why
  if why=$(http_ok "$LOCAL_URL"); then
    printf 'ok\t\n'
  else
    printf 'fail\t本机访问 %s 不正常（%s）；服务状态：%s。查看 sudo journalctl -u arris -n 50\n' \
      "$LOCAL_URL" "$why" "$(systemctl is-active arris 2>/dev/null || true)"
  fi
}

check_tunnel() {
  if [ -z "$WG_INTERFACE" ]; then missing WG_INTERFACE; return; fi
  local hs now
  if ! hs=$(wg show "$WG_INTERFACE" latest-handshakes 2>/dev/null); then
    printf 'fail\tWireGuard 接口 %s 不存在或读不到（systemctl status wg-quick@%s）\n' "$WG_INTERFACE" "$WG_INTERFACE"
    return
  fi
  hs=$(awk 'NR == 1 { print $2 }' <<<"$hs")
  now=$(date +%s)
  if ! [[ $hs =~ ^[0-9]+$ ]] || [ "$hs" = 0 ]; then
    printf 'fail\t隧道从来没有握手成功过：中转连不上这台机器\n'
  elif ((now - hs > HANDSHAKE_MAX_SECONDS)); then
    printf 'fail\t隧道最近一次握手在 %s 前（超过 %s 秒算断），中转现在连不上这台机器\n' "$(duration $((now - hs)))" "$HANDSHAKE_MAX_SECONDS"
  else
    printf 'ok\t\n'
  fi
}

check_chain() {
  if [ -z "$PUBLIC_URL" ]; then missing PUBLIC_URL; return; fi
  local -a opts=(--proto =https)
  if [ "$ACME_STAGING" = 1 ]; then opts+=(-k); fi
  local why
  if why=$(http_ok "$PUBLIC_URL" "${opts[@]}"); then
    printf 'ok\t\n'
  elif [ "$MODE" = direct ]; then
    printf 'fail\t从这台服务器经公网地址访问 %s 不正常（%s）。DNS、防火墙、云安全组、Caddy 里有一环不对\n' "$PUBLIC_URL" "$why"
  else
    printf 'fail\t从这台机器访问 %s 不正常（%s）。这台机器所在网络的宽带、中转、隧道、Caddy 里有一环断了\n' "$PUBLIC_URL" "$why"
  fi
}

# cert_min_hours 生效时刻 到期时刻（Unix 秒）：这张证书剩余时间的告警阈值（小时）。写了 CERT_MIN_HOURS 就用它，没写按总有效期定。
cert_min_hours() {
  if [ -n "$CERT_MIN_HOURS" ]; then
    printf '%s\n' "$CERT_MIN_HOURS"
  elif (($2 - $1 <= CERT_SHORT_LIFETIME_HOURS * 3600)); then
    printf '%s\n' "$CERT_MIN_SHORT"
  else
    printf '%s\n' "$CERT_MIN_LONG"
  fi
}

check_cert() {
  if [ -z "$TLS_ADDR" ]; then missing TLS_ADDR; return; fi
  local host=${TLS_ADDR%:*} pem dates start end start_s end_s now left min
  local -a sni=()
  # 访问 IP 时浏览器不发 SNI；域名要带上。
  if ! [[ $host =~ ^[0-9.]+$ ]]; then sni=(-servername "$host"); fi
  pem=$(timeout 20 openssl s_client -connect "$TLS_ADDR" "${sni[@]}" </dev/null 2>/dev/null || true)
  dates=$(printf '%s\n' "$pem" | openssl x509 -noout -startdate -enddate 2>/dev/null || true)
  start=$(sed -n 's/^notBefore=//p' <<<"$dates")
  end=$(sed -n 's/^notAfter=//p' <<<"$dates")
  start_s='' end_s=''
  if [ -n "$start" ]; then start_s=$(date -d "$start" +%s 2>/dev/null || true); fi
  if [ -n "$end" ]; then end_s=$(date -d "$end" +%s 2>/dev/null || true); fi
  if ! [[ $start_s =~ ^[0-9]+$ && $end_s =~ ^[0-9]+$ ]]; then
    printf 'fail\t读不到 %s 上的证书（连不上，或者送来的不是证书）：剩余时间不明\n' "$TLS_ADDR"
    return
  fi
  now=$(date +%s)
  left=$(((end_s - now) / 3600))
  min=$(cert_min_hours "$start_s" "$end_s")
  if ((end_s - now < min * 3600)); then
    printf 'fail\t%s 上的证书只剩约 %s 小时（%s 过期；低于 %s 小时告警）。处理步骤见手册第 14 节\n' \
      "$TLS_ADDR" "$left" "$(date -d "$end" '+%m-%d %H:%M')" "$min"
  else
    printf 'ok\t\n'
  fi
}

# Caddy 续期出错时在日志里记 logger 为 tls.renew（或 tls.obtain）、level 为 error 的 JSON 行。
# 最近 6 小时出错 RENEW_ERRORS_MAX 次以上，说明续期在连续失败：比证书剩余时间的告警（cert_min_hours）早。
check_renew() {
  if [ -z "$TLS_ADDR" ]; then missing TLS_ADDR; return; fi
  local logs n
  if ! logs=$(journalctl -u caddy --since -6h -o cat --no-pager 2>/dev/null); then
    printf 'fail\t读不了 Caddy 的日志（journalctl -u caddy）\n'
    return
  fi
  n=$(grep -E '"logger":"tls\.(renew|obtain)"' <<<"$logs" | grep -cF '"level":"error"' || true)
  [[ $n =~ ^[0-9]+$ ]] || n=0
  if ((n >= RENEW_ERRORS_MAX)); then
    printf 'fail\t最近 6 小时 Caddy 申请、续期证书出错 %s 次。处理步骤见手册第 14 节；日志：journalctl -u caddy --since -6h | grep -E "tls\\.(renew|obtain)"\n' "$n"
  else
    printf 'ok\t\n'
  fi
}

check_backup() {
  if ! systemctl is-enabled -q arris-backup.timer 2>/dev/null || ! systemctl is-active -q arris-backup.timer 2>/dev/null; then
    printf 'fail\t每日备份的定时任务没有启用：sudo systemctl enable --now arris-backup.timer\n'
    return
  fi
  local result newest age first now
  if ! result=$(systemctl show -p Result --value arris-backup.service 2>/dev/null) || [ -z "$result" ]; then
    printf 'fail\t读不出 arris-backup.service 的状态\n'
    return
  fi
  if [ "$result" != success ]; then
    printf 'fail\t上一次每日备份失败了（%s）：journalctl -u arris-backup -n 50\n' "$result"
    return
  fi
  now=$(date +%s)
  newest=$(find "$BACKUP_DIR" -maxdepth 1 -type f -name 'arris-*.db' -printf '%T@\n' 2>/dev/null | sort -rn | head -n 1 || true)
  if [ -z "$newest" ]; then
    # 一份都没有：从这个检查第一次看到"没有备份"算起，超过 BACKUP_MAX_AGE_HOURS 还没有就是故障。
    first=$(cat "$STATE_DIR/backup-first-missing" 2>/dev/null || true)
    if ! [[ $first =~ ^[0-9]+$ ]]; then
      first=$now
      printf '%s\n' "$first" >"$STATE_DIR/backup-first-missing"
    fi
    if ((now - first > BACKUP_MAX_AGE_HOURS * 3600)); then
      printf 'fail\t已经 %s 了，%s 里还没有一份每日备份（arris-*.db）：journalctl -u arris-backup -n 50\n' "$(duration $((now - first)))" "$BACKUP_DIR"
    else
      printf 'ok\t\n'
    fi
    return
  fi
  rm -f "$STATE_DIR/backup-first-missing"
  age=$((now - ${newest%.*}))
  if ((age > BACKUP_MAX_AGE_HOURS * 3600)); then
    printf 'fail\t最近一份每日备份是 %s 前的（超过 %s 小时算没做）\n' "$(duration "$age")" "$BACKUP_MAX_AGE_HOURS"
  else
    printf 'ok\t\n'
  fi
}

check_disk() {
  local used
  used=$(df -P "$DATA_DIR" 2>/dev/null | awk 'NR == 2 { sub("%", "", $5); print $5 }' || true)
  if ! [[ $used =~ ^[0-9]+$ ]]; then
    printf 'fail\t读不出数据目录 %s 所在磁盘的使用率（df）\n' "$DATA_DIR"
    return
  fi
  if ((used >= DISK_MAX_PERCENT)); then
    printf 'fail\t数据目录 %s 所在的磁盘已经用了 %s%%（%s%% 告警）\n' "$DATA_DIR" "$used" "$DISK_MAX_PERCENT"
  else
    printf 'ok\t\n'
  fi
}

run() {  # run 名字 标题 检查函数：检查函数出错、输出不合格式的，一律算失败
  local out rc=0 result detail
  out=$("$3") || rc=$?
  result=${out%%$'\t'*}
  detail=${out#*$'\t'}
  if [ "$rc" != 0 ] || [[ $out != *$'\t'* ]] || ! [[ $result =~ ^(ok|fail)$ ]]; then
    result=fail
    detail="检查本身出错（$3 退出码 $rc，输出「$(printf '%s' "$out" | head -c 100)」）"
  fi
  process "$1" "$2" "$result" "$detail"
}

main() {
  load
  if [ "${1:-}" = --test ]; then
    if [ -z "$FEISHU_WEBHOOK" ]; then
      log "没有配置飞书机器人：在 $ALERT_ENV 里填 FEISHU_WEBHOOK（可选 FEISHU_SECRET）再试。"
      exit 1
    fi
    if [ -n "$TITLE_PROBLEM" ]; then log "注意：$TITLE_PROBLEM，这次按 $TITLE_DEFAULT 发"; fi
    if notify "【测试】健康检查的告警" "看到这条消息，说明这台机器的告警能送到这个群。"; then
      log "已发出，去群里看看。"
      exit 0
    fi
    exit 1
  fi
  mkdir -p "$STATE_DIR"
  run config "配置" check_config
  run alerting "告警渠道" check_alerting
  run gate "维护门禁" check_gate
  run platform "平台" check_platform
  if [ "$MODE" = direct ]; then
    # 直连没有隧道：以前按 relay 装过的机器上留着的隧道状态一起去掉（不然它一直挂着"故障"、永远等不到恢复）。
    rm -f "$STATE_DIR/tunnel"
    run chain "公网访问" check_chain
  else
    run tunnel "隧道" check_tunnel
    run chain "整条链路" check_chain
  fi
  run cert "证书" check_cert
  run renew "证书续期" check_renew
  run backup "备份" check_backup
  run disk "磁盘" check_disk
  if ((${#FAILING[@]} > 0)); then
    log "没通过：${FAILING[*]}"
  fi
  if ((UNDELIVERED > 0)); then
    log "有 $UNDELIVERED 条告警没有送达"
  fi
  if ((${#FAILING[@]} > 0 || UNDELIVERED > 0)); then exit 1; fi
  log "全部正常"
}

# 直接运行时才跑 main；deploy/test/health-test.sh 用 source 读进函数来测。
if [ "${BASH_SOURCE[0]}" = "$0" ]; then main "$@"; fi
