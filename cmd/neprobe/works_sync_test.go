package main

import (
	"net/url"
	"strings"
	"testing"
)

// --works --works-sync：只读、≤ 7 个请求；手机版里同步生成电脑版的作品的同步字段照写、sync_item_info 的形状（枚举照写、文字
// 只报长度、channel 的地址只报形状）、电脑版对应的那件、表单配置里电脑版这一侧；作品 ID 打码，作品名不出现。
func TestWorksSync(t *testing.T) {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1")
	const pe, pc = "4656000000000008486", "4657000000000009999"
	tr.fake.itemLists = map[string]string{
		"/items/categories/pe/": `{"status":"ok","data":{"count":2,"item":[` +
			`{"item_id":"4656000000000000001","item_name":"不同步SECRET","status":"online","pri_type":2,"sync_pc_flag":false},` +
			`{"item_id":"` + pe + `","item_name":"作品SECRET甲","status":"online","pri_type":2,"sync_pc_flag":true,"can_synchronize_pc":true}]}}`,
		"/items/categories/comp/": `{"status":"ok","data":{"count":1,"item":[` +
			`{"item_id":"` + pc + `","item_name":"作品SECRET甲电脑版","status":"online","sync_pc_flag":true,"relate_item_id":"` + pe + `","item_real_status":1}]}}`,
	}
	details := map[string]string{
		"/items/categories/pe/" + pe: `{"status":"ok","data":{"item_id":"` + pe + `","item_name":"作品SECRET甲","sync_pc_flag":true,"is_sync":false,` +
			`"relate_item_id":"` + pc + `","can_update_pc":true,"sync_item_info":{"item_id":"` + pc + `","item_name":"电脑版名SECRET","category":"comp",` +
			`"pri_type":3,"sub_type":7,"include_map":false,"available_scope":"client","game_host":null,"weak_offline":false,"tag":[3,5],` +
			`"label_type_list":[],"brief":"简介SECRET很长的一段","info":"<p>详情SECRET</p>","requirement":[],"weak_offline_reason":"",` +
			`"channel":[{"channel_id":9,"channel_url":"https://x19.fp.ps.netease.com/file/PATHSECRET.png","channel_required":false,"version":1}]}}}`,
		"/items/categories/comp/" + pc: `{"status":"ok","data":{"item_id":"` + pc + `","sync_pc_flag":true,"relate_item_id":"` + pe + `",` +
			`"status":"online","item_real_status":1,"item_version":"1.2","brief":"简介SECRET"}}`,
		"/items/mc_consts/": `{"status":"ok","data":{"channel":{"comp":[{"height":300,"id":9,"title":"首页-轮播图","version":1,"vip_only":false,"width":1082}],` +
			`"pe":[]},"tag":{"comp":[{"id":3,"title":"科技"}]},"sub_type":{"pc":{"3":[{"id":7,"title":"功能"}]},"pe":{}},` +
			`"pri_type":{"comp":[{"id":3,"title":"功能组件"}]},"available_scope":[{"id":"client","title":"客户端"}],` +
			`"charge_type":{"pc":[{"id":"mods","title":"模组"}]},"pc_sync_switch":"1"}}`,
	}
	tr.fake.custom = func(path string, _ url.Values) (string, bool) {
		body, ok := details[path]
		return body, ok
	}
	if code := tr.run(t, "--works", "--works-sync"); code != exitOK {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	r := tr.worksReport(t)
	if len(tr.fake.paths) > 7 {
		t.Fatalf("请求 %d 个：%v", len(tr.fake.paths), tr.fake.paths)
	}
	for _, m := range tr.fake.methods {
		if m != "GET" {
			t.Fatalf("有 %s 请求", m)
		}
	}
	for _, want := range []string{"挑了 1 件", "详情 sync_pc_flag：true（真假）", "详情 relate_item_id：4657…9999", "列表行 can_synchronize_pc：true",
		"详情里没有 can_synchronize_pc_old", "sync_item_info：对象", "category：\"comp\"（字符串）", "tag：[3,5]（数组）", "brief：字符串（13 字）",
		"requirement：数组 0 个", "channel_required false；channel_url 字符串（主机 x19.fp.ps.netease.com）", "电脑版对应的作品 4657…9999",
		"列表行：sync_pc_flag true、relate_item_id 4656…8486", "详情：sync_pc_flag true", "其余键", "channel.comp：数组 1 项", "\"title\":\"首页-轮播图\"",
		"tag.comp：数组 1 项", "sub_type.pc：对象", "charge_type.pc", "available_scope：数组 1 项", "带 sync 的 pc_sync_switch"} {
		if !strings.Contains(r, want) {
			t.Errorf("报告里没有 %q", want)
		}
	}
	for _, bad := range []string{"SECRET", pe, pc, "PATHSECRET"} {
		if strings.Contains(r, bad) {
			t.Fatalf("报告里有 %q：\n%s", bad, r)
		}
	}
	if code := tr.run(t, "--works", "--works-sync", "--works-form"); code != exitUsage {
		t.Fatal("--works-sync 和 --works-form 一起用没拒")
	}
}
