#!/usr/bin/env bash
# 出发布包：在开发机（Windows 的 Git Bash，或 Linux）上一条命令，产出给服务器用的 linux/amd64 安装包，
# 另有两个在自己的电脑上运行（arris local）用的包：Windows amd64 的 zip（arris.exe、启动.bat）、macOS arm64 的 tar.gz。
#
#   bash scripts/release.sh                 从当前提交（HEAD）出包，放到 release/arris-版本/ 下
#   bash scripts/release.sh --allow-dirty   工作区有没提交的改动时也出包（包里仍然只有已提交的内容）
#   bash scripts/release.sh --out-dir 目录  放到别的目录下（目录/arris-版本/），试出包时不碰 release/
#
# 做的事：解析一次 HEAD 得到提交号，之后全程只用这个提交号（导出、日期、标签都按它，出包途中切换分支不影响）
# → 导出到临时目录 → npm ci 和构建前端 → 交叉编译 linux/amd64（内嵌前端，版本号写进程序）→ 检查产物
# → 交叉编译成员用的命令行工具 arrisctl（Windows、macOS 两种、Linux，版本号和平台同一个），放进包里的 clients/，
#   带 SHA256SUMS 和 VERSION；任何一个编不出来、不是该有的系统和架构，出包就失败
# → 交叉编译本机运行用的 arris（windows/amd64、darwin/arm64，同一份前端、同一个版本号）
# → 用 scripts/notices.go 生成 THIRD_PARTY_NOTICES.txt：上面这些程序编进去的 Go 模块和前端的 npm 生产依赖，各附许可证原文
# → 打成 arris-版本-linux-amd64.tar.gz（属主一律 root，权限规整）→ 另出一份 .sha256
# → 打成 arris-版本-windows-amd64.zip（arris.exe、启动.bat、VERSION）和 arris-版本-darwin-arm64.tar.gz（arris、VERSION），
#   各带一份 .sha256。三个包都带 LICENSE、NOTICE、THIRD_PARTY_NOTICES.txt。自动更新只认服务器用的那个包
# → 这些文件先放在 release/ 下的临时目录里，再把整个目录一次改名成 release/arris-版本/：读的一方要么看到全部，
#   要么什么都看不到。已经有同名目录时不覆盖：内容（每个文件）都一样就说一样，不一样就报错。
# 构建在临时目录里做：工作区里的 web/node_modules、web/dist 不会被动到，没提交的改动也混不进包里。
#
# 版本号：提交日期（北京时间）加 12 位提交号，例如 20261208-0123456789ab；这个提交正好打了标签时前面加上标签。
# 同一个提交、同一套工具链（Go、Node、npm 的版本见输出）出的包逐字节相同；工具链变了，程序文件可能不同。
#
# 找 Go：优先用环境变量 ARRIS_TOOLS_DIR 指向的 .tools（在别的克隆里出包时用，例如
#   ARRIS_TOOLS_DIR=/d/主仓库/.tools bash scripts/release.sh，/d/主仓库 换成主仓库的根目录），
# 其次用本仓库的 .tools/go（scripts/env.sh 设置）；Linux 上两样都没有时用 PATH 里的 go。
set -euo pipefail
export LC_ALL=C

die() { printf '错误：%s\n' "$*" >&2; exit 1; }
say() { printf '==> %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }

ALLOW_DIRTY=0 OUT_ARG=''
while [ $# -gt 0 ]; do
  case $1 in
    --allow-dirty) ALLOW_DIRTY=1 ;;
    --out-dir)
      [ $# -ge 2 ] && [ -n "$2" ] || die "--out-dir 后面要跟一个目录。"
      OUT_ARG=$2
      shift
      ;;
    -h | --help)
      awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "$0"
      exit 0
      ;;
    *) die "不认识的参数 $1（见 --help）。" ;;
  esac
  shift
done
# 相对路径按运行时的当前目录算（下面要 cd 到仓库根目录）。
if [ -n "$OUT_ARG" ]; then
  mkdir -p -- "$OUT_ARG" || die "建不了目录 $OUT_ARG。"
  OUT_ARG=$(cd -- "$OUT_ARG" && pwd) || die "进不了目录 $OUT_ARG。"
fi

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

STEP='准备'
trap 'status=$?; if [ "$status" != 0 ]; then printf "\n出包失败：在「%s」这一步（退出码 %s）。上面是原因。\n" "$STEP" "$status" >&2; fi' EXIT

# ---------------------------------------------------------------------------
STEP='检查工具'
for c in git tar gzip sha256sum node npm od; do
  command -v "$c" >/dev/null || die "缺少命令 $c。"
done
tarv=$(tar --version 2>/dev/null || true)
[[ $tarv == *'GNU tar'* ]] || die "需要 GNU tar（Git Bash 和 Linux 自带的就是）。"
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || die "$ROOT 不是 git 仓库。"

# ---------------------------------------------------------------------------
STEP='确定提交'
# 只解析这一次：后面的日期、标签、导出全用 $COMMIT，不再读 HEAD。
COMMIT=$(git rev-parse --verify -q 'HEAD^{commit}') || die "仓库里还没有提交。"
[[ $COMMIT =~ ^[0-9a-f]{40}$ ]] || die "提交号的格式不对：$COMMIT"

# ---------------------------------------------------------------------------
STEP='检查工作区'
dirty=$(git status --porcelain=v1 --untracked-files=normal) || die "git status 失败。"
if [ -n "$dirty" ]; then
  n=$(printf '%s\n' "$dirty" | wc -l | tr -d ' ')
  if [ "$ALLOW_DIRTY" = 1 ]; then
    printf '注意：工作区有 %s 处没有提交的改动，它们不会进包（包里只有提交 %s 的内容）。\n' "$n" "${COMMIT:0:12}" >&2
  else
    {
      printf '工作区有 %s 处没有提交的改动（M 改过、A 加入暂存、D 删掉、?? 没加入 git）：\n' "$n"
      printf '%s\n' "$dirty" | head -n 40 | sed 's/^/    /'
      if [ "$n" -gt 40 ]; then printf '    ……（还有 %s 处）\n' $((n - 40)); fi
      printf '\n发布包必须对应一个确定的提交：先提交（或 git stash）这些改动再出包。\n'
      printf '确实只想打包 HEAD、不要这些改动：bash scripts/release.sh --allow-dirty\n'
    } >&2
    exit 1
  fi
fi
for f in deploy/install.sh deploy/arris.service cmd/arris/main.go web/package-lock.json LICENSE NOTICE scripts/notices.go; do
  git cat-file -e "$COMMIT:$f" 2>/dev/null || die "提交 ${COMMIT:0:12} 里没有 $f：先把它提交了再出包（包里只有已提交的内容）。"
done

# ---------------------------------------------------------------------------
STEP='确定版本号'
SHORT=${COMMIT:0:12}
COMMIT_TIME=$(git show -s --format=%ct "$COMMIT") || die "读不出提交时间。"
[[ $COMMIT_TIME =~ ^[0-9]+$ ]] || die "提交时间的格式不对：$COMMIT_TIME"
DATE=$(date -u -d "@$((COMMIT_TIME + 8 * 3600))" +%Y%m%d)
TAG=$(git describe --tags --exact-match "$COMMIT" 2>/dev/null || true)
VERSION="$DATE-$SHORT"
if [ -n "$TAG" ]; then VERSION="$TAG-$VERSION"; fi
[[ $VERSION =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$ ]] || die "标签「$TAG」里有不能放进文件名的字符。"
NAME="arris-$VERSION"
OUT_DIR=${OUT_ARG:-$ROOT/release}
# 输出里显示的位置：默认的就写 release，和以前一样
SHOW_DIR=release
if [ -n "$OUT_ARG" ]; then SHOW_DIR=$OUT_DIR; fi
info "提交 $COMMIT（$(date -u -d "@$((COMMIT_TIME + 8 * 3600))" '+%Y-%m-%d %H:%M') 北京时间）"
info "版本 $VERSION"

# ---------------------------------------------------------------------------
STEP='找 Go'
# shellcheck source=/dev/null
source "$ROOT/scripts/env.sh"
native_path() { (cd "$1" && pwd -W 2>/dev/null) || (cd "$1" && pwd); }
if [ -n "${ARRIS_TOOLS_DIR:-}" ]; then
  [ -d "$ARRIS_TOOLS_DIR/go/bin" ] || die "ARRIS_TOOLS_DIR=$ARRIS_TOOLS_DIR 下没有 go/bin。"
  tools=$(cd "$ARRIS_TOOLS_DIR" && pwd)
  export PATH="$tools/go/bin:$PATH"
  GOPATH="$(native_path "$tools")/gopath"
  GOCACHE="$(native_path "$tools")/gocache"
  export GOPATH GOCACHE
elif [ ! -d "$ROOT/.tools/go/bin" ]; then
  case $(uname -s) in
    MINGW* | MSYS* | CYGWIN*)
      die "没找到项目自带的 Go（$ROOT/.tools/go）。在克隆出来的目录里出包时，用 ARRIS_TOOLS_DIR 指向主仓库的 .tools，例如：
  ARRIS_TOOLS_DIR=主仓库的根目录/.tools bash scripts/release.sh"
      ;;
  esac
fi
command -v go >/dev/null || die "找不到 go。"
info "$(go version)（$(command -v go)）"
info "Node $(node --version)，npm $(npm --version)"
info "模块缓存 $(go env GOMODCACHE)"

# ---------------------------------------------------------------------------
STEP="导出提交 $SHORT"
WORK=$(mktemp -d)
PUB_TMP=''
cleanup_work() {
  rm -rf "$WORK"
  if [ -n "$PUB_TMP" ]; then rm -rf "$PUB_TMP"; fi
}
trap 'status=$?; cleanup_work; if [ "$status" != 0 ]; then printf "\n出包失败：在「%s」这一步（退出码 %s）。上面是原因。\n" "$STEP" "$status" >&2; fi' EXIT
SRC=$WORK/src
mkdir -p "$SRC"
git archive --format=tar "$COMMIT" | tar -x -C "$SRC" || die "导出提交 $SHORT 失败。"
# 安装脚本和 systemd 单元在 Linux 上用：不能带 Windows 的换行（.gitattributes 已经要求 LF，这里再核对一遍）。
# 先把文件清单写进文件、检查 find 成功，再逐个读（进程替换里的失败不会传出来）。
# 用 tr 数回车，不在 bash 里写回车字符：Git Bash 会把命令替换 $(…) 里的 $'\r' 吞掉。
find "$SRC/deploy" -type f -print0 >"$WORK/deploy-files" || die "列不出 deploy/ 下的文件。"
crlf=''
while IFS= read -r -d '' f; do
  if [ "$(tr -d '\r' <"$f" | wc -c)" != "$(wc -c <"$f")" ]; then crlf+=" ${f#"$SRC"/}"; fi
done <"$WORK/deploy-files"
[ -z "$crlf" ] || die "这些文件里有 Windows 换行（CRLF），放到 Linux 上会出错：$crlf"

# ---------------------------------------------------------------------------
STEP='构建前端（npm ci、npm run build）'
say "$STEP"
(
  cd "$SRC/web"
  npm ci --no-audit --no-fund --loglevel=error
  npm run build --silent
)
[ -f "$SRC/web/dist/index.html" ] || die "前端构建后没有 web/dist/index.html。"
[ -f "$SRC/web/dist/.vite/manifest.json" ] || die "前端构建后没有 web/dist/.vite/manifest.json（服务端靠它区分登录页的文件）。"
ASSET=$(grep -o '"file": *"assets/[^"]*"' "$SRC/web/dist/.vite/manifest.json" | head -n1 | sed 's/.*"assets\/\([^"]*\)"/\1/' || true)
[ -n "$ASSET" ] || die "web/dist/.vite/manifest.json 里找不到 assets/ 下的文件。"

# ---------------------------------------------------------------------------
STEP='编译（linux/amd64，内嵌前端）'
say "$STEP"
STAGE=$WORK/stage
PKG=$STAGE/$NAME
mkdir -p "$PKG"
(
  cd "$SRC"
  GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -tags embedweb \
    -ldflags "-s -w -X main.version=$VERSION" -o "$PKG/arris" ./cmd/arris
)

# ---------------------------------------------------------------------------
STEP='检查产物'
head=$(od -An -v -tx1 -N20 "$PKG/arris" | tr -d ' \n')
[ "${head:0:10}" = 7f454c4602 ] && [ "${head:36:4}" = 3e00 ] || die "编出来的 arris 不是 linux/amd64 的 ELF 可执行文件。"
buildinfo=$(go version -m "$PKG/arris") || die "go version -m 读不了编出来的程序。"
grep -q -- '-tags=embedweb' <<<"$buildinfo" || die "编出来的程序没有带 embedweb 标签（前端没有内嵌）。"
grep -q 'GOOS=linux' <<<"$buildinfo" && grep -q 'GOARCH=amd64' <<<"$buildinfo" || die "编出来的程序不是 linux/amd64。"
# 模式用 -e 传：Vite 的文件名可以以 - 开头，直接放在参数里会被 grep 当成选项。
grep -aqF -e "$ASSET" "$PKG/arris" || die "程序里找不到前端文件 $ASSET：前端没有内嵌进去。"
grep -aqF -e "$VERSION" "$PKG/arris" || die "程序里找不到版本号 $VERSION。"
info "arris：linux/amd64，内嵌前端（如 assets/$ASSET），版本 $VERSION，$(du -h "$PKG/arris" | cut -f1)"

# ---------------------------------------------------------------------------
STEP='编译命令行工具（arrisctl）'
say "$STEP"
# 成员从平台下载（平台读版本目录里的 clients/）。文件名是平台、页面、安装脚本共用的约定，不要改。
CDIR=$PKG/clients
mkdir -p "$CDIR"
declare -a CLIENT_FILES=()
for target in windows/amd64 darwin/arm64 darwin/amd64 linux/amd64; do
  os=${target%/*} arch=${target#*/}
  f=arrisctl-$os-$arch
  if [ "$os" = windows ]; then f+=.exe; fi
  (
    cd "$SRC"
    GOOS=$os GOARCH=$arch CGO_ENABLED=0 go build -trimpath -buildvcs=false \
      -ldflags "-s -w -X main.version=$VERSION" -o "$CDIR/$f" ./cmd/arrisctl
  ) || die "编不出 $f（GOOS=$os GOARCH=$arch，原因见上面）。"
  [ -s "$CDIR/$f" ] || die "编出来的 $f 是空的。"
  bi=$(go version -m "$CDIR/$f") || die "go version -m 读不了 $f。"
  grep -q "GOOS=$os\$" <<<"$bi" && grep -q "GOARCH=$arch\$" <<<"$bi" && grep -q 'CGO_ENABLED=0$' <<<"$bi" ||
    die "$f 不是 $os/$arch、或者开着 cgo。"
  grep -aqF -e "$VERSION" "$CDIR/$f" || die "$f 里找不到版本号 $VERSION。"
  CLIENT_FILES+=("$f")
done
# SHA256SUMS 是 sha256sum 的标准格式（两个空格、不带 *）：自己写，Git Bash 的 sha256sum 会在文件名前加 *。
: >"$CDIR/SHA256SUMS"
while IFS= read -r f; do
  h=$(sha256sum <"$CDIR/$f" | cut -d' ' -f1)
  [[ $h =~ ^[0-9a-f]{64}$ ]] || die "算不出 $f 的 SHA-256。"
  printf '%s  %s\n' "$h" "$f" >>"$CDIR/SHA256SUMS"
done < <(printf '%s\n' "${CLIENT_FILES[@]}" | sort)
printf '%s\n' "$VERSION" >"$CDIR/VERSION"
(cd "$CDIR" && sha256sum -c --strict --quiet SHA256SUMS) || die "clients/SHA256SUMS 和文件对不上。"
# 本机能运行的那一个试运行一次：版本号是不是注入进去了（Windows 的 Git Bash 上是 .exe，Linux 上是 linux 的那个）。
native=''
case $(uname -s)-$(uname -m) in
  MINGW*-x86_64 | MSYS*-x86_64 | CYGWIN*-x86_64) native=arrisctl-windows-amd64.exe ;;
  Linux-x86_64) native=arrisctl-linux-amd64 ;;
  Darwin-arm64) native=arrisctl-darwin-arm64 ;;
  Darwin-x86_64) native=arrisctl-darwin-amd64 ;;
esac
if [ -n "$native" ]; then
  out=$("$CDIR/$native" version 2>&1) || die "运行 $native version 失败：$out"
  [ "$out" = "arrisctl $VERSION" ] || die "$native version 打印的是「$out」，应该是「arrisctl $VERSION」。"
  info "$native version：$out"
fi
info "arrisctl：${CLIENT_FILES[*]}，SHA256SUMS 已核对"

# ---------------------------------------------------------------------------
STEP='编译本机运行用的版本（windows/amd64、darwin/arm64）'
say "$STEP"
# 在自己的电脑上试、或者只在局域网里用的团队（arris local）：和服务器用的同一个提交、同一份前端、同一个版本号。
LOCAL_DIR=$WORK/local
for target in windows/amd64 darwin/arm64; do
  os=${target%/*} arch=${target#*/}
  ldir=$LOCAL_DIR/$NAME-$os-$arch
  exe=arris
  if [ "$os" = windows ]; then exe=arris.exe; fi
  mkdir -p "$ldir"
  (
    cd "$SRC"
    GOOS=$os GOARCH=$arch CGO_ENABLED=0 go build -trimpath -buildvcs=false -tags embedweb \
      -ldflags "-s -w -X main.version=$VERSION" -o "$ldir/$exe" ./cmd/arris
  ) || die "编不出 $os/$arch 的 arris（原因见上面）。"
  bi=$(go version -m "$ldir/$exe") || die "go version -m 读不了 $os/$arch 的 arris。"
  grep -q "GOOS=$os\$" <<<"$bi" && grep -q "GOARCH=$arch\$" <<<"$bi" && grep -q 'CGO_ENABLED=0$' <<<"$bi" &&
    grep -q -- '-tags=embedweb' <<<"$bi" || die "$os/$arch 的 arris 不是 $os/$arch、开着 cgo，或者没有带 embedweb 标签。"
  grep -aqF -e "$ASSET" "$ldir/$exe" || die "$os/$arch 的 arris 里找不到前端文件 $ASSET：前端没有内嵌进去。"
  grep -aqF -e "$VERSION" "$ldir/$exe" || die "$os/$arch 的 arris 里找不到版本号 $VERSION。"
  printf '%s\n' "$VERSION" >"$ldir/VERSION"
done
# 启动.bat：双击就运行 arris.exe local，结束时停住、看得到最后的输出。只写 ASCII、用 CRLF：cmd.exe 按系统的代码页读批处理，
# 中文会乱；数据目录默认在 arris.exe 旁边，和从哪里双击无关。
printf '@echo off\r\n"%%~dp0arris.exe" local\r\npause\r\n' >"$LOCAL_DIR/$NAME-windows-amd64/启动.bat"
native=''
case $(uname -s)-$(uname -m) in
  MINGW*-x86_64 | MSYS*-x86_64 | CYGWIN*-x86_64) native=$LOCAL_DIR/$NAME-windows-amd64/arris.exe ;;
  Darwin-arm64) native=$LOCAL_DIR/$NAME-darwin-arm64/arris ;;
esac
if [ -n "$native" ]; then
  out=$("$native" version 2>&1) || die "运行 $native version 失败：$out"
  [ "$out" = "arris $VERSION" ] || die "$native version 打印的是「$out」，应该是「arris $VERSION」。"
  info "本机试运行：$out"
fi
info "arris（本机运行用）：windows/amd64、darwin/arm64，内嵌前端，版本 $VERSION"

# ---------------------------------------------------------------------------
STEP='生成第三方许可证（THIRD_PARTY_NOTICES.txt）'
say "$STEP"
# 编进上面每个程序的 Go 模块（取并集，加上 Go 自己的许可证）和打进前端的 npm 生产依赖，各附许可证原文；三个包放同一份。
# 只读模块缓存和 npm ci 装好的 web/node_modules，不联网。缺了许可证的依赖直接让出包失败。
NOTICES=$WORK/THIRD_PARTY_NOTICES.txt
(
  cd "$SRC"
  go run ./scripts/notices.go -o "$NOTICES" -version "$VERSION" -gomodcache "$(go env GOMODCACHE)" \
    -goroot "$(go env GOROOT)" -web "$SRC/web" "$PKG/arris" "$CDIR"/arrisctl-* \
    "$LOCAL_DIR/$NAME-windows-amd64/arris.exe" "$LOCAL_DIR/$NAME-darwin-arm64/arris"
) || die "生成不了 THIRD_PARTY_NOTICES.txt（原因见上面）。"
[ -s "$NOTICES" ] || die "生成的 THIRD_PARTY_NOTICES.txt 是空的。"
info "THIRD_PARTY_NOTICES.txt：$(grep -m1 -o 'Go 模块（[0-9]* 个）' "$NOTICES")、$(grep -m1 -o 'npm 包（前端，[0-9]* 个）' "$NOTICES")"

# ---------------------------------------------------------------------------
STEP='打包'
printf '%s\n' "$VERSION" >"$PKG/VERSION"
# 本项目的许可证（AGPL-3.0）、致谢和第三方许可证：三个包都带。
for d in "$PKG" "$LOCAL_DIR/$NAME-windows-amd64" "$LOCAL_DIR/$NAME-darwin-arm64"; do
  cp "$SRC/LICENSE" "$SRC/NOTICE" "$NOTICES" "$d/" || die "复制许可证到 $d 失败。"
done
cp -R "$SRC/deploy" "$PKG/deploy"
# 本机测试用的脚本不用带到服务器上。
rm -rf "$PKG/deploy/test"
TARBALL=$NAME-linux-amd64.tar.gz

# 权限不取文件系统上的（Windows 上看不出哪个文件可执行）：目录和 arris、*.sh 是 0755，其余 0644；属主一律 root（0:0）。
# 时间戳取提交时间、文件按名字排序、gzip 不记文件名和时间。
(cd "$STAGE" && find "$NAME" -print0) >"$WORK/pkg-files" || die "列不出要打包的文件。"
sort -z "$WORK/pkg-files" >"$WORK/pkg-files.sorted" || die "给文件清单排序失败。"
declare -a dirs=() execs=() files=()
while IFS= read -r -d '' p; do
  if [ -d "$STAGE/$p" ]; then
    dirs+=("$p")
  elif [ "$p" = "$NAME/arris" ] || [[ $p == *.sh ]]; then
    execs+=("$p")
  else
    files+=("$p")
  fi
done <"$WORK/pkg-files.sorted"
[ ${#dirs[@]} -gt 0 ] && [ ${#execs[@]} -gt 0 ] && [ ${#files[@]} -gt 0 ] || die "要打包的文件清单不完整。"
common=(--format=gnu --owner=0 --group=0 --numeric-owner "--mtime=@$COMMIT_TIME" --no-recursion -C "$STAGE")
tar -cf "$WORK/pkg.tar" "${common[@]}" --mode=0755 "${dirs[@]}" "${execs[@]}"
tar -rf "$WORK/pkg.tar" "${common[@]}" --mode=0644 "${files[@]}"

# 本机运行用的两个包，同样逐字节可复现。zip 用仓库里的 scripts/mkzip.go 打（Git Bash 里没有 zip 命令；它按名字排序、时间用提交时间）。
WIN_ZIP=$NAME-windows-amd64.zip MAC_TAR=$NAME-darwin-arm64.tar.gz
[ -f "$SRC/scripts/mkzip.go" ] || die "提交 $SHORT 里没有 scripts/mkzip.go。"
(cd "$SRC" && go run ./scripts/mkzip.go -o "$WORK/$WIN_ZIP" -mtime "$COMMIT_TIME" -C "$LOCAL_DIR" "$NAME-windows-amd64") ||
  die "打不出 $WIN_ZIP（原因见上面）。"
mcommon=(--format=gnu --owner=0 --group=0 --numeric-owner "--mtime=@$COMMIT_TIME" --no-recursion -C "$LOCAL_DIR")
mname=$NAME-darwin-arm64
tar -cf "$WORK/mac.tar" "${mcommon[@]}" --mode=0755 "$mname" "$mname/arris"
tar -rf "$WORK/mac.tar" "${mcommon[@]}" --mode=0644 "$mname/LICENSE" "$mname/NOTICE" "$mname/THIRD_PARTY_NOTICES.txt" "$mname/VERSION"
gzip -n -9 <"$WORK/mac.tar" >"$WORK/$MAC_TAR"

# ---------------------------------------------------------------------------
STEP='发布'
mkdir -p "$OUT_DIR"
# 在输出目录（同一块盘）里的临时目录产出全部文件，再整个目录一次改名：不会出现缺了几个、或者包和 .sha256 不配对的情况。
PUB_TMP=$(mktemp -d "$OUT_DIR/.tmp-$NAME.XXXXXX")
gzip -n -9 <"$WORK/pkg.tar" >"$PUB_TMP/$TARBALL"
cp "$WORK/$WIN_ZIP" "$WORK/$MAC_TAR" "$PUB_TMP/" || die "复制本机运行用的包失败。"
# put_sum 文件名：在 PUB_TMP 里给它写一份 .sha256（sha256sum 的标准格式，两个空格、不带 *），输出 SHA-256。
put_sum() {
  local h
  h=$(sha256sum <"$PUB_TMP/$1" | cut -d' ' -f1)
  [[ $h =~ ^[0-9a-f]{64}$ ]] || die "算不出 $1 的 SHA-256。"
  printf '%s  %s\n' "$h" "$1" >"$PUB_TMP/$1.sha256"
  printf '%s' "$h"
}
HASH=$(put_sum "$TARBALL")
WIN_HASH=$(put_sum "$WIN_ZIP")
MAC_HASH=$(put_sum "$MAC_TAR")
# 目录里每个文件的名字和 SHA-256（比较已有的同名目录用）。
dir_manifest() { (cd "$1" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum) 2>/dev/null; }
DEST=$OUT_DIR/$NAME
if [ -e "$DEST" ]; then
  if [ "$(dir_manifest "$DEST")" = "$(dir_manifest "$PUB_TMP")" ]; then
    info "$SHOW_DIR/$NAME/ 已经有了，内容和这次出的一样，没有改动它。"
  else
    die "$SHOW_DIR/$NAME/ 已经有了，但和这次出的不一样（工具链变了？或者那份不完整）：没有覆盖。核对后删掉它再出包。"
  fi
else
  mv -T "$PUB_TMP" "$DEST" || die "没能把 $PUB_TMP 改名成 $DEST。"
  PUB_TMP=''
fi

STEP='完成'
mib() { awk -v b="$1" 'BEGIN { printf "%.1f MiB", b / 1048576 }'; }
echo
say "发布包已生成"
bytes=$(wc -c <"$DEST/$TARBALL" | tr -d ' ')
info "$SHOW_DIR/$NAME/$TARBALL（$(mib "$bytes")，$bytes 字节）"
info "$SHOW_DIR/$NAME/$TARBALL.sha256"
echo
info "命令行工具（包里的 clients/，没压缩的大小）："
for f in "${CLIENT_FILES[@]}"; do
  bytes=$(wc -c <"$CDIR/$f" | tr -d ' ')
  info "  $(printf '%-28s %10s  %s 字节' "$f" "$(mib "$bytes")" "$bytes")"
done
echo
info "本机运行用的包："
for f in "$WIN_ZIP:$WIN_HASH" "$MAC_TAR:$MAC_HASH"; do
  bytes=$(wc -c <"$DEST/${f%%:*}" | tr -d ' ')
  info "  $SHOW_DIR/$NAME/${f%%:*}（$(mib "$bytes")，$bytes 字节）"
  info "    SHA-256  ${f#*:}"
done
echo
info "SHA-256  $HASH"
info "（在服务器上核对时，和这一行逐字对照；不要只信跟着包一起传过去的 .sha256 文件）"
cat <<EOF

拷到服务器上（中转接法：平台机器和中转两台），在 root 私有的目录里核对、解开（详细步骤见 deploy/README.md 第 3 节）：
    scp $SHOW_DIR/$NAME/$TARBALL 你的用户名@机器地址:
EOF
