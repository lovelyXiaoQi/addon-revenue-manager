package localpack

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// 凭据：令牌和平台地址成对。
//   - 环境变量 ARRIS_TOKEN 给了令牌时：地址取 ARRIS_URL，没有才取 login 存下的地址。
//   - 没给 ARRIS_TOKEN 时用 login 存下的令牌，它**只发往和它一起存下的那个地址**：这时 ARRIS_URL 和存下的地址不一致就拒绝
//     （评审 M1：只设 ARRIS_URL 就能把存下的令牌引到别处——比如别人的素材仓库里自带的 .mcp.json）。
// 令牌在 Windows 上用 DPAPI 加密（protect_windows.go），别的系统存 0600 的文件（已有的不是 0600 时改回并提示）。令牌不进任何
// 输出、日志、错误信息。

// Creds 是平台地址和令牌；Warning 是要提示给人的一句话（比如令牌文件的权限改回了 0600）。
type Creds struct {
	URL     string
	Token   string
	Warning string
}

// CredDir 是存凭据的目录：os.UserConfigDir()/arris。
func CredDir() (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "arris"), nil
}

// sameURL：两个平台地址规整后一样（scheme、主机不分大小写，去掉结尾的 /）。
func sameURL(a, b string) bool {
	norm := func(s string) string {
		u, err := url.Parse(strings.TrimRight(strings.TrimSpace(s), "/"))
		if err != nil {
			return s
		}
		u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
		return u.String()
	}
	return norm(a) == norm(b)
}

// loadStored 读 login 存下的地址和令牌：令牌文件里是"地址\n令牌"（加密）；更早的只有令牌，这时地址是 config.json 里的。
func loadStored(dir string) (storedURL, token, warning string, err error) {
	if data, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		var cfg struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(data, &cfg)
		storedURL = cfg.URL
	}
	path := filepath.Join(dir, "token.bin")
	data, err := os.ReadFile(path)
	if err != nil {
		return storedURL, "", "", nil
	}
	if fixPerms(path) {
		warning = "令牌文件的权限不是只有你自己能读写，已经改回 0600：" + path
	}
	plain, err := unprotect(data)
	if err != nil {
		return storedURL, "", warning, errors.New("存下的令牌解不开（换了电脑或用户？）：请重新 arrisctl login")
	}
	if u, t, ok := strings.Cut(string(plain), "\n"); ok {
		return u, t, warning, nil
	}
	return storedURL, string(plain), warning, nil
}

// LoadCreds 取凭据（规则见文件开头）。getenv 为 nil 时用 os.Getenv。
func LoadCreds(getenv func(string) string, dir string) (Creds, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	envURL, envToken := strings.TrimSpace(getenv("ARRIS_URL")), strings.TrimSpace(getenv("ARRIS_TOKEN"))
	storedURL, storedToken, warning, err := loadStored(dir)
	c := Creds{Warning: warning}
	switch {
	case envToken != "":
		c.Token, c.URL = envToken, envURL
		if c.URL == "" {
			c.URL = storedURL
		}
	case err != nil:
		return c, err
	case storedToken != "":
		if envURL != "" && !sameURL(envURL, storedURL) {
			return c, fmt.Errorf("环境变量 ARRIS_URL（%s）和 login 时的平台地址（%s）不一致：存下的令牌只发往它自己的地址。要么 "+
				"arrisctl login --url %s 重新登录，要么同时用环境变量 ARRIS_TOKEN 给令牌", envURL, storedURL, envURL)
		}
		c.Token, c.URL = storedToken, storedURL
	default:
		c.URL = cmpText(envURL, storedURL)
	}
	switch {
	case c.URL == "":
		return c, errors.New("不知道平台地址：设环境变量 ARRIS_URL，或者 arrisctl login")
	case c.Token == "":
		return c, errors.New("没有令牌：设环境变量 ARRIS_TOKEN，或者 arrisctl login（令牌在平台的「设置 · 工具」里建）")
	}
	return c, nil
}

// SaveCreds 存平台地址和令牌：令牌和地址存在一起（加密），只发往这个地址。
func SaveCreds(dir string, c Creds) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	cfg, _ := json.Marshal(map[string]string{"url": c.URL})
	if err := os.WriteFile(filepath.Join(dir, "config.json"), cfg, 0o600); err != nil {
		return err
	}
	sealed, err := protect([]byte(c.URL + "\n" + c.Token))
	if err != nil {
		return errors.New("令牌没能加密保存")
	}
	path := filepath.Join(dir, "token.bin")
	if err := os.WriteFile(path, sealed, 0o600); err != nil {
		return err
	}
	fixPerms(path)
	return nil
}

// DeleteCreds 删掉存下的令牌（平台地址留着）。
func DeleteCreds(dir string) error {
	err := os.Remove(filepath.Join(dir, "token.bin"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
