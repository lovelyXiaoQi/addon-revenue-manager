//go:build ignore

// notices 生成发布包里的 THIRD_PARTY_NOTICES.txt：编进程序的 Go 模块（含 Go 的标准库和运行时）和打进前端的 npm 生产依赖，
// 每一项写名字、版本、许可证原文。scripts/release.sh 出包时调它；不联网，只读本机已有的东西：
//
//		go run ./scripts/notices.go -o 输出文件 -version 版本 -gomodcache 模块缓存 -goroot GOROOT -web web目录 程序…
//
//	  - Go 模块：从给的每个程序里读编进去的模块清单（和 go version -m 一样），取并集；许可证原文从模块缓存里这个版本的
//	    目录读（根目录下 LICENSE、LICENCE、COPYING、NOTICE、UNLICENSE 开头的文件）。另附 GOROOT 的 LICENSE（标准库和运行时）。
//	  - npm：web/package-lock.json 里不是开发依赖（没有 dev、devOptional 标记）的包；原文从 web/node_modules 里那个包的目录读。
//	    包里没有许可证文件的，照实写出 package.json 声明的许可证，不编造原文。
//
// 一个 Go 模块找不到许可证文件、npm 的包没装上，都报错退出：宁可出不了包，也不发缺了许可证的包。
// 输出按名字排序、换行统一成 LF：同样的输入逐字节相同。
package main

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|unlicense)`)

type entry struct {
	name, version string
	texts         []text // 许可证文件：文件名和内容
	declared      string // 没有许可证文件时 package.json 声明的
}

type text struct{ file, body string }

func main() {
	out := flag.String("o", "", "输出文件")
	version := flag.String("version", "", "发布包的版本号")
	modcache := flag.String("gomodcache", "", "Go 模块缓存（go env GOMODCACHE）")
	goroot := flag.String("goroot", "", "GOROOT（go env GOROOT）")
	web := flag.String("web", "", "web 目录（装好了 node_modules）")
	flag.Parse()
	if *out == "" || *version == "" || *modcache == "" || *goroot == "" || *web == "" || flag.NArg() == 0 {
		fail(errors.New("用法：go run ./scripts/notices.go -o 输出 -version 版本 -gomodcache 目录 -goroot 目录 -web 目录 程序…"))
	}
	goVersion, mods, err := goModules(flag.Args(), *modcache)
	if err != nil {
		fail(err)
	}
	goLicense, err := os.ReadFile(filepath.Join(*goroot, "LICENSE"))
	if err != nil {
		fail(fmt.Errorf("读不了 Go 自己的许可证：%w", err))
	}
	npm, err := npmPackages(*web)
	if err != nil {
		fail(err)
	}

	var b bytes.Buffer
	fmt.Fprintf(&b, "Arris 组件管理平台 %s：第三方许可证\n\n", *version)
	b.WriteString("这个发布包里的程序编进了下面这些第三方代码：Go 的标准库和运行时、Go 模块，以及打进前端的 npm 包。\n")
	b.WriteString("每一项列出名字、版本和它的许可证原文。本项目自己的许可证见 LICENSE（AGPL-3.0），致谢见 NOTICE。\n")
	section(&b, fmt.Sprintf("Go 标准库和运行时（%s）", goVersion))
	b.WriteString(normalize(string(goLicense)))
	section(&b, fmt.Sprintf("Go 模块（%d 个）", len(mods)))
	for _, m := range mods {
		write(&b, m)
	}
	section(&b, fmt.Sprintf("npm 包（前端，%d 个）", len(npm)))
	for _, p := range npm {
		write(&b, p)
	}
	if err := os.WriteFile(*out, b.Bytes(), 0o644); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "notices："+err.Error())
	os.Exit(1)
}

func section(b *bytes.Buffer, title string) {
	fmt.Fprintf(b, "\n\n%s\n%s\n%s\n", strings.Repeat("=", 80), title, strings.Repeat("=", 80))
}

func write(b *bytes.Buffer, e entry) {
	fmt.Fprintf(b, "\n%s\n%s %s\n%s\n", strings.Repeat("-", 80), e.name, e.version, strings.Repeat("-", 80))
	if len(e.texts) == 0 {
		fmt.Fprintf(b, "（包里没有许可证文件；package.json 声明的许可证是 %s）\n", e.declared)
		return
	}
	for i, t := range e.texts {
		if len(e.texts) > 1 {
			if i > 0 {
				b.WriteString("\n")
			}
			fmt.Fprintf(b, "[%s]\n", t.file)
		}
		b.WriteString(t.body)
	}
}

// normalize：换行统一成 LF，去掉开头的 BOM，结尾正好一个换行。
func normalize(s string) string {
	s = strings.TrimPrefix(s, "\xef\xbb\xbf")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimRight(s, "\n") + "\n"
}

// licenseTexts 读目录 dir 根下的许可证文件（按文件名排序）。
func licenseTexts(dir string) ([]text, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []text
	for _, e := range entries {
		if !e.Type().IsRegular() || !licenseFile.MatchString(e.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, text{file: e.Name(), body: normalize(string(data))})
	}
	slices.SortFunc(out, func(a, b text) int { return strings.Compare(a.file, b.file) })
	return out, nil
}

// goModules 读每个程序编进去的模块（替换过的按替换后的），取并集，从模块缓存读许可证。返回编程序用的 Go 版本。
func goModules(binaries []string, modcache string) (string, []entry, error) {
	seen := map[string]bool{}
	var mods []entry
	goVersion := ""
	for _, bin := range binaries {
		info, err := buildinfo.ReadFile(bin)
		if err != nil {
			return "", nil, fmt.Errorf("读不了 %s 的模块清单：%w", bin, err)
		}
		if goVersion == "" {
			goVersion = info.GoVersion
		} else if goVersion != info.GoVersion {
			return "", nil, fmt.Errorf("程序是不同的 Go 版本编的：%s、%s", goVersion, info.GoVersion)
		}
		for _, d := range info.Deps {
			if d.Replace != nil {
				d = d.Replace
			}
			key := d.Path + "@" + d.Version
			if seen[key] {
				continue
			}
			seen[key] = true
			dir := filepath.Join(modcache, escape(d.Path)+"@"+escape(d.Version))
			texts, err := licenseTexts(dir)
			if err != nil {
				return "", nil, fmt.Errorf("读不了模块 %s 的目录（%s）：%w", key, dir, err)
			}
			if len(texts) == 0 {
				return "", nil, fmt.Errorf("模块 %s 里没有许可证文件（%s）", key, dir)
			}
			mods = append(mods, entry{name: d.Path, version: d.Version, texts: texts})
		}
	}
	slices.SortFunc(mods, func(a, b entry) int { return strings.Compare(a.name+"@"+a.version, b.name+"@"+b.version) })
	return goVersion, mods, nil
}

// escape 是模块缓存里的路径写法：大写字母写成 ! 加小写（golang.org/x/mod/module 的 EscapePath）。
func escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsUpper(r) {
			b.WriteByte('!')
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// npmPackages 是 package-lock.json 里的生产依赖（没有 dev、devOptional 标记的包），按名字排序。
func npmPackages(web string) ([]entry, error) {
	raw, err := os.ReadFile(filepath.Join(web, "package-lock.json"))
	if err != nil {
		return nil, err
	}
	var lock struct {
		LockfileVersion int `json:"lockfileVersion"`
		Packages        map[string]struct {
			Version     string `json:"version"`
			Dev         bool   `json:"dev"`
			DevOptional bool   `json:"devOptional"`
			Optional    bool   `json:"optional"`
			Link        bool   `json:"link"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		return nil, fmt.Errorf("读不了 package-lock.json：%w", err)
	}
	if lock.LockfileVersion < 2 {
		return nil, fmt.Errorf("package-lock.json 是第 %d 版，要第 2 版以上（npm 7 起）", lock.LockfileVersion)
	}
	var out []entry
	for key, p := range lock.Packages {
		if key == "" || p.Dev || p.DevOptional || p.Link {
			continue
		}
		dir := filepath.Join(web, filepath.FromSlash(key))
		pj, err := os.ReadFile(filepath.Join(dir, "package.json"))
		if errors.Is(err, os.ErrNotExist) && p.Optional {
			continue // 这个平台上没装的可选依赖
		}
		if err != nil {
			return nil, fmt.Errorf("前端依赖 %s 没装上（先 npm ci）：%w", key, err)
		}
		var meta struct {
			Name    string          `json:"name"`
			Version string          `json:"version"`
			License json.RawMessage `json:"license"`
		}
		if err := json.Unmarshal(pj, &meta); err != nil {
			return nil, fmt.Errorf("读不了 %s 的 package.json：%w", key, err)
		}
		if meta.Version != p.Version {
			return nil, fmt.Errorf("%s 装的是 %s，package-lock.json 里是 %s（先 npm ci）", key, meta.Version, p.Version)
		}
		texts, err := licenseTexts(dir)
		if err != nil {
			return nil, err
		}
		name := meta.Name
		if name == "" {
			name = key[strings.LastIndex(key, "node_modules/")+len("node_modules/"):]
		}
		out = append(out, entry{name: name, version: meta.Version, texts: texts, declared: declared(meta.License)})
	}
	slices.SortFunc(out, func(a, b entry) int { return strings.Compare(a.name+"@"+a.version, b.name+"@"+b.version) })
	return out, nil
}

// declared 是 package.json 的 license 字段：字符串，或者旧写法的 {"type": …}。
func declared(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		return s
	}
	var o struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &o) == nil && o.Type != "" {
		return o.Type
	}
	return "（没有写）"
}
