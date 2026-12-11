// arris 是 Arris 组件管理平台的可执行文件：启动服务，以及在服务器上维护账号和数据。
//
//	arris serve                          启动服务（数据库不存在时拒绝启动）
//	arris local [--dir 目录] [--lan]      在自己的电脑上运行（第一次运行时建数据目录、密钥、库和管理员，见 local.go）
//	arris local user reset-password admin  本机运行丢了密码、换了手机时，照它的数据目录跑 user 的子命令
//	arris init                           新建数据库，已存在就升级到最新结构
//	arris db-check [--db 文件]           只读检查数据库（完整性、结构版本、服务器密钥）
//	arris user create 用户名 --role admin  创建账号（第一个管理员只能这样建；数据库不存在时新建）
//	arris user list | reset-password | reset-totp | unlock
//	arris backup [目标文件]                在线备份数据库
//	arris reset-encrypted [--yes]        服务器密钥找不回来时清掉用它加密的数据
//	arris qq-ai-try [--file 语料]        用库里的模型配置做真模型抽测（只读）
//	arris version                        显示版本号
//
// 配置全部来自 ARRIS_* 环境变量（见 internal/config）。部署后用安装脚本生成的 arris-cli，
// 它以服务用户的身份、带着服务的环境变量运行本程序。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/config"
	"arris/internal/iam"
	"arris/internal/notify"
	"arris/internal/qqai"
	"arris/internal/qqchan"
)

// version 在构建时注入：go build -ldflags "-X main.version=1.2.3" ./cmd/arris
var version = "dev"

// app 是一次运行：输入输出和给测试替换的钩子。
type app struct {
	stdin          io.Reader
	stdout, stderr io.Writer

	// cliConfig 不为 nil 时，user 的子命令用它，不读环境变量（arris local user 设成本机运行的配置，见 local.go）。
	cliConfig *config.Config

	// 以下给测试替换，正式运行时为零值。
	iamOptions []iam.Option     // 例如低成本的 argon2 参数
	onListen   func(net.Addr)   // serve 开始监听后调用
	now        func() time.Time // backup 默认文件名里的时间
	// serve 的定时拉取轮询间隔、网易账号保活间隔；0 = 默认（syncTick、keepAliveInterval）。
	syncTick, keepAliveEvery time.Duration
	// baseScanEvery：读提交的网易现状的后台多久看一次；0 = 默认（baseScanEvery）。
	baseScanEvery time.Duration
	// tuneAccounts 在 serve 组装好网易账号管理器之后调用（测试里换成指向假网易的客户端、去掉限速）。
	tuneAccounts func(*accounts.Manager)
	// tuneNotify 在 serve 组装好通知之后、启动之前调用（测试里把对照、合并的间隔调短）。
	tuneNotify func(*notify.Service)
	// tuneQQ 在 serve 组装 QQ 机器人的运行时之前调用（测试里换成指向假腾讯的客户端、假网关）。
	tuneQQ func(*qqchan.Deps)
	// tuneQQAI 在 serve 组装好模糊指令识别之后调用（测试里把模型服务的解析、拨号、根证书接到本机的假服务上）。
	tuneQQAI func(*qqai.Service)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	a := &app{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr}
	code := a.run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

const usage = `用法：arris <命令> [参数]

  serve                           启动服务（配置来自 ARRIS_* 环境变量；数据库不存在时拒绝启动）
  local [选项]                    在自己的电脑上运行：第一次运行时建数据目录、服务器密钥、库和管理员 admin
      --dir 数据目录               默认是程序旁边的 arris-data
      --listen 地址:端口           默认 127.0.0.1:8000
      --lan                       在局域网里开放（默认听 0.0.0.0:8000，明文 HTTP）
  local user 子命令 [--dir 数据目录]
                                  照本机运行的数据目录跑 user 的子命令（先停掉 arris local），如 local user reset-password admin
  init                            新建数据库，已存在就升级到最新结构
  db-check [--db 文件]            只读检查数据库：完整性、结构版本、服务器密钥（退出码见 db-check --help）
  user create 用户名 [选项]        创建账号（第一个管理员只能这样建；数据库不存在时新建）
      --role 角色标识              可重复，如 admin、finance、member、viewer、visitor
      --display-name 显示名        默认与用户名相同
      --member 成员名称            绑定的成员
      --password-stdin            从标准输入读一行作为密码（给脚本用）；
                                  不加时生成临时密码，只显示一次，首次登录后必须修改
  user list                       列出账号
  user reset-password 用户名       生成临时密码，并让该账号所有登录失效
  user reset-totp 用户名           清除双因素身份认证，作废已识别设备
  user unlock 用户名               解除登录锁定和登录限速
  backup [目标文件]                在线备份数据库（默认放到数据目录的 backups/ 下）
  reset-encrypted [--yes]         清掉库里用旧服务器密钥加密的数据（双因素身份认证、网易凭据、
                                  通知渠道的地址和密钥、QQ 机器人的 AppSecret、模糊指令识别的
                                  API 密钥）；不加 --yes 只列出
  qq-ai-try [--file 语料文件]      用库里的模型配置对合成语料做真模型抽测（只读；详见 qq-ai-try --help；
                                  退出码：0 跑完，3 有红线失败，1 出错或中途停下）
  version                         显示版本号
`

// 退出码：0 成功，1 执行出错，2 用法不对。db-check（见 dbcheck.go）、qq-ai-try（见 qqaitry.go）有自己的退出码。
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

// errUsage 表示命令行写得不对：打印用法，退出码 2。
var errUsage = errors.New("用法不对")

func (a *app) run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, usage)
		return exitUsage
	}
	var err error
	switch args[0] {
	case "serve":
		err = a.serve(ctx, args[1:])
	case "local":
		err = a.local(ctx, args[1:])
	case "init":
		err = a.initDB(ctx, args[1:])
	case "db-check":
		return a.dbCheck(ctx, args[1:])
	case "user":
		err = a.user(ctx, args[1:])
	case "backup":
		err = a.backup(ctx, args[1:])
	case "qq-ai-try":
		return a.qqAITry(ctx, args[1:])
	case "reset-encrypted":
		err = a.resetEncrypted(ctx, args[1:])
	case "version", "--version", "-v":
		fmt.Fprintln(a.stdout, "arris "+version)
	case "help", "--help", "-h":
		fmt.Fprint(a.stdout, usage)
	default:
		fmt.Fprintf(a.stderr, "不认识的命令：%s\n\n%s", args[0], usage)
		return exitUsage
	}
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(a.stdout, usage)
		return exitOK
	case errors.Is(err, errUsage):
		fmt.Fprint(a.stderr, usage)
		return exitUsage
	}
	fmt.Fprintf(a.stderr, "错误：%s\n", message(err))
	return exitError
}

// message 是给人看的出错原因：业务错误只取中文说明，不带代号。
func message(err error) string {
	if e, ok := apperr.As(err); ok {
		return e.Message
	}
	return err.Error()
}

// parseArgs 解析选项，选项可以写在普通参数的前后任何位置（arris-cli user create 用户名 --role admin）。
// 标准库的 flag 遇到第一个普通参数就停下，所以这里一段一段地接着解析；"--" 之后的全部当作普通参数。
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			// flag 包已经把具体哪里不对打印出来了。
			return nil, errUsage
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional, nil
		}
		if consumed := len(args) - len(rest); consumed > 0 && args[consumed-1] == "--" {
			return append(positional, rest...), nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

// newFlagSet 建一个选项集：出错时 flag 包只打印哪里不对，用法由 run 统一打印。
func (a *app) newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	fs.Usage = func() {}
	return fs
}

// stringList 是可以重复出现的选项（--role a --role b）。
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }
