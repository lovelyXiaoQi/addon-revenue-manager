# 在 Git Bash 里 `source scripts/env.sh` 后即可直接用 go。
# 优先用项目自带的工具链（.tools/go），缓存也放在 .tools 下，不碰用户目录。
_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -W 2>/dev/null || pwd)"
if [ -x "$_root/.tools/go/bin/go.exe" ] || [ -x "$_root/.tools/go/bin/go" ]; then
  export PATH="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/.tools/go/bin:$PATH"
  export GOPATH="$_root/.tools/gopath"
  export GOCACHE="$_root/.tools/gocache"
fi
export GOTOOLCHAIN=local
export GOFLAGS=-modcacherw
export CGO_ENABLED=0
# 国内网络下的模块代理与校验库
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
export GOSUMDB="${GOSUMDB:-sum.golang.google.cn}"
unset _root
