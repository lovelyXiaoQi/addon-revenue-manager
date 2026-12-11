package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"arris/internal/config"
	"arris/internal/db"
	"arris/internal/iam"
)

// user 是账号维护命令。网页没有注册入口，第一个管理员只能这样建。
func (a *app) user(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	switch args[0] {
	case "create":
		return a.userCreate(ctx, args[1:])
	case "list":
		return a.userList(ctx, args[1:])
	case "reset-password":
		return a.withUsername(ctx, args[1:], a.userResetPassword)
	case "reset-totp":
		return a.withUsername(ctx, args[1:], a.userResetTOTP)
	case "unlock":
		return a.withUsername(ctx, args[1:], a.userUnlock)
	}
	fmt.Fprintf(a.stderr, "不认识的命令：user %s\n\n", args[0])
	return errUsage
}

// openIAM 读配置、打开数据库并迁移到最新结构，组装账号服务。调用方负责关闭数据库。create 为真时（只有 user create）
// 库不存在就新建（首次安装建第一个管理员）；为假时库不存在、结构版本是 0 都拒绝，什么都不新建（见 existingdb.go）。
// 已有的库不是这个平台的（db.Identify）时都拒绝，不升级、不写入。
//
// 账号维护命令不加密、也不解密任何东西，服务器密钥对不对都照常工作（密钥丢了时正要用 reset-totp）；
// 取密钥的办法见 serverKeyForCLI。手上的密钥和库里的数据对不上时提醒一句。
func (a *app) openIAM(ctx context.Context, create bool) (*iam.Service, *sql.DB, error) {
	if a.cliConfig != nil {
		return a.openIAMWith(ctx, *a.cliConfig, create)
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, err
	}
	return a.openIAMWith(ctx, cfg, create)
}

// openIAMWith 同 openIAM，配置由调用方给（local 用它自己算的配置）。
func (a *app) openIAMWith(ctx context.Context, cfg config.Config, create bool) (*iam.Service, *sql.DB, error) {
	open := openExistingDB
	if create {
		open = func(ctx context.Context, path string) (*sql.DB, error) {
			if err := checkBeforeCreate(ctx, path); err != nil {
				return nil, err
			}
			return db.Open(path)
		}
	}
	conn, err := open(ctx, cfg.DBPath())
	if err != nil {
		return nil, nil, err
	}
	if err := db.Migrate(ctx, conn); err != nil {
		conn.Close()
		return nil, nil, err
	}
	box, warning, err := serverKeyForCLI(ctx, cfg, conn)
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	if warning != "" && a.stderr != nil {
		fmt.Fprintln(a.stderr, "注意："+warning)
	}
	return iam.New(conn, box, cfg, a.iamOptions...), conn, nil
}

func (a *app) userCreate(ctx context.Context, args []string) error {
	fs := a.newFlagSet("user create")
	var roles stringList
	fs.Var(&roles, "role", "角色标识，可重复")
	displayName := fs.String("display-name", "", "显示名，默认与用户名相同")
	member := fs.String("member", "", "绑定的成员名称")
	passwordStdin := fs.Bool("password-stdin", false, "从标准输入读一行作为密码")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		fmt.Fprintln(a.stderr, "user create 要一个用户名")
		return errUsage
	}
	svc, conn, err := a.openIAM(ctx, true)
	if err != nil {
		return err
	}
	defer conn.Close()

	in := iam.CLINewUser{Username: positional[0], DisplayName: *displayName, Roles: roles, Member: *member}
	if *passwordStdin {
		// 先查用户名、角色、成员，免得密码都给了才发现角色写错了。
		if err := svc.CLICheckNewUser(ctx, in); err != nil {
			return err
		}
		if in.Password, err = a.readPasswordLine(); err != nil {
			return err
		}
	}
	created, err := svc.CLICreateUser(ctx, in)
	if err != nil {
		return err
	}
	roleText := strings.Join(created.Roles, ", ")
	if roleText == "" {
		roleText = "无"
	}
	fmt.Fprintf(a.stdout, "已创建账号 %s，角色：%s\n", created.Username, roleText)
	if created.TempPassword != "" {
		a.printTempPassword(created.Username, created.TempPassword)
	}
	return nil
}

// readPasswordLine 从标准输入读一行（去掉行尾的换行）。给脚本用：没有回显控制，不要在终端上手敲。
func (a *app) readPasswordLine() (string, error) {
	line, err := bufio.NewReader(a.stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("没有从标准输入读到密码")
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return "", errors.New("没有从标准输入读到密码")
	}
	return line, nil
}

func (a *app) printTempPassword(username, temp string) {
	fmt.Fprintf(a.stdout, "\n账号 %s 的临时密码（只显示这一次，首次登录后必须修改）：\n\n    %s\n\n", username, temp)
}

func (a *app) userList(ctx context.Context, args []string) error {
	positional, err := parseArgs(a.newFlagSet("user list"), args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return errUsage
	}
	svc, conn, err := a.openIAM(ctx, false)
	if err != nil {
		return err
	}
	defer conn.Close()
	users, err := svc.CLIListUsers(ctx)
	if err != nil {
		return err
	}
	if len(users) == 0 {
		fmt.Fprintln(a.stdout, "还没有账号。用 user create 创建第一个管理员。")
		return nil
	}
	for _, u := range users {
		flags := ""
		if !u.IsActive {
			flags += " [已停用]"
		}
		if u.TOTPEnabled {
			flags += " [双因素认证]"
		}
		fmt.Fprintf(a.stdout, "%-20s %-12s %s%s\n", u.Username, u.DisplayName, strings.Join(u.Roles, ","), flags)
	}
	return nil
}

// withUsername 解析"命令 用户名"，打开账号服务后交给 fn。
func (a *app) withUsername(ctx context.Context, args []string, fn func(context.Context, *iam.Service, string) error) error {
	positional, err := parseArgs(a.newFlagSet("user"), args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		fmt.Fprintln(a.stderr, "要一个用户名")
		return errUsage
	}
	svc, conn, err := a.openIAM(ctx, false)
	if err != nil {
		return err
	}
	defer conn.Close()
	return fn(ctx, svc, strings.TrimSpace(positional[0]))
}

func (a *app) userResetPassword(ctx context.Context, svc *iam.Service, username string) error {
	temp, err := svc.CLIResetPassword(ctx, username)
	if err != nil {
		return err
	}
	a.printTempPassword(username, temp)
	return nil
}

func (a *app) userResetTOTP(ctx context.Context, svc *iam.Service, username string) error {
	if err := svc.CLIResetTOTP(ctx, username); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "已清除 %s 的双因素身份认证，已识别设备已作废。\n", username)
	return nil
}

func (a *app) userUnlock(ctx context.Context, svc *iam.Service, username string) error {
	if err := svc.CLIUnlock(ctx, username); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "已解除 %s 的登录锁定和登录限速。\n", username)
	return nil
}
