package netease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// 写探测（cmd/neprobe 的 --write）才用的写请求：提审、撤回提审、自测、取消自测、删除这几条路径，和不带 Cookie 试取文件。
// 正式的写（新建、更新、传文件）在 write.go，探测工具也用那边的。平台的包（internal/accounts、internal/submissions……）不得
// 引用这里的函数（probe_write_test.go 查着）。
//
// 规矩同 write.go：每个请求只发一次、不重登重发；超时、断线、3xx、5xx、回复不是 JSON 都算"结果不明"。只认几条路径：手机版
// 的新建、更新、提审、撤回提审、自测、取消自测、删除。上架、预约上架、改价、加急、催审、弱下架、申请结算不在里面，也不要加。

// probeWritePath 是写探测能发的路径（{id} 是 19 位作品 ID）：方法 → 规则。
var probeWritePath = map[string]*regexp.Regexp{
	http.MethodPost:   regexp.MustCompile(`^items/categories/pe/(upload|[0-9]{19}/update)$`),
	http.MethodPut:    regexp.MustCompile(`^items/categories/pe/[0-9]{19}/(apply_review|cancel_review|self-test-apply|cancel_self_test)$`),
	http.MethodDelete: regexp.MustCompile(`^items/categories/pe/[0-9]{19}$`),
}

// ProbeWriteAllowed：method、path 是写探测能发的。
func ProbeWriteAllowed(method, path string) bool {
	re, ok := probeWritePath[method]
	return ok && re.MatchString(path)
}

// ProbeWrite 往开发者平台发一个写请求（POST、PUT、DELETE；body 不为 nil 时是 JSON 正文），只发一次。请求头同读接口，另加
// Content-Type: application/json;charset=UTF-8（两份参考实现都这样）。正文里不能指向任何主包、副包（见 ProbeWriteGuarded：
// 这里等于不认任何作品）。
func (c *Client) ProbeWrite(ctx context.Context, s *Session, method, path string, body []byte) *WriteResult {
	return c.ProbeWriteGuarded(ctx, s, method, path, body, ProbeDLCGuard{})
}

// ProbeWriteGuarded 同 ProbeWrite，正文先过 CheckProbeDLC(body, g)：主包 / 副包只能指向写探测自己登记的测试作品，对不上的
// 一个字节都不发（WriteNotSent）。
func (c *Client) ProbeWriteGuarded(ctx context.Context, s *Session, method, path string, body []byte, g ProbeDLCGuard) *WriteResult {
	if !ProbeWriteAllowed(method, path) {
		return &WriteResult{Outcome: WriteNotSent, Reason: "写探测不能发这个请求：" + method + " " + path}
	}
	if err := CheckProbeDLC(body, g); err != nil {
		return &WriteResult{Outcome: WriteNotSent, Reason: err.Error()}
	}
	return c.postJSON(ctx, s, method, path, body)
}

// ProbeDLCGuard 是写探测的正文里主包 / 副包能指向谁：Master 是状态文件里登记的测试主包（空 = 还没有，任何主包都不认），Works
// 是登记的全部测试作品（含主包）。
type ProbeDLCGuard struct {
	Master string
	Works  []string
}

// CheckProbeDLC 查一份写请求的正文（b84：负责人要先拿测试作品把主包 / 副包的写法试清楚，绝不能把东西挂到真作品上）：
//   - dlc_info.master 有 item_id 的，只能是 g.Master；master 是 null、缺、空对象（参考实现 MCDevManager 的写法）不涉及主包；
//   - dlc_info.slave_list 里每一项的 item_id 只能是 g.Works 里的，或者空串（新建时自己那一项还没有编号）；
//   - 顶层的 online_dlc_id、relate_item_id 不是空的（null、空串、0、"0"）时只能是 g.Works 里的；
//   - 认不出来的（正文不是 JSON 对象、dlc_info 不是对象、master 不是对象、slave_list 不是数组、编号不是字符串或数字）一律拒绝。
//
// 正文是空的（DELETE）、不带这几个键时放行。
func CheckProbeDLC(body []byte, g ProbeDLCGuard) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return errors.New("写探测的正文不是 JSON 对象，没发")
	}
	known := func(id string) bool { return id != "" && slices.Contains(g.Works, id) }
	for _, k := range []string{"online_dlc_id", "relate_item_id"} {
		v, ok := top[k]
		if !ok || isNullish(v) {
			continue
		}
		id, ok := workIDOf(v)
		if !ok || !known(id) {
			return fmt.Errorf("正文里的 %s 不是写探测登记的测试作品，没发", k)
		}
	}
	raw, ok := top["dlc_info"]
	if !ok || isNullish(raw) {
		return nil
	}
	var dlc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &dlc); err != nil {
		return errors.New("正文里的 dlc_info 不是对象，没发")
	}
	if m, ok := dlc["master"]; ok && !isNullish(m) {
		var master map[string]json.RawMessage
		if err := json.Unmarshal(m, &master); err != nil {
			return errors.New("正文里的 dlc_info.master 不是对象，没发")
		}
		if v, ok := master["item_id"]; ok || len(master) > 0 {
			id, ok := workIDOf(v)
			if !ok || g.Master == "" || id != g.Master {
				return errors.New("dlc_info.master.item_id 不是状态文件里登记的测试主包，没发（写探测只许挂到自己建的测试主包上）")
			}
		}
	}
	if l, ok := dlc["slave_list"]; ok && !isNullish(l) {
		var list []map[string]json.RawMessage
		if err := json.Unmarshal(l, &list); err != nil {
			return errors.New("正文里的 dlc_info.slave_list 不是对象的数组，没发")
		}
		for i, e := range list {
			id, ok := workIDOf(e["item_id"])
			if !ok || id != "" && !known(id) {
				return fmt.Errorf("dlc_info.slave_list 第 %d 项不是写探测登记的测试作品，没发", i+1)
			}
		}
	}
	return nil
}

// isNullish：null、空串、空对象、空数组、0、"0"。
func isNullish(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", `""`, "{}", "[]", "0", `"0"`:
		return true
	}
	return false
}

// workIDOf 是作品编号（字符串或整数）；空串算编号是空。别的类型 ok 为假。
func workIDOf(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s), true
	}
	if len(raw) > 0 && strings.Trim(string(raw), "0123456789") == "" {
		return string(raw), true
	}
	return "", false
}

// ProbeFetch 不带 Cookie 地 HEAD 一个文件地址（https、主机是 *.netease.com），只看状态码：公开主机上的文件应该能直接取。
// 同上传一样走文件服务器的直连（fileClient）。
func (c *Client) ProbeFetch(ctx context.Context, rawURL string) (int, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !strings.HasSuffix(u.Host, ".netease.com") {
		return 0, errors.New("文件地址不是 netease.com 上的 https 地址")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.String(), nil)
	if err != nil {
		return 0, errors.New("文件地址无效")
	}
	req.Header.Set("User-Agent", c.userAgent())
	hc := c.fileClient()
	hc.Timeout = defaultTimeout
	resp, err := hc.Do(req)
	if err != nil {
		return 0, bareError(err)
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}
