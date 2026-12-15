package main

import (
	"net/url"
	"os"
	"strings"
	"testing"
)

// --works 作品ID[,…] --works-price：只读（作品列表 + 每件详情 + 定价设置，全是 GET，不超过 10 个）；改价要看的键照写原值与 JSON
// 类型（有 / 没有、不同类型、折扣 0 段与多段），照写的值登记放行（6 位以上的数字不被换成 ***）；地址只写主机、长串截断；作品名、
// 编号照旧脱敏；末尾小结。
func TestWorksPrice(t *testing.T) {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1")
	const a, b, c = "4690000000000001111", "4690000000000002222", "4690000000000003333"
	long := strings.Repeat("活", 80)
	tr.fake.itemLists = map[string]string{"/items/categories/pe/": `{"status":"ok","data":{"count":2,"item":[` +
		`{"item_id":"` + a + `","item_name":"作品甲SECRET","status":"online","item_real_status":1,"pri_type":2,"sync_pc_flag":false,"appoint_online_time":""},` +
		`{"item_id":"` + b + `","item_name":"作品乙SECRET","status":"online","item_real_status":1,"pri_type":2,"sync_pc_flag":true}]}}`}
	details := map[string]string{
		a: `{"item_id":"` + a + `","item_name":"作品甲SECRET","price_type":"diamond","price":300,"price_rank":0,"discount":[],` +
			`"discount_activity_status":"0","is_in_promotion_application":false,"channel":[{"channel_id":3,"channel_url":"https://x19.fp.ps.netease.com/file/CH-SECRET.png"}],` +
			`"price_display":"https://x19.fp.ps.netease.com/file/PD-SECRET.png","promotion_info":{"x":1,"y":2},` +
			`"first_online_time":"2026-08-30T10:00:00+08:00","online_time":1756519200,"item_version":"0.3"}`,
		b: `{"item_id":"` + b + `","item_name":"作品乙SECRET","price_type":"diamond","price":1000,"price_rank":2,"discount":[` +
			`{"begin_at":1796800000,"end_at":1897000000,"discount":85,"vip_discount":85},` +
			`{"begin_time":"2026-01-01 00:00:00","end_time":"2026-01-07 23:59:59","discount":90}],` +
			`"discount_activity_status":1,"is_in_promotion_application":"1","other_channel_price":128000,"channel_price_rank":3,` +
			`"activity_tag":"` + long + `","item_version":"1.2"}`,
		c: `{"item_id":"` + c + `","item_name":"作品丙SECRET","price_type":"free","price":0,"price_rank":-4,"discount":null,` +
			`"other_channel_price":"0","item_version":"0.1"}`,
	}
	tr.fake.custom = func(path string, q url.Values) (string, bool) {
		if path == "/setting/common/" && q.Get("name") == "item_price_setting" {
			return `{"status":"ok","data":{"name":"item_price_setting","setting":{"new_price_rank_switch":"1",` +
				`"item_price_rank":"[{\"price\":300,\"can_use_discount\":true,\"min_discount\":70,\"min_diamond\":200},{\"price\":600},{\"price\":1000}]",` +
				`"adjust_price_tip":"改价后 7 天内不能再改","price_rank_change_cd_count":3,"price_rank_change_cd_day":7,"price_switch_x":"1",` +
				`"cd_hours":24,"other":1}}}`, true
		}
		for id, d := range details {
			if path == "/items/categories/pe/"+id {
				return `{"status":"ok","data":` + d + `}`, true
			}
		}
		return "", false
	}
	if code := tr.run(t, "--works", a+","+b+","+c, "--works-price"); code != exitOK {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	r := tr.worksReport(t)
	if os.Getenv("NEPROBE_DUMP") != "" {
		t.Log(r)
	}
	if len(tr.fake.paths) != 5 {
		t.Fatalf("请求（列表 1 + 详情 3 + 定价设置 1）：%v", tr.fake.paths)
	}
	for _, m := range tr.fake.methods {
		if m != "GET" {
			t.Fatalf("有 %s 请求", m)
		}
	}
	for _, want := range []string{
		"工具版本：neprobe " + toolVersion,
		// 列表行
		`列表行：status "online"（字符串）；item_real_status 1（数字）；pri_type 2（数字）；sync_pc_flag false（真假）；appoint_online_time 空串（字符串）`,
		`sync_pc_flag true（真假）；appoint_online_time 没有这个键`,
		"列表行：这个账号的手机版作品列表里没有它",
		// 甲：钻石、0 段折扣、字符串 "0"、真假 false、没有渠道价；地址只写主机；对象写形状
		`price_type："diamond"（字符串）`, "price：300（数字）", "price_rank：0（数字）", "discount：数组 0 段",
		`discount_activity_status："0"（字符串）`, "is_in_promotion_application：false（真假）", "other_channel_price：没有这个键",
		"名字里含 price、discount、promotion、activity、channel 的顶层键（",
		"price_display：地址（主机 x19.fp.ps.netease.com，", "promotion_info：对象，键 2 个：x、y", "channel：数组 1 项（元素：对象）",
		`first_online_time："2026-08-30T10:00:00+08:00"（北京时间 2026-08-30 10:00:00）（字符串）`, `item_version："0.3"（字符串）`,
		// 乙：两段折扣（数字与字符串的起止），数字 1、字符串 "1"，渠道价开着，长串截断
		"discount：数组 2 段", "第 1 段：键 begin_at、discount、end_at、vip_discount；", "end_at 1897000000（按秒算是北京时间", "discount 85（数字）",
		`第 2 段：键 begin_time、discount、end_time；`, `end_time "2026-01-07 23:59:59"（不带时区）（字符串）`,
		"discount_activity_status：1（数字）", `is_in_promotion_application："1"（字符串）`, "other_channel_price：128000（数字）", "channel_price_rank：3（数字）",
		"（字符串，80 字，截断了）",
		// 丙：免费、null 折扣、没有的键、字符串 "0" 的渠道价
		`price_type："free"（字符串）`, "price_rank：-4（数字）", "discount：null", "discount_activity_status：没有这个键", `other_channel_price："0"（字符串）`,
		// 定价设置
		"档位表（item_price_rank，下标就是作品的 price_rank）：3 档", "0 → 300（数字）（can_use_discount true（真假）；min_diamond 200（数字）；min_discount 70（数字））",
		"2 → 1000（数字）\n", `adjust_price_tip："改价后 7 天内不能再改"（字符串）`, "price_rank_change_cd_count：3（数字）", "price_rank_change_cd_day：7（数字）",
		"名字里含 price、cd 的别的设置项（3 个）：cd_hours、new_price_rank_switch、price_switch_x", "cd_hours：24（数字）",
		`new_price_rank_switch："1"（字符串）`,
		// 小结
		`discount_activity_status："0"（字符串） 1 件（4690…1111）、1（数字） 1 件（4690…2222）、没有这个键 1 件（4690…3333）`,
		`is_in_promotion_application：false（真假） 1 件（4690…1111）、"1"（字符串） 1 件（4690…2222）、没有这个键 1 件（4690…3333）`,
		"开了渠道价的（other_channel_price、channel_price_rank 在、而且不是空串、\"0\"、0、false、null、空数组、空对象）：4690…2222（other_channel_price 128000（数字）、channel_price_rank 3（数字））",
		"有没结束的折扣的（有一段的结束时刻晚于现在，或结束时刻认不出）：4690…2222（第 1 段到 2030-",
		"报告里一处也没有出现",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("报告里没有 %q", want)
		}
	}
	for _, bad := range []string{"SECRET", a, b, c, "***", "other：", "第 2 段到"} {
		if strings.Contains(r, bad) {
			t.Fatalf("报告里有 %q：\n%s", bad, r)
		}
	}
	// 请求上限压到 10：给了更大的 --max-requests 也一样。
	tr.stderr.Reset()
	if code := tr.run(t, "--works", a, "--works-price", "--max-requests", "50"); code != exitOK || !strings.Contains(tr.stderr.String(), "最多 10 个请求") {
		t.Fatalf("请求上限：%d %s", code, tr.stderr.String())
	}
	// 参数：要指定作品、最多 6 件、不和别的只做一节的选项一起用。
	seven := strings.TrimSuffix(strings.Repeat(a+",", 7), ",")
	for _, args := range [][]string{{"--works-price"}, {"--works", "--works-price"}, {"--works=" + seven, "--works-price"},
		{"--works", a, "--works-price", "--works-marks"}, {"--works", a, "--works-price", "--works-dlc"}, {"--works", a, "--works-price", "--file-token"}} {
		if code := tr.run(t, args...); code != exitUsage {
			t.Errorf("%v 没拒", args)
		}
	}
}
