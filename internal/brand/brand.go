// Package brand 是团队名称和图标（b150）：平台做成给别的开发团队用的模板，每个团队部署后填自己的名称、传自己的图标，界面、
// 飞书消息的标题、验证器应用里的发行方都显示它们。技术代号（程序名 arris、令牌前缀、MCP 的名字、模块名）不跟着变。
//
// 存在库里的 brand 表（迁移 0044，至多一行）：没有这一行、或者名称是空串，就是"没设过"，显示用 DefaultName；没传过图标用
// DefaultIcon（程序里画的，每次都一样）。
//
//   - 名称：去掉首尾空白后 1–20 个字符（按 Unicode 字符计），不含控制字符和格式字符（Cc、Cf：双向控制符、零宽字符都在里面），
//     不能换行（CheckName）；
//   - 图标：PNG 或 JPEG，按文件头认，不看请求的 Content-Type；不超过 MaxIconBytes；先只读宽高（32–2048 像素），JPEG 再数一遍
//     扫描段（internal/jpegscan：顺序式每个分量只在一个扫描里，渐进式最多 64 个扫描），通过了才完整解码，再重新编码成 PNG
//     存库（去掉元数据，也挡住拼接在图片后面的内容）。版本号是规范化 PNG 的 SHA-256 前 12 位十六进制。
//
// 别的包要用名称时读库里的当前值（DisplayName），改了马上生效；图标的字节按版本号缓存在 Store 里。
package brand

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"arris/internal/db"
)

const (
	// DefaultName 是没设过名称时显示的名称。
	DefaultName = "组件管理平台"
	// MaxNameRunes 是名称最多几个字符（去掉首尾空白后，按 Unicode 字符计）。
	MaxNameRunes = 20
)

// Info 是给界面看的品牌：Name 没设过时是 ""（界面自己显示默认的）。CustomIcon 说传没传过图标：传过时 IconVersion 是那份
// 图标的版本号（Version），没传过时是 DefaultIconVersion()。判断用 CustomIcon，不要比较版本号的字符串。
//
// Accent 是界面主色（b160）：没设过（用默认那一套）是 ""，否则是小写的 "#rrggbb"。后端只认这两种写法，不认识前端的预设名字。
type Info struct {
	Name        string
	IconVersion string
	CustomIcon  bool
	Accent      string
}

// CheckAccent 检查界面主色：合规时返回存库的写法（"" 原样；"#RRGGBB" 大小写都收，换成小写），不合规时 problem 是给人看的
// 原因（不带字段名，接口层加）。首尾的空白不去掉，带了就不合规。
func CheckAccent(raw string) (accent, problem string) {
	if raw == "" {
		return "", ""
	}
	if len(raw) != 7 || raw[0] != '#' {
		return "", "要是 # 加 6 位十六进制（如 #3b82f6），或者空字符串（回到默认）"
	}
	for i := 1; i < 7; i++ {
		c := raw[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return "", "要是 # 加 6 位十六进制（如 #3b82f6），或者空字符串（回到默认）"
		}
	}
	return strings.ToLower(raw), ""
}

// CheckName 检查团队名称：合规时返回去掉首尾空白的名称，不合规时 problem 是给人看的原因（不带字段名，接口层加）。
func CheckName(raw string) (name, problem string) {
	if !utf8.ValidString(raw) {
		return "", "不是有效的 UTF-8 文字"
	}
	name = strings.TrimSpace(raw)
	for _, r := range name {
		switch {
		case r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' || r == '\u0085':
			return "", "不能换行"
		case unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r):
			return "", "不能含控制字符或格式字符（包括双向控制符、零宽字符）"
		}
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > MaxNameRunes {
		return "", "去掉首尾空白后应为 1–20 个字符"
	}
	return name, ""
}

// Name 是库里设的团队名称；没设过是 ""。
func Name(ctx context.Context, q db.Querier) (string, error) {
	var name string
	err := q.QueryRowContext(ctx, `SELECT name FROM brand WHERE id = 1`).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// DisplayName 是显示用的团队名称：没设过时是 DefaultName。飞书消息的标题前缀、验证器应用里的发行方用它，每次读库里的当前值。
func DisplayName(ctx context.Context, q db.Querier) (string, error) {
	name, err := Name(ctx, q)
	if err != nil {
		return "", err
	}
	return OrDefault(name), nil
}

// OrDefault 把没设过的名称（空串）换成 DefaultName。
func OrDefault(name string) string {
	if name == "" {
		return DefaultName
	}
	return name
}
