#!/usr/bin/env bash
# 健康检查（deploy/vm/arris-health.sh）的自测，测告警标题（alert.env 的 ALERT_TITLE）和证书剩余时间的告警阈值（CERT_MIN_HOURS）：
# 不联网、不要 root、不要 systemd。
# Windows 的 Git Bash 和 Linux 上都能跑。
#
#   bash deploy/test/health-test.sh
#
# 用 source 读进 arris-health.sh 的函数（它直接运行时才跑 main），拿临时目录里的 alert.env 走真的 load_alert_env、check_alerting、
# notify，发飞书那一步换成写进文件。钉住的：
#   - 以前装的机器上的 alert.env（没有 ALERT_TITLE 这一项），和新的 alert.env.example 原样，标题都是「Arris｜…」：
#     飞书机器人的关键词是 Arris 的，升级后照样发得出去
#   - 填了的用它（去掉首尾空白、引号里的空白），最多 40 个字
#   - 有控制字符、太长的：按 Arris 发，"告警渠道"一项报配置错误
#   - 证书的阈值：写了 CERT_MIN_HOURS 照写的；没写（含 alert.env.example 原样）按证书的总有效期定，10 天以内 36 小时、
#     更长的 240 小时。以前装的机器（alert.env 里写着 36）和签给 IP 的证书，行为和以前一样
set -euo pipefail
export LC_ALL=C.UTF-8

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
HEALTH=$(cd "$HERE/../vm" && pwd)/arris-health.sh
EXAMPLE=$(cd "$HERE/../vm" && pwd)/alert.env.example
for f in "$HEALTH" "$EXAMPLE"; do
  [ -f "$f" ] || { echo "找不到 $f" >&2; exit 1; }
done
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT

PASSES=0 FAILS=0
pass() { PASSES=$((PASSES + 1)); printf '  [通过] %s\n' "$1"; }
fail() { FAILS=$((FAILS + 1)); printf '  [失败] %s：%s\n' "$1" "$2"; }

# try alert.env 的内容：在子进程里读进函数、读这份 alert.env、发一条测试告警，输出三行：标题那一行（没配 Webhook、没发出去时
# 是「标题前缀｜（没有发）」）、告警渠道检查的结果（ok 或 fail）、它的详情。
try() {
  printf '%s' "$1" >"$T/alert.env"
  : >"$T/sent"
  # shellcheck disable=SC2016 # 变量在子进程里展开
  HEALTH=$HEALTH ENVF=$T/alert.env OUT=$T/sent bash -c '
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HEALTH"
    send_feishu() { printf "%s" "$1" >"$OUT"; }
    load_alert_env "$ENVF"
    notify "【测试】健康检查的告警" "详情" >/dev/null || true
    if [ -s "$OUT" ]; then head -n 1 "$OUT"; else printf "%s｜（没有发）\n" "$TITLE"; fi
    r=$(check_alerting)
    tab=$(printf "\t")
    printf "%s\n%s\n" "${r%%"$tab"*}" "${r#*"$tab"}"
  '
}

# expect 说明 alert.env 的内容 应有的标题第一行 告警渠道应为(ok|fail) [详情里应有的字]
expect() {
  local what=$1 out first result detail
  if ! out=$(try "$2" 2>&1); then
    fail "$what" "运行出错：$out"
    return
  fi
  first=$(sed -n 1p <<<"$out") result=$(sed -n 2p <<<"$out") detail=$(sed -n 3p <<<"$out")
  if [ "$first" != "$3" ]; then
    fail "$what" "标题是「$first」，应为「$3」"
  elif [ "$result" != "$4" ]; then
    fail "$what" "告警渠道是 $result（$detail），应为 $4"
  elif [ -n "${5:-}" ] && [[ $detail != *"$5"* ]]; then
    fail "$what" "告警渠道的详情「$detail」里没有「$5」"
  else
    pass "$what"
  fi
}

HOOK=https://open.feishu.cn/open-apis/bot/v2/hook/abcdefgh12345678
echo "==> 告警标题（ALERT_TITLE）"
# 以前的 alert.env.example 填好之后的样子：没有 ALERT_TITLE。
expect "以前装的 alert.env（没有 ALERT_TITLE）" \
  "FEISHU_WEBHOOK=$HOOK"$'\nFEISHU_SECRET=\nCERT_MIN_HOURS=36\nRENEW_ERRORS_MAX=3\nHANDSHAKE_MAX_SECONDS=180\nFAIL_THRESHOLD=2\n' \
  "Arris｜【测试】健康检查的告警" ok
expect "新的 alert.env.example 原样（只填了 Webhook）" \
  "$(sed "s#^FEISHU_WEBHOOK=.*#FEISHU_WEBHOOK=$HOOK#" "$EXAMPLE")" "Arris｜【测试】健康检查的告警" ok
expect "填了团队名称" "FEISHU_WEBHOOK=$HOOK"$'\nALERT_TITLE=齿轮工坊 Arris\n' "齿轮工坊 Arris｜【测试】健康检查的告警" ok
expect "首尾空白、引号去掉" "FEISHU_WEBHOOK=$HOOK"$'\nALERT_TITLE =  "  齿轮工坊  "  \n' "齿轮工坊｜【测试】健康检查的告警" ok
expect "只有空白的当没填" "FEISHU_WEBHOOK=$HOOK"$'\nALERT_TITLE=   \n' "Arris｜【测试】健康检查的告警" ok
forty=$(printf '字%.0s' $(seq 1 40))
expect "40 个字" "FEISHU_WEBHOOK=$HOOK"$'\n'"ALERT_TITLE=$forty"$'\n' "$forty｜【测试】健康检查的告警" ok
expect "41 个字：按 Arris 发、报配置错误" "FEISHU_WEBHOOK=$HOOK"$'\n'"ALERT_TITLE=${forty}多"$'\n' \
  "Arris｜【测试】健康检查的告警" fail "最多 40 个"
expect "中间有制表符：按 Arris 发、报配置错误" "FEISHU_WEBHOOK=$HOOK"$'\nALERT_TITLE=齿轮\t工坊\n' \
  "Arris｜【测试】健康检查的告警" fail "控制字符"
expect "中间有回车：按 Arris 发、报配置错误" "FEISHU_WEBHOOK=$HOOK"$'\nALERT_TITLE=齿轮\r工坊\n' \
  "Arris｜【测试】健康检查的告警" fail "控制字符"
expect "没填 Webhook：告警渠道照旧报没配置" $'ALERT_TITLE=齿轮工坊\n' "齿轮工坊｜（没有发）" fail "FEISHU_WEBHOOK"

# cert_try alert.env 的内容 证书总有效期（秒） 剩余（秒） 对外地址：在子进程里读进函数，openssl、timeout 换成桩（送来的证书
# 按给的有效期和剩余时间造），跑真的 load_alert_env、check_cert，输出它的那一行结果。有效期给 0 时桩什么都不送。
cert_try() {
  local now nb na
  printf '%s' "$1" >"$T/alert.env"
  now=$(date +%s)
  na=$(date -u -d "@$((now + $3))" '+%b %e %H:%M:%S %Y GMT')
  nb=$(date -u -d "@$((now + $3 - $2))" '+%b %e %H:%M:%S %Y GMT')
  if [ "$2" = 0 ]; then nb='' na=''; fi
  # shellcheck disable=SC2016 # 变量在子进程里展开
  HEALTH=$HEALTH ENVF=$T/alert.env NB=$nb NA=$na ADDR=$4 bash -c '
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HEALTH"
    timeout() { shift; "$@"; }
    openssl() {
      case $1 in
        s_client) printf "fake\n" ;;
        x509) cat >/dev/null; if [ -n "$NB" ]; then printf "notBefore=%s\nnotAfter=%s\n" "$NB" "$NA"; fi ;;
      esac
    }
    load_alert_env "$ENVF" >/dev/null
    TLS_ADDR=$ADDR
    check_cert
  '
}

# expect_cert 说明 alert.env 的内容 有效期（小时） 剩余（小时） 应为(ok|fail) [详情里应有的字]
expect_cert() {
  local what=$1 out addr=203.0.113.10:443
  if (($3 > 240)); then addr=arris.example.com:443; fi
  if ! out=$(cert_try "$2" $(($3 * 3600 + ${CERT_EXTRA:-0})) $(($4 * 3600)) "$addr" 2>&1); then
    fail "$what" "运行出错：$out"
    return
  fi
  local result=${out%%$'\t'*} detail=${out#*$'\t'}
  if [ "$result" != "$5" ]; then
    fail "$what" "结果是 $result（$detail），应为 $5"
  elif [ -n "${6:-}" ] && [[ $detail != *"$6"* ]]; then
    fail "$what" "详情「$detail」里没有「$6」"
  else
    pass "$what"
  fi
}

echo
echo "==> 证书剩余时间的告警阈值（CERT_MIN_HOURS）"
OLD="FEISHU_WEBHOOK=$HOOK"$'\nCERT_MIN_HOURS=36\n'
NEW=$(sed "s#^FEISHU_WEBHOOK=.*#FEISHU_WEBHOOK=$HOOK#" "$EXAMPLE")
NONE="FEISHU_WEBHOOK=$HOOK"$'\n'
expect_cert "以前装的 alert.env（写着 36），IP 证书剩 60 小时" "$OLD" 160 60 ok
expect_cert "以前装的 alert.env（写着 36），IP 证书剩 30 小时" "$OLD" 160 30 fail "低于 36 小时告警"
expect_cert "alert.env.example 原样，IP 证书剩 40 小时：按 36" "$NEW" 160 40 ok
expect_cert "alert.env.example 原样，IP 证书剩 30 小时：按 36" "$NEW" 160 30 fail "低于 36 小时告警"
expect_cert "alert.env.example 原样，域名证书剩 200 小时：按 240" "$NEW" 2160 200 fail "低于 240 小时告警"
expect_cert "没写，域名证书剩 300 小时" "$NONE" 2160 300 ok
expect_cert "没写，域名证书剩 200 小时：按 240" "$NONE" 2160 200 fail "低于 240 小时告警"
expect_cert "写了 36 照写的，域名证书剩 200 小时" "$OLD" 2160 200 ok
expect_cert "写了 100 照写的，域名证书剩 50 小时" "FEISHU_WEBHOOK=$HOOK"$'\nCERT_MIN_HOURS=100\n' 2160 50 fail "低于 100 小时告警"
expect_cert "总有效期正好 10 天：按 36" "$NONE" 240 100 ok
CERT_EXTRA=1 expect_cert "总有效期 10 天多 1 秒：按 240" "$NONE" 240 100 fail "低于 240 小时告警"
expect_cert "写的不是正整数：按有效期定（域名 240）" "FEISHU_WEBHOOK=$HOOK"$'\nCERT_MIN_HOURS=abc\n' 2160 200 fail "低于 240 小时告警"
expect_cert "写的不是正整数：按有效期定（IP 36）" "FEISHU_WEBHOOK=$HOOK"$'\nCERT_MIN_HOURS=abc\n' 160 40 ok
expect_cert "读不到证书" "$NONE" 0 0 fail "读不到"

echo
printf '通过 %s 项，失败 %s 项\n' "$PASSES" "$FAILS"
[ "$FAILS" = 0 ]
