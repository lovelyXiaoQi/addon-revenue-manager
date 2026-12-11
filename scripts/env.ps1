# 在 PowerShell 里 `. .\scripts\env.ps1` 后即可直接用 go。
# 优先用项目自带的工具链（.tools\go），缓存也放在 .tools 下，不碰用户目录。
$root = Split-Path -Parent $PSScriptRoot
if (Test-Path "$root\.tools\go\bin\go.exe") {
    $env:PATH = "$root\.tools\go\bin;$env:PATH"
    $env:GOPATH = "$root\.tools\gopath"
    $env:GOCACHE = "$root\.tools\gocache"
}
$env:GOTOOLCHAIN = "local"
$env:GOFLAGS = "-modcacherw"
$env:CGO_ENABLED = "0"
# 国内网络下的模块代理与校验库
if (-not $env:GOPROXY) { $env:GOPROXY = "https://goproxy.cn,direct" }
if (-not $env:GOSUMDB) { $env:GOSUMDB = "sum.golang.google.cn" }
