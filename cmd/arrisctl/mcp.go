package main

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"arris/internal/arrismcp"
	"arris/internal/client"
	"arris/internal/localpack"
)

//go:embed skill
var skillFS embed.FS

// runMCP 是 arrisctl mcp：stdio 的 MCP 服务。stdout 上只有协议消息，别的都写 stderr；一个根目录都没给时拒绝启动；stdin
// 关掉时退出，在跑的上传任务停下（记成 paused，下次接着传）。
func (a *app) runMCP(ctx context.Context, roots []string, debug bool) int {
	if env := a.getenv("ARRIS_ROOTS"); env != "" {
		for _, r := range filepath.SplitList(env) {
			if r = strings.TrimSpace(r); r != "" {
				roots = append(roots, r)
			}
		}
	}
	cfg := arrismcp.Config{Roots: roots, HTTP: a.hc(), TaskDir: a.taskDir, Version: versionText(),
		Creds: func() (localpack.Creds, error) { return localpack.LoadCreds(a.getenv, a.credDir) }}
	if debug {
		// --debug：stderr 上多写每个请求的方法、路径、状态码（不写请求头、正文）。
		hc := http.Client{Timeout: 60 * time.Second}
		if a.hc() != nil {
			hc = *a.hc()
		}
		base := hc.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		hc.Transport = debugTransport{base: base, w: a.stderr}
		cfg.HTTP = &hc
	}
	srv, svc, err := arrismcp.New(cfg)
	if err != nil {
		fmt.Fprintln(a.stderr, "arrisctl mcp 没有启动："+err.Error())
		return 2
	}
	defer svc.Stop()
	// 版本和平台带的不一样时在 stderr 提示一行（后台取，取不到不吭声、不挡启动）。
	if cr, err := localpack.LoadCreds(a.getenv, a.credDir); err == nil {
		if c, err := client.New(cr.URL, cr.Token, a.hc()); err == nil {
			c.UserAgent = "arrisctl/" + version
			go a.versionNotice(ctx, c)
		}
	}
	if err := srv.Run(ctx, a.transport()); err != nil && ctx.Err() == nil {
		fmt.Fprintln(a.stderr, "arrisctl mcp 退出："+err.Error())
	}
	return 0
}

func (a *app) transport() mcp.Transport {
	if a.mcpTransport != nil {
		return a.mcpTransport
	}
	return &mcp.StdioTransport{}
}

// mcpConfig 打印各客户端的登记命令或配置片段：令牌一律是环境变量引用，不写明文。只打印，不改任何文件。
func (a *app) mcpConfig(target string, roots []string) int {
	exe, err := os.Executable()
	if err != nil {
		exe = "arrisctl"
	}
	root := "<素材目录>"
	if len(roots) > 0 {
		root = roots[0]
	}
	q := func(s string) string { return fmt.Sprintf("%q", s) }
	shq := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" } // sh 的单引号：里面什么都不展开
	psq := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }   // PowerShell 的单引号：' 写两次
	// 令牌一律不写明文：配置里写成由 AI 工具自己展开的变量引用；一行命令里用单引号包住，免得 shell 当场展开成明文（评审 L5）。
	// 不配 ARRIS_TOKEN 时用 arrisctl login 存下的令牌（它只发往 login 时的平台地址）。
	note := "# 不要把令牌明文写进配置：令牌用 arrisctl login 存在本机，或者写成变量引用（下面的写法）。"
	switch target {
	case "claude":
		fmt.Fprintln(a.stdout, note)
		fmt.Fprintln(a.stdout, "# 推荐：仓库根的 .mcp.json（${ARRIS_TOKEN} 由 Claude Code 自己展开，不经过 shell）：")
		fmt.Fprintf(a.stdout, `{"mcpServers": {"arris": {"command": %s, "args": ["mcp", "--root", %s], "env": {"ARRIS_TOKEN": "${ARRIS_TOKEN}"}}}}`+"\n", q(exe), q(root))
		fmt.Fprintln(a.stdout, "# 或者一行命令（bash / zsh，单引号不让 shell 展开）：")
		fmt.Fprintf(a.stdout, "claude mcp add --transport stdio --env 'ARRIS_TOKEN=${ARRIS_TOKEN}' arris -- %s mcp --root %s\n", shq(exe), shq(root))
		fmt.Fprintln(a.stdout, "# PowerShell（单引号字符串不展开）：")
		fmt.Fprintf(a.stdout, "claude mcp add --transport stdio --env 'ARRIS_TOKEN=${ARRIS_TOKEN}' arris -- %s mcp --root %s\n", psq(exe), psq(root))
	case "codex":
		fmt.Fprintln(a.stdout, note)
		fmt.Fprintln(a.stdout, "# ~/.codex/config.toml（env_vars 从启动 Codex 的环境里转发 ARRIS_TOKEN；工具调用 60 秒超时：上传是后台任务，不会超时）")
		fmt.Fprintf(a.stdout, "[mcp_servers.arris]\ncommand = %s\nargs = [\"mcp\", \"--root\", %s]\nenv_vars = [\"ARRIS_TOKEN\"]\n", q(exe), q(root))
	case "gemini":
		fmt.Fprintln(a.stdout, note)
		fmt.Fprintln(a.stdout, "# ~/.gemini/settings.json 或项目的 .gemini/settings.json（Gemini CLI 会抹掉继承来的、名字像令牌的环境变量，所以 env 里要显式写出；$ARRIS_TOKEN 由 Gemini CLI 展开）")
		fmt.Fprintf(a.stdout, `{"mcpServers": {"arris": {"command": %s, "args": ["mcp", "--root", %s], "env": {"ARRIS_TOKEN": "$ARRIS_TOKEN"}}}}`+"\n", q(exe), q(root))
	case "vscode":
		fmt.Fprintln(a.stdout, note)
		fmt.Fprintln(a.stdout, "# 工作区的 .vscode/mcp.json（令牌用 inputs 让 VS Code 提示输入，不落在文件里）")
		fmt.Fprintf(a.stdout, `{"inputs": [{"id": "arris-token", "type": "promptString", "description": "Arris 访问令牌", "password": true}], "servers": {"arris": {"type": "stdio", "command": %s, "args": ["mcp", "--root", %s], "env": {"ARRIS_TOKEN": "${input:arris-token}"}}}}`+"\n", q(exe), q(root))
	default:
		return a.usage("mcp config 后面是 claude、codex、gemini 或 vscode")
	}
	return 0
}

// skillFiles 是内嵌的技能文件：相对 skill/ 的路径 → 内容。
func skillFiles() (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(skillFS, "skill", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := skillFS.ReadFile(p)
		out[strings.TrimPrefix(p, "skill/")] = data
		return err
	})
	return out, err
}

// skillInstall 把技能写到 <基>/.claude/skills/arris-upload/ 和 <基>/.agents/skills/arris-upload/：基是用户目录，--project 是
// 当前目录，--dir 是指定的目录（直接写进 <dir>/arris-upload/）。已有且内容一样的不动；不一样的覆盖并说明；dry 只列出。
func (a *app) skillInstall(project bool, dir string, dry bool) int {
	files, err := skillFiles()
	if err != nil {
		return a.fail(err)
	}
	var targets []string
	switch {
	case dir != "":
		targets = []string{filepath.Join(dir, "arris-upload")}
	default:
		base, err := os.UserHomeDir()
		if project {
			base, err = os.Getwd()
		}
		if err != nil {
			return a.fail(err)
		}
		targets = []string{filepath.Join(base, ".claude", "skills", "arris-upload"), filepath.Join(base, ".agents", "skills", "arris-upload")}
	}
	for _, t := range targets {
		for rel, data := range files {
			dst := filepath.Join(t, filepath.FromSlash(rel))
			// 目的地（目录本身、中间的目录、要写的文件）是符号链接或联接时拒绝，不跟着走（评审 L6）。
			if p, bad := linkOnPath(t, dst); bad {
				return a.fail(fmt.Errorf("%s 是符号链接或目录联接：不往里写（技能文件只写普通的目录和文件）", p))
			}
			old, err := os.ReadFile(dst)
			switch {
			case err == nil && bytes.Equal(old, data):
				fmt.Fprintln(a.stdout, "  一样，不动："+dst)
				continue
			case dry:
				fmt.Fprintln(a.stdout, "  会写："+dst)
				continue
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return a.fail(err)
			}
			// 先写临时文件再改名：改名替换的是目录项本身，不会顺着链接写到别处。临时文件是随机名、O_EXCL 新建的（评审复查 L6）：
			// 别人预先放好的同名链接不会被顺着写。
			if err := writeNew(filepath.Dir(dst), dst, data); err != nil {
				return a.fail(err)
			}
			what := "写了"
			if old != nil {
				what = "内容不同，覆盖了"
			}
			fmt.Fprintln(a.stdout, "  "+what+"："+dst)
		}
	}
	return 0
}

// writeNew 在 dir 里用随机名、O_EXCL 新建一个临时文件写好 data（0644），再改名成 dst；失败时删掉临时文件。
func writeNew(dir, dst string, data []byte) error {
	f, err := os.CreateTemp(dir, ".arrisctl-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, 0o644)
	}
	if werr == nil {
		werr = os.Rename(tmp, dst)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

// debugTransport 在 stderr 上记每个请求的方法、路径、状态码。
type debugTransport struct {
	base http.RoundTripper
	w    io.Writer
}

func (d debugTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := d.base.RoundTrip(r)
	if err != nil {
		fmt.Fprintf(d.w, "arrisctl：%s %s → 没拿到回答\n", r.Method, r.URL.Path)
		return resp, err
	}
	fmt.Fprintf(d.w, "arrisctl：%s %s → %d\n", r.Method, r.URL.Path, resp.StatusCode)
	return resp, nil
}

// linkOnPath：从 base 的上一级起到 dst，有哪一段是符号链接或目录联接（Lstat 看到的不是普通目录、普通文件）。不存在的段不算。
func linkOnPath(base, dst string) (string, bool) {
	parts := []string{filepath.Dir(base)}
	rel, err := filepath.Rel(filepath.Dir(base), dst)
	if err != nil {
		return dst, true
	}
	cur := filepath.Dir(base)
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, seg)
		parts = append(parts, cur)
	}
	for _, p := range parts[1:] {
		st, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsDir() && !st.Mode().IsRegular() {
			return p, true
		}
	}
	return "", false
}
