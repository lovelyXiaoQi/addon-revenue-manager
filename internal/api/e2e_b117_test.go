package api

// b117：结果不明之后核对，网易上那件只有资源包的 md5 和回执一样、文件的地址一个都不同（有人在网易的网页上用同一个 zip 另建一件
// 也是这个样子）——found 里 match_by 是 md5；不许再发照旧；算成功并选中它要带 confirmed_platform_created（经接口走一遍）。

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestE2ECreateUnknownMD5Only(t *testing.T) {
	e := newE2E(t)
	v := e.approvedNew("只有 md5 一样那件", "只有md5")
	var created string
	e.ne.hook("POST items/categories/pe/upload", func(r *e2eReq, _ string) (int, string, bool) {
		status, body := e.ne.createLocked(r)
		created = fmt.Sprint(e.ne.nextID - 1)
		d := e.ne.items[created]
		other := func(i int) string { return fmt.Sprintf("https://x19.fp.ps.netease.com/file/elsewhere-%d", i) }
		for i, c := range d["channel"].([]any) {
			c.(map[string]any)["channel_url"] = other(i)
		}
		for _, x := range d["video_info_list"].([]any) {
			x.(map[string]any)["url"], x.(map[string]any)["cover"] = other(100), other(101)
		}
		d["corp_proof_image"] = other(200)
		return status, body, true
	})
	e.ne.abort("POST items/categories/pe/upload")
	v = e.send(v)
	s := e.step("结果不明、等够时间、核对：认出来但只凭 md5")
	s.check(v.State == "unknown", "unknown", v.State)
	e.clock.Advance(31 * time.Minute)
	e.relogin()
	v = e.sendCheck(v.ID)
	s.check(len(v.Send.Check.Found) == 1 && v.Send.Check.Found[0].ItemID == created && v.Send.Check.Found[0].Match == "same" &&
		v.Send.Check.Found[0].MatchBy == "md5", "found 一件、same、match_by md5", v.Send.Check.Found)
	s.check(v.Send.Retry.Blocked == "found_on_netease", "不许再发", v.Send.Retry)
	s = e.step("算成功：不带 confirmed_platform_created 400，带了才行")
	e.resolve(v.ID, map[string]any{"decision": "sent"}).wantError(http.StatusBadRequest, "confirmation_required")
	var done submissionView
	e.resolve(v.ID, map[string]any{"decision": "sent", "confirmed_platform_created": true}).wantStatus(http.StatusOK).decode(&done)
	s.check(done.State == "sent" && done.Send.ItemID == created, "sent、选中它", done.Send)
}
