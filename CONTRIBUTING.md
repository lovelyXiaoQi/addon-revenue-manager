# 参与开发

团队组件管理与收益分成平台：Go 后端（单个可执行文件，内嵌前端）+ SQLite + React 前端。提交代码即表示同意你的贡献按本项目的许可证
（AGPL-3.0，见 [LICENSE](LICENSE)）发布。

## 改动怎么合进来

这个仓库是维护者那边单向同步过来的，不带提交历史。欢迎提 issue 和 PR，但 PR 不会在这里直接合并：维护者把改动搬过去，
下一次同步时出现在这里。照下面的约定写代码、测试和提交说明，搬起来最顺。

## 开发环境

- **Go**：`go.mod` 写的版本（现在是 1.27.4）。装在系统里、在 `PATH` 上就行；也可以解压到仓库根目录的 `.tools/go`（不入库）。
  在仓库根目录先运行 `source scripts/env.sh`（PowerShell 下是 `. .\scripts\env.ps1`）：有 `.tools/go` 时优先用它，并设好
  `GOTOOLCHAIN=local`、`CGO_ENABLED=0` 和模块代理。代理默认是国内的 goproxy.cn，在别处先设好 `GOPROXY` 再运行它。
- **Node 24**（带 npm）：前端在 `web/`，`npm ci` 装依赖。
- **脚本和出包**：bash（Linux，或者 Windows 的 Git Bash）、GNU tar、gzip、sha256sum；shellcheck 可选，CI 会跑。
- CGO 关着（SQLite 用的是纯 Go 的 modernc.org/sqlite），本机跑不了 `-race`，竞态检测交给 CI。

**跑起来看**：后端用本机运行的方式起来，前端用 Vite 的开发服务器，`/api` 代理到后端（`web/vite.config.ts`）：

```bash
go run ./cmd/arris local --dir data/local          # 第一次运行打印管理员 admin 的临时密码；data/ 不入库
cd web && npm run dev                               # 另开一个终端，打开它打印的地址
```

`--dir` 要写：`go run` 编出来的程序在临时目录里，默认的数据目录（程序旁边的 `arris-data`）每次都会换。

## 目录

| 路径 | 内容 |
|---|---|
| `cmd/arris/` | 平台程序：`serve`（服务器上的服务）、`local`（在自己的电脑上运行）、`init`、`db-check`、`user`、`backup`、`reset-encrypted` 等维护命令 |
| `cmd/arrisctl/` | 成员用的命令行工具和 MCP 服务 |
| `cmd/neprobe/`、`cmd/qqprobe/` | 网易开发者平台、QQ 机器人协议的探测工具：用自己的凭据运行，出一份脱敏的报告 |
| `internal/` | 业务包，每个包开头的 `// Package …` 写着它管什么。主要的：`api`（HTTP 层）、`iam` 和 `auth`（账号、登录、权限）、`netease` 和 `accounts`（网易开发者平台和托管的账号）、`catalog`（成员、组件、分成比例）、`flow`（流水和定时拉取）、`ledger`（结算期、分成、打款）、`submissions` 和 `works`（上传审批、作品操作）、`notify`、`qqbot`、`qqchan`、`qqcmd`、`qqai`（通知和 QQ 机器人）、`db`（打开库、迁移） |
| `internal/promotions/` | 推广位记录、资格、图文裁剪、每周授权和分时排期。人工和定时提交共用单件申请及回读流程，测试使用模拟服务。 |
| `internal/db/migrations/` | 表结构的迁移，按编号执行 |
| `web/` | 前端（React + Vite） |
| `deploy/` | 部署：安装脚本、systemd 单元、防火墙模板、部署手册（`deploy/README.md`）；`deploy/test/` 是脚本的自测 |
| `scripts/` | `env.sh`、`env.ps1`（开发环境）、`release.sh`（出发布包）和它用到的 `mkzip.go`、`notices.go` |
| `.github/workflows/` | CI（`ci.yml`）和出包、发布（`release.yml`） |

## 代码约定

- 标识符用英文。注释用中文，写"为什么"（业务规则、协议里看着奇怪但必须如此的地方），不要复述代码。
- 给用户看的错误信息用中文。
- 业务包返回 `*apperr.Error`（`internal/apperr`：HTTP 状态码 + 稳定代号 + 中文说明），HTTP 层统一转成 `{"code": ..., "detail": ...}`。
- 做 I/O 的函数第一个参数是 `context.Context`。不要有包级可变状态；依赖通过结构体字段传入。
- 时间通过可注入的 `Now func() time.Time` 获取，方便测试。
- 多表修改放进 `db.Tx`。
- **迁移只新增、不改**：表结构的改动一律新建迁移文件（`internal/db/migrations/` 里接着编号），已有的迁移文件一个字都不改：
  已经有在用的库了。
- 数据约定（见 `internal/db/migrations/0001_init.sql` 开头）：
  - `*_at` 是 Unix 秒（UTC）；
  - 按天的数据用北京日期 `YYYY-MM-DD`（`internal/bjtime`）；
  - 金额是整数"分"，比例是万分比（bps），钻石是整数；全程不用浮点。
- 作品 ID 是 19 位数字，一律当字符串处理，不要经过 float64。
- 新依赖要先在议题或合并请求里说明为什么需要；不要顺手 `go mod tidy` 改掉别的依赖。

## 安全

- 密码、Cookie、令牌、双因素身份认证的密钥、恢复码不得出现在错误信息、日志和审计详情里。
- 真实的 Cookie、邮箱、账号、地址不要写进代码、测试、注释、日志、提交说明和议题。测试数据用虚构的名字，示例地址用
  `203.0.113.x`、`example.com` 这类文档专用的。
- 测试不访问真实网络（网易、腾讯、模型服务都一样），用 `httptest`。
- 发现安全问题请不要公开提议题：在公开仓库用 GitHub 的私密漏洞报告（仓库页面的 Security → Report a vulnerability）。

## 界面和给人看的文字

适用于前端页面、后端返回给人看的说明、发到群里的通知、命令行工具的输出（部署手册这类文档不在此列）。

- **上下文能看出来的，不加注解。**不放说明段落、字段下面的提示、标题下面的描述、页脚的兜底句、"该做的：……"式的指导语。标签用名词，按钮用动词，状态用徽标和颜色。
- **使用者是专业人士。**不解释原理，不教操作，不安抚。出错只给事实：什么失败了，一行，必要时带代号或对方的原话。
- **信息密度向专业交易软件看齐。**表格为主，数字等宽右对齐，单位放表头，时间用紧凑写法，操作收在行内或工具栏。
- 只保留：不可恢复操作的一句确认；只显示一次的东西（恢复码）的保存动作；贴在输入框上的一行校验错误。非看不可、又无法用结构表达的，放进悬停提示，不常驻。
- **读取数据的三种时候**（前端）：第一次加载超过 300 毫秒才露出加载行或骨架行（`StateLine`、`Skeleton` 自带这个延迟）；刷新、换条件时
  旧内容留着，进度只出现在按钮上和面板顶上（`keepPreviousData`，旧内容变淡并标 `aria-busy`），不整块换成加载行；读不出来是一行
  「读取××失败（代号）」加「重试」（`BlockError`），读网易的写对方的原话，同样带「重试」。
- 术语统一：

  | 用 | 不用 |
  |---|---|
  | 双因素身份认证（放不下的徽标、表头用"双因素认证"） | 两步验证 |
  | 启用 / 停用 | 开启 / 关闭 |
  | 设置双因素身份认证、更换身份验证器 | 绑定、重新绑定、换绑 |
  | 身份验证器应用 | 验证器 |
  | 动态验证码（那 6 位数字） | 验证码 |
  | 恢复码 | 恢复代码、备用码 |
  | 安全验证（网易登录时的滑块、点选） | 验证码 |
  | 身份确认（敏感操作前再输一次密码和动态验证码） | 重新验证 |

  错误代号、接口路径、字段名、审计动作的标识是约定，不跟着改。

## 测试

- 每个包都要有测试，测试要验证行为（边界、错误路径、权限规则），不要只为了凑覆盖率。
- 需要数据库的测试用 `internal/db/dbtest`（`dbtest.New(t)` 返回一个建在临时目录、已迁移好的库）。迁移在每个测试进程里只从头跑
  一次，之后每次拷一份模板库（竞态检测下从头迁移太慢）；要从某个旧版本开始迁移的（升级测试）用 `dbtest.NewAt(t, 版本)`。
- CI 的竞态检测分五份并行跑（`.github/workflows/ci.yml` 的 race 任务）：新加的包自动落进"其余的包"那一份；新包在竞态检测下
  特别慢的话，按那里的注释挪进慢包的某一份。
- 前端的模型（不涉及 React 的部分）写在 `*-model.ts` 里，测试是 `*.test.ts`，用 `node --test` 跑。
- 改了部署脚本的，跑 `deploy/test/` 下的自测（不联网、不要 root）；`chain-test.sh` 要 Docker，CI 会跑。

## 提交前的检查

CI（`.github/workflows/ci.yml`）在推 `main`、提合并请求时运行，分两类：

- 轻量检查：「后端」（gofmt、vet、build、不带 `-race` 的全量测试）、「前端」、「脚本」；
- 重活：竞态检测（分五份）、「出包」、「链路测试」。

仓库变量 `CI_PROFILE` 设成 `light` 的仓库只跑轻量检查，重活跳过；没设时（fork 出去的仓库也是）跑全套。推 `v` 开头的标签时
`release.yml` 先调一遍全套检查再出包、建发布，`CI_PROFILE` 是 `light` 时整个跳过。

轻量检查本机都跑一遍：

```bash
source scripts/env.sh
gofmt -l $(git ls-files '*.go')                    # 没有输出
go vet ./...
go build ./...
go test -count=1 ./...
(cd web && npm ci && npm run lint && npm test && npm run build)
git ls-files -z -- '*.sh' | xargs -0 -n1 bash -n
bash deploy/test/update-test.sh && bash deploy/test/relay-test.sh && bash deploy/test/health-test.sh
```

改了出包的（`scripts/`、`web/package*.json`、`go.mod`），提交以后再出一次包（只打已提交的内容）：
`bash scripts/release.sh --out-dir /tmp/arris-try`。

## 提交说明

用 [Conventional Commits](https://www.conventionalcommits.org/zh-hans/v1.0.0/)，说明用中文：

```text
类型(范围): 一句话说清做了什么

（可选）为什么这样改、有什么要注意的。
```

- 类型：`feat` 新功能、`fix` 修问题、`docs` 文档、`test` 测试、`refactor` 不改行为的重构、`perf` 性能、`build` 出包和依赖、
  `ci` 流水线、`chore` 杂项。
- 范围写改动所在的模块，例如 `feat(ledger): 年终结算支持按成员导出`、`fix(deploy): 直连接法的防火墙提示指到第 5 节`。
- 一个提交只做一件事；行为变了的，测试一起提交。
- 不兼容的改动在说明正文里写 `BREAKING CHANGE: …`，说清升级时要做什么。
