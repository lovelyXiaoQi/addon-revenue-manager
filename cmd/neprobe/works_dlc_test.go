package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
)

// --works --works-dlc：只读、≤ 15 个请求；按建立时间挑最近的 add-ons 10 件、前置模组 2 件，dlc_info、prerequisite_items /
// prerequisite_item_ids 的形状照写（作品 ID 打码、作品名只报长度），列表行和详情里键名带 dlc、prerequisite、master、slave、
// depend、require 的都报；汇总 dlc_type 和有前置的件数；前置模组和 add-ons 的键差别；两种候选搜索的形状。作品名、完整的作品 ID
// 不进报告。
func TestWorksDLC(t *testing.T) {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1")
	id := func(n int) string { return fmt.Sprintf("46900000000000%05d", n) }
	var rows []string
	details := map[string]string{}
	// 列表按 create_time 升序：12 件 add-ons（1–12）、3 件前置模组（21–23）、1 件地图。
	for i := 1; i <= 12; i++ {
		rows = append(rows, fmt.Sprintf(`{"item_id":"%s","item_name":"组件SECRET%d","status":"init","pri_type":2,"create_time":"2026-12-%02dT01:00:00.000000+00:00"}`,
			id(i), i, i))
		details["/items/categories/pe/"+id(i)] = `{"status":"ok","data":{"item_id":"` + id(i) + `","item_name":"组件SECRET","pri_type":2,` +
			`"price_type":"diamond","price":300,"channel":[{"channel_id":3}],"tags":[{"name":"标签","source":1}],"label_type_list":[101],` +
			`"dlc_info":{"dlc_switch":false,"dlc_type":"off","master":null,"slave_list":null},"prerequisite_items":[]}}`
	}
	details["/items/categories/pe/"+id(12)] = `{"status":"ok","data":{"item_id":"` + id(12) + `","item_name":"副包SECRET","pri_type":2,` +
		`"dlc_info":{"dlc_switch":true,"dlc_type":"slave","master":{"item_id":"` + id(99) + `","item_name":"主包名SECRET"},"slave_list":null},` +
		`"prerequisite_items":[{"item_id":"` + id(98) + `","item_name":"前置名SECRET"}],"prerequisite_item_ids":["` + id(98) + `"],` +
		`"requirement_desc":"说明SECRET"}}`
	details["/items/categories/pe/"+id(11)] = `{"status":"ok","data":{"item_id":"` + id(11) + `","item_name":"主包SECRET","pri_type":2,` +
		`"dlc_info":{"dlc_switch":true,"dlc_type":"master","master":null,"slave_list":[{"item_id":"` + id(97) + `","item_name":"副包名SECRET"}]},` +
		`"prerequisite_items":[]}}`
	for i := 21; i <= 23; i++ {
		rows = append(rows, fmt.Sprintf(`{"item_id":"%s","item_name":"前置SECRET%d","status":"online","pri_type":9,"create_time":"2026-12-%02dT02:00:00.000000+00:00","has_dlc":false}`,
			id(i), i, i-20))
		details["/items/categories/pe/"+id(i)] = `{"status":"ok","data":{"item_id":"` + id(i) + `","item_name":"前置SECRET","pri_type":9,` +
			`"price_type":"free","price":0,"price_rank":-4,"channel":[],"video_info_list":[],"tags":[],"prerequisite_switch_only":true,` +
			`"dlc_info":{"dlc_switch":false,"dlc_type":"off","master":null,"slave_list":null},"prerequisite_items":[]}}`
	}
	rows = append(rows, `{"item_id":"`+id(30)+`","item_name":"地图SECRET","status":"online","pri_type":1,"create_time":"2026-12-30T00:00:00.000000+00:00"}`)
	tr.fake.itemLists = map[string]string{"/items/categories/pe/": fmt.Sprintf(`{"status":"ok","data":{"count":%d,"item":[%s]}}`, len(rows),
		strings.Join(rows, ","))}
	var searches []string
	tr.fake.custom = func(path string, q url.Values) (string, bool) {
		if path == "/items/categories/pe/" && q.Get("item_name") != "" {
			searches = append(searches, q.Encode())
			if q.Get("pri_type") == "9" {
				return `{"status":"ok","data":{"count":2,"item":[{"item_id":"` + id(21) + `","item_name":"前置SECRET","pri_type":9,"status":"online"},` +
					`{"item_id":"` + id(22) + `","item_name":"前置SECRET2","pri_type":9,"status":"init"}]}}`, true
			}
			return `{"status":"ok","data":{"count":30,"item":[{"item_id":"` + id(11) + `","item_name":"主包SECRET","pri_type":2,"status":"online",` +
				`"mc_status":1}]}}`, true
		}
		body, ok := details[path]
		return body, ok
	}
	if code := tr.run(t, "--works", "--works-dlc"); code != exitOK {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	r := tr.worksReport(t)
	if os.Getenv("NEPROBE_DUMP") != "" {
		t.Log(r)
	}
	if len(tr.fake.paths) > 15 {
		t.Fatalf("请求 %d 个：%v", len(tr.fake.paths), tr.fake.paths)
	}
	for _, m := range tr.fake.methods {
		if m != "GET" {
			t.Fatalf("有 %s 请求", m)
		}
	}
	for _, p := range tr.fake.paths {
		if strings.HasSuffix(p, id(1)) || strings.HasSuffix(p, id(2)) || strings.HasSuffix(p, id(21)) || strings.HasSuffix(p, id(30)) ||
			strings.Contains(p, "/comp/") {
			t.Fatalf("挑错了：读了 %s", p)
		}
	}
	if len(searches) != 2 || !strings.Contains(searches[0], "pri_type=9") || !strings.Contains(searches[1], "mc_status=1") ||
		strings.Contains(searches[0]+searches[1], "start=") {
		t.Fatalf("搜索：%v", searches)
	}
	for _, want := range []string{"工具版本：neprobe " + toolVersion, "pri_type 的分布：2×12", "add-ons（pri_type 2）挑了 10 件", "按列表行的 create_time 从新到旧",
		"前置模组（pri_type 9）挑了 2 件", `dlc_type："slave"（字符串）`, `dlc_type："master"（字符串）`, "dlc_switch：true",
		"master：对象，2 个键：item_id 4690…0099（字符串）、item_name 字符串（9 字）", "slave_list：null",
		"slave_list：数组 1 个（元素：对象×1）；对象的键：item_id、item_name", "第 1 个：对象，2 个键：item_id 4690…0097（字符串）",
		"prerequisite_items：数组 1 个（元素：对象×1）；对象的键：item_id、item_name", "prerequisite_item_ids：数组 1 个（元素：字符串×1）",
		"第 1 个：4690…0098（字符串）", "详情 requirement_desc：字符串（8 字）", "列表行 has_dlc：false", "详情里没有 prerequisite_item_ids",
		"汇总（读到详情的 12 件）", `"off"（字符串）×10`, "有前置（prerequisite_items 或 prerequisite_item_ids 不是空的）的 1 件",
		"只在前置模组的样本里有的键：prerequisite_switch_only、price_rank、video_info_list", "price_rank -4", "channel 0 个",
		"前置组件的候选：GET items/categories/pe/?item_name=前置&pri_type=9（不带 start、span）", "data 的键：count（数字）、item（数组）",
		"item：数组 2 条", "pri_type 的分布：9×2", "status 的分布：", "主包的候选：GET items/categories/pe/?item_name=前置&mc_status=1",
		"count：30（数字）", "mc_status 的分布：1×1"} {
		if !strings.Contains(r, want) {
			t.Errorf("报告里没有 %q", want)
		}
	}
	for _, bad := range []string{"SECRET", id(12), id(99), id(98), id(97)} {
		if strings.Contains(r, bad) {
			t.Fatalf("报告里有 %q：\n%s", bad, r)
		}
	}
	for _, args := range [][]string{{"--works-dlc"}, {"--works", "--works-dlc", "--works-sync"}, {"--works", "--works-dlc", "--works-form"},
		{"--works", "--works-dlc", "--follow"}, {"--works=" + id(1), "--follow"}, {"--works", "--works-dlc", "--works-max", "3"},
		{"--works=" + strings.Repeat(id(1)+",", 11) + id(2), "--works-dlc"}} {
		if code := tr.run(t, args...); code != exitUsage {
			t.Errorf("%v 没拒", args)
		}
	}
}

// 0.8.5 --works --works-dlc 作品ID --follow：只读指定的作品，顺着主包、名单、online_dlc_id 再读；一共不超过 12 个请求、全是 GET；
// 每件写 dlc_info 的取值（编号打码、名字只报字数）、online_dlc_id、列表行的 status / pri_type、prerequisite_items 的个数；
// 各件的名单是否逐项一致。不带 --follow 时只读指定的。
func TestWorksDLCTargets(t *testing.T) {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1")
	id := func(n int) string { return fmt.Sprintf("46900000000000%05d", n) }
	entry := func(n int) string { return fmt.Sprintf(`{"item_id":"%s","item_name":"副包名SECRET%d"}`, id(n), n) }
	slave := func(n int, list string) string {
		return `{"status":"ok","data":{"item_id":"` + id(n) + `","item_name":"副包SECRET","online_dlc_id":"` + id(50) + `",` +
			`"dlc_info":{"dlc_switch":true,"dlc_type":"slave","master":{"item_id":"` + id(50) + `","item_name":"真主包SECRET"},"slave_list":` + list + `},` +
			`"prerequisite_items":[{"item_id":"` + id(80) + `","item_name":"前置SECRET"}]}}`
	}
	details := map[string]string{
		"/items/categories/pe/" + id(50): `{"status":"ok","data":{"item_id":"` + id(50) + `","item_name":"真主包SECRET","online_dlc_id":null,` +
			`"dlc_info":{"dlc_switch":true,"dlc_type":"master","master":null,"slave_list":[` + entry(51) + `,` + entry(52) + `,` + entry(53) + `]},"prerequisite_items":[]}}`,
		"/items/categories/pe/" + id(51): slave(51, "["+entry(51)+","+entry(52)+","+entry(53)+"]"),
		"/items/categories/pe/" + id(52): slave(52, "["+entry(52)+","+entry(51)+","+entry(53)+"]"),
		"/items/categories/pe/" + id(53): slave(53, "["+entry(51)+","+entry(52)+"]"),
	}
	var rows []string
	for _, n := range []int{50, 51, 52, 53} {
		rows = append(rows, fmt.Sprintf(`{"item_id":"%s","item_name":"作品SECRET","status":"online","pri_type":2}`, id(n)))
	}
	tr.fake.itemLists = map[string]string{"/items/categories/pe/": `{"status":"ok","data":{"count":4,"item":[` + strings.Join(rows, ",") + `]}}`}
	tr.fake.custom = func(path string, q url.Values) (string, bool) {
		body, ok := details[path]
		return body, ok
	}
	if code := tr.run(t, "--works", id(51), "--works-dlc", "--follow"); code != exitOK {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	r := tr.worksReport(t)
	if os.Getenv("NEPROBE_DUMP") != "" {
		t.Log(r)
	}
	for _, m := range tr.fake.methods {
		if m != "GET" {
			t.Fatalf("有 %s 请求", m)
		}
	}
	if len(tr.fake.paths) != 5 { // 列表 + 51 + 50 + 52 + 53
		t.Fatalf("请求：%v", tr.fake.paths)
	}
	for _, want := range []string{"1. 作品 4690…0051（指定的）", "（顺着 4690…0051 读的）", "列表行：status online、pri_type 2",
		`dlc_type："master"（字符串）`, `dlc_type："slave"（字符串）`, "master：对象，2 个键：item_id 4690…0050（字符串）、item_name 字符串（9 字）",
		"online_dlc_id：4690…0050（字符串）", "online_dlc_id：null", "prerequisite_items：1 个", "dlc_info.slave_list 的个数：3 件",
		"4690…0050 和 4690…0051：逐项一致（3 件，先后也一样）", "4690…0052 和 4690…0051：成员一样（3 件），先后不同",
		"4690…0053 和 4690…0051：不一样（2 件对 3 件）；只在前者的：无；只在后者的：4690…0053"} {
		if !strings.Contains(r, want) {
			t.Errorf("报告里没有 %q", want)
		}
	}
	for _, bad := range []string{"SECRET", id(50), id(51), id(80)} {
		if strings.Contains(r, bad) {
			t.Fatalf("报告里有 %q：\n%s", bad, r)
		}
	}
	// 不带 --follow：只读指定的那件。
	tr.fake.paths, tr.fake.methods = nil, nil
	if code := tr.run(t, "--works", id(51), "--works-dlc"); code != exitOK || len(tr.fake.paths) != 2 {
		t.Fatalf("%d %v", code, tr.fake.paths)
	}
}
