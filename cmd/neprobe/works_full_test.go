package main

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// --works 的第一到第八节和"给二期的结论"：用照参考实现和真机报告（2026-12-09）的形状编的假数据跑一遍。从未上架的手机版
// 作品，列表行里没有 repeat_apply_review_time、update_time、online_time、first_online_time、first_accept_time、item_version，
// 详情里有 first_online_time（null）、item_version，审核通过的那件有 first_accept_time；审核反馈的 data 是一个对象。
// 作品名、模组码、意见原文、地址的路径、用户编号、凭证都带 SECRET（不能进报告）。

const (
	fullP1 = "4689910000000000001" // 手机版，online，同步到电脑版
	fullP2 = "4689910000000000002" // 手机版，online，不同步
	fullP3 = "4689910000000000003" // 手机版，reject，从未上架
	fullP4 = "4689910000000000004" // 手机版，accept，从未上架
	fullC1 = "4689910000000000011" // 电脑版，online，同步出来的（relate_item_id 指向 P1）
	fullC2 = "4689910000000000012" // 电脑版，reject，独立的
)

func fullLists() map[string]string {
	return map[string]string{
		"/items/categories/pe/": `{"status":"ok","data":{"count":4,"item":[` +
			`{"item_id":"` + fullP1 + `","item_name":"作品SECRET一","status":"online","item_real_status":1,"sync_pc_flag":true,"pri_type":2,` +
			`"apply_review_time":"2026-11-01T02:00:00.000000+00:00","repeat_apply_review_time":"2026-11-04T02:00:00.000000+00:00",` +
			`"online_time":"2026-11-02T02:00:00.000000+00:00","first_online_time":"2025-01-10T00:00:00+00:00","first_accept_time":"2025-01-09T00:00:00+00:00",` +
			`"update_time":"2026-11-01T02:00:00.000000+00:00","create_time":"2025-01-01T00:00:00+00:00","appoint_online_time":null,` +
			`"remindable":false,"can_update_pc":true,"can_synchronize_pc":true,"urgent_status":0,"queue_position":0,"normal_number":"MODCODE-SECRET-1","relate_item_id":""},` +
			`{"item_id":"` + fullP2 + `","item_name":"作品SECRET二","status":"online","item_real_status":1,"sync_pc_flag":false,` +
			`"apply_review_time":"2026-10-10T00:00:00+00:00","repeat_apply_review_time":"2026-10-13T00:00:00+00:00","online_time":"2026-10-12T00:00:00+00:00",` +
			`"first_online_time":"2026-10-12T00:00:00+00:00","update_time":"2026-10-20T00:00:00+00:00","create_time":"2026-09-01T00:00:00+00:00",` +
			`"remindable":false,"can_update_pc":false,"can_synchronize_pc":true,"urgent_status":0,"queue_position":0},` +
			`{"item_id":"` + fullP3 + `","item_name":"作品SECRET三","status":"reject","item_real_status":99,"sync_pc_flag":false,"pri_type":2,` +
			`"apply_review_time":"2026-12-08T18:12:47.203000+00:00","create_time":"2026-09-22T10:38:33.833000+00:00","queue_position":0,"urgent_status":0,` +
			`"remindable":false,"can_update_pc":false,"can_synchronize_pc":false},` +
			`{"item_id":"` + fullP4 + `","item_name":"作品SECRET四","status":"accept","item_real_status":99,"sync_pc_flag":false,` +
			`"apply_review_time":"2026-11-15T04:41:50.075000+00:00","create_time":"2026-11-15T04:40:53.665000+00:00","queue_position":0,"urgent_status":0,` +
			`"remindable":false,"can_update_pc":false,"can_synchronize_pc":false}]}}`,
		"/items/categories/comp/": `{"status":"ok","data":{"count":2,"item":[` +
			`{"item_id":"` + fullC1 + `","item_name":"作品SECRET一电脑版","status":"online","item_real_status":1,"sync_pc_flag":true,"relate_item_id":"` + fullP1 + `",` +
			`"apply_review_time":"2026-11-01T02:00:00+00:00","online_time":"2026-11-02T02:00:00+00:00","create_time":"2025-01-01T00:00:00+00:00","remindable":true},` +
			`{"item_id":"` + fullC2 + `","item_name":"作品SECRET五","status":"reject","item_real_status":8,"sync_pc_flag":false,` +
			`"apply_review_time":"2026-12-01T00:00:00+00:00","repeat_apply_review_time":"2026-11-30T00:00:00+00:00","online_time":"2026-06-01T00:00:00+00:00",` +
			`"create_time":"2026-05-01T00:00:00+00:00","remindable":true}]}}`,
	}
}

// fullToken 是假的上传凭证：Policy <签名>:<base64(JSON)>。
func fullToken(fileType string, secure bool) string {
	u := "https://fp.ps.netease.com/x19/file/new/"
	if secure {
		u = "https://pfp.ps.netease.com/x19s/file/new/"
	}
	body, _ := json.Marshal(map[string]any{"url": u + "?sig=QUERYSECRET", "expires": 1765000000, "bucket": "BUCKETSECRET-" + fileType,
		"uid": "UIDSECRET-" + fileType, "fsizeLimit": []int{0, 10485760}, "mimeLimit": []string{"image/*", "video/mp4"}, "uploadLimit": 1,
		"method": "POST", "https": true, "rmMeta": false})
	return "Policy SIGSECRET" + fileType + "0123456789:" + base64.StdEncoding.EncodeToString(body)
}

func fullReplies() map[string]string {
	longBody := strings.Repeat("这是一段很长的资源包说明，用来看超过八十个字的字符串会不会被换成长度。", 3)
	return map[string]string{
		"/items/categories/pe/" + fullP1: `{"status":"ok","data":{"item_id":"` + fullP1 + `","item_name":"作品SECRET一","status":"online","item_real_status":1,` +
			`"item_version":"1.2","normal_number":"MODCODE-SECRET-1","category":"pe","author_info":"<p>作者SECRET</p>",` +
			`"apply_review_time":"2026-11-01T02:00:00.000000+00:00","update_time":"2026-11-03T00:00:00.000000+00:00","first_online_time":"2025-01-10T00:00:00+00:00",` +
			`"res":[{"res_id":1,"res_name":"包SECRET.zip","res_url":"res_url","cdn_url":"https://x19.gph.netease.com/SECRETPATH/a.zip",` +
			`"cdn_info":{"res_md5":"md5SECRET0001","res_size":1024,"res_time":"2026-11-01 10:00:00"},"mc_version":"1.20"}],` +
			`"channel":[{"channel_id":1,"channel_url":"https://x19.fp.ps.netease.com/file/SECRETIMG1","version":3}],"video_info_list":[],` +
			`"tag":[{"name":"标签SECRET"}],"label_type_list":[1,3],"mod_version":"2.9","price_type":"diamond","price":60,"price_rank":2,` +
			`"pri_type":2,"sub_type":1,"mod_second_type":0,"charge_type":"worlds","sync_pc_flag":true,"intercept_fields":[],"change_log":[],` +
			`"ori_weak_offline":false,"weak_offline":false}}`,
		"/items/categories/pe/" + fullP3: `{"status":"ok","data":{"item_id":"` + fullP3 + `","item_name":"作品SECRET三","status":"reject","item_real_status":99,` +
			`"apply_review_time":"2026-12-08T18:12:47.203000+00:00","create_time":"2026-09-22T10:38:33.833000+00:00","queue_position":0,"urgent_status":0,` +
			`"first_online_time":null,"item_version":"0.3","change_log":[],` +
			`"res":[{"res_id":7,"res_name":"包SECRET三.mcaddon","res_url":"res_url","cdn_url":"https://x19.gph.netease.com/SECRETPATH/b.mcaddon",` +
			`"cdn_info":{"res_md5":"md5SECRET0003abcd","res_size":2048,"res_time":"2026-12-01 10:00:00"},"mc_version":"1.20","add_version":"1.0.3"}],` +
			`"channel":[{"channel_id":3,"channel_url":"https://x19.fp.ps.netease.com/file/SECRETIMG3?x=SECRETQ","version":2},` +
			`{"channel_id":1001,"channel_url":{"url":"https://x19.fp.ps.netease.com/file/SECRETIMG4","body":"BODYSECRET"},"version":1}],` +
			`"video_info_list":[{"cover":"https://x19.fp.ps.netease.com/file/SECRETCOVER","size":5242880,"url":"https://x19.vod.netease.com/SECRETVIDEO.mp4"}],` +
			`"tag":[],"label_type_list":[101,203],"tags":[{"name":"标签SECRET甲","source":0},{"name":"乙SECRET","source":1}],` +
			`"mod_version":"2.9","price_type":"free","price":0,"price_rank":0,"other_channel_price":0,"channel_price_rank":0,` +
			`"pri_type":2,"sub_type":6,"mod_second_type":201,"charge_type":"add on","sync_pc_flag":false,"is_sync":false,"is_original":true,` +
			`"force_encrypt":true,"searchable":true,"version_compatible_enable":false,"item_update_push":true,"pure":false,"online_platform":"all",` +
			`"discount":[{"discount":0.8,"begin_time":"2026-12-01 00:00:00","end_time":"2026-12-07 00:00:00","enable":true}],` +
			`"dlc_info":{"dlc_ids":[46000001],"is_dlc":false},"prerequisite_item_ids":["4600000000000000099"],` +
			`"prerequisite_items":[{"item_id":"4600000000000000099","item_name":"前置SECRET"}],` +
			`"brief":"简介SECRET","update_summary":"更新SECRET","current_change_log":"日志SECRET","charge_desc":"",` +
			`"info":"<p>介绍SECRET</p><p><img src=\"https://x19.fp.ps.netease.com/file/SECRETINFO1\"><img src=\"https://x19.fp.ps.netease.com/file/SECRETINFO2\"></p><br>",` +
			`"corp_proof_image":"https://x19.fp.ps.netease.com/file/SECRETPROOF","banner_pic":"","pre_review_video":null,` +
			`"sync_item_info":{"is_sync":false,"pc_item_id":"4600000000000000098"},` +
			`"intercept_fields":[],"ori_weak_offline":false,"weak_offline":false,"normal_number":"MODCODE-SECRET-3"}}`,
		"/items/categories/pe/" + fullP4: `{"status":"ok","data":{"item_id":"` + fullP4 + `","status":"accept","item_real_status":99,` +
			`"apply_review_time":"2026-11-15T04:41:50.075000+00:00","create_time":"2026-11-15T04:40:53.665000+00:00","first_online_time":null,` +
			`"first_accept_time":"2026-12-04T10:20:05.416000+00:00","item_version":"0.1","change_log":[],"mod_version":"2.9","price_type":"free"}}`,
		"/items/categories/comp/" + fullC1: `{"status":"ok","data":{"item_id":"` + fullC1 + `","item_name":"作品SECRET一电脑版","status":"online",` +
			`"mc_version":["1.20.1"],"available_scope":"client","tag":[12,15],"charge_type":"mods","relate_item_id":"` + fullP1 + `","sync_pc_flag":true,` +
			`"res":[{"res_url":"res_url","cdn_url":"https://x19.gph.netease.com/SECRET2.jar","mc_version":["1.20.1"],"java_version":"17"}],` +
			`"price_type":"diamond","price":60,"pri_type":3,"apply_review_time":"2026-11-01T02:00:00+00:00"}}`,
		"/items/categories/comp/" + fullC2: `{"status":"ok","data":{"item_id":"` + fullC2 + `","status":"reject","mc_version":["1.21"],"pri_type":10,` +
			`"available_scope":"client","change_log":[{"create_time":"2026-06-01 10:00:00","content":"日志SECRET"}]}}`,
		"/items/categories/comp/" + fullC2 + "/feedback": `{"status":"ok","data":{"feedback":"意见SECRET电脑","op_time":"2026-12-01T00:00:10+00:00","pack_error_code":0,"rich_feedback":""}}`,
		"/items/categories/pe/" + fullP3 + "/feedback":   `{"status":"ok","data":{"feedback":"意见SECRET三","op_time":"2026-12-08T18:12:56.827000+00:00","pack_error_code":41,"rich_feedback":""}}`,
		"/items/categories/pe/" + fullP4 + "/feedback":   `{"status":"ok","data":{"feedback":"","op_time":"2026-12-04T10:20:05.416000+00:00","rich_feedback":""}}`,
		"/items/mc_consts": `{"status":"ok","data":{` +
			`"pri_type":{"pe":[{"id":2,"title":"模组"},{"id":9,"title":"前置"}],"pc":[{"id":3,"title":"模组"}]},` +
			`"sub_type":{"pe":{"2":[{"id":1,"title":"玩法","fp_type":"zip_package","file_type":"zip","body_type":"` + longBody + `"}],"9":[{"id":5,"title":"皮肤","fp_type":"png","file_type":"png"}]},` +
			`"pc":{"3":[{"id":1,"title":"模组","fp_type":"jar","file_type":"jar"}]}},` +
			`"channel":{"pe":[{"id":1,"title":"封面","width":1280,"height":720,"version":1,"required":true,"vip_only":false},` +
			`{"id":2,"title":"轮播","width":1920,"height":1080,"version":1,"required":false,"vip_only":true}],` +
			`"comp":[{"id":1,"title":"封面","width":1280,"height":720,"version":2,"required":true,"vip_only":false}]},` +
			`"price_type":[{"id":"diamond","title":"钻石","min":10,"max":1000,"step":10}],"item_tag_limit":5,"mc_version":["1.20.1","1.21"],` +
			`"mod_version":["2.9"],"available_scope":["client","server"],"charge_type":["worlds","mods"],"tag":{"pe":[],"comp":[{"id":12,"name":"科技"}]},` +
			`"label_type":[{"id":1,"name":"生存"}],"mod_second_type":[{"id":0,"title":"无"}],"special_channel":{"pe":[{"id":9}]},"other_key":{"x":1}}}`,
		"/setting/common/?name=item_price_setting": `{"status":"ok","data":{"new_price_rank_switch":1,"item_price_rank":[0,10,30,60,90,150,300],` +
			`"tips":"价格只能在相邻档位之间调整"}}`,
		"/setting/common/?name=async_wait_queue_setting": `{"status":"ok","data":{"queue_too_long_notify":"当前排队 {{queue_length}} 个，确定继续提交吗？"}}`,
		"/users/me": `{"status":"ok","data":{"user_id":"` + testUserID + `","nickname":"昵称SECRET","card_no":"CARD-SECRET-1","prerequisite_switch":true,` +
			`"use_price_rank":true,"can_office_channel":false,"can_set_conflict_notify":true,"remain_urgent_count":3,"ea_item_cd_days":3}}`,
		"/item-tag/": `{"status":"ok","data":{"count":2,"tag_list":[{"id":1,"name":"标签甲"},{"id":2,"name":"标签乙"}]}}`,
	}
}

func newWorksFullRun(t *testing.T) *testRun {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1; S_INFO=INFO-SECRET-1")
	tr.fake.itemLists = fullLists()
	replies := fullReplies()
	tr.fake.custom = func(path string, q url.Values) (string, bool) {
		switch path {
		case "/setting/common/":
			body, ok := replies[path+"?name="+q.Get("name")]
			return body, ok
		case "/filepicker/file_token":
			ft := q.Get("file_type")
			if ft == "jar" {
				return `{"status":"error","msg":"不支持SECRET"}`, true
			}
			body, _ := json.Marshal(map[string]any{"status": "ok", "data": map[string]string{"token": fullToken(ft, q.Get("secure") == "true")}})
			return string(body), true
		}
		body, ok := replies[path]
		return body, ok
	}
	return tr
}

// wantFullClean：报告里没有原文，请求全是 GET。
func (tr *testRun) wantFullClean(t *testing.T, text string) {
	t.Helper()
	for _, bad := range []string{"SECRET", fullP1, fullP2, fullP3, fullP4, fullC1, fullC2, testUserID, "eyJ"} {
		if strings.Contains(text, bad) {
			t.Errorf("报告里不该有 %q", bad)
		}
	}
	if !strings.Contains(text, "报告里一处也没有出现。") {
		t.Errorf("脱敏复查应该什么都没找到")
	}
	for i, m := range tr.fake.methods {
		if m != "GET" {
			t.Errorf("只发 GET：%s %s", m, tr.fake.paths[i])
		}
	}
}

func TestWorksFullReport(t *testing.T) {
	tr := newWorksFullRun(t)
	if code := tr.run(t, "--works"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.worksReport(t)
	for _, want := range []string{
		"这次查了：两个段的作品列表；最多 12 件作品的详情；",
		// 第一节
		"一、作品列表里的字段（R9、R2、R3；用上面两个列表，不多发请求）\n  手机版（4 件）：\n    status × item_real_status × sync_pc_flag：\n" +
			"      accept × 99 × false：1 件\n      online × 1 × false：1 件\n      online × 1 × true：1 件\n      reject × 99 × false：1 件\n",
		"      repeat_apply_review_time：有 2 件（字符串×2）；写法 ####-##-##T##:##:##+##:##×1、####-##-##T##:##:##.######+##:##×1；按 status：online 2/2、accept 0/1、reject 0/1",
		"      appoint_online_time：有 1 件（null×1）；按 status：online 1/2、accept 0/1、reject 0/1",
		"      remindable：有 4 件（真假×4）；取值 false×4；按 status：online 2/2、accept 1/1、reject 1/1",
		"      first_accept_time：有 1 件（字符串×1）；写法 ####-##-##T##:##:##+##:##×1；",
		"    冷却线索（repeat_apply_review_time 减各个时间，以小时计）：有这个字段的 2 件，其中认得出时间的 2 件。\n" +
			"      减 online_time（2 件两个都有）：24.0 小时×1、48.0 小时×1；最小 24.0、最大 48.0 小时\n" +
			"      减 apply_review_time（2 件两个都有）：72.0 小时×2；最小 72.0、最大 72.0 小时\n",
		"      和现在（北京时间 2026-12-08 15:30:00）比：晚于现在的 0 件，不晚于现在的 2 件。\n      按 status：online 2 件（晚于现在的 0）\n" +
			"      结论：2 件里 2 件都是 apply_review_time 加 72.0 小时。\n",
		"    first_online_time 和 online_time：两个都认得出 2 件（相同 1、first 更早 1、first 更晚 0）；只有 online_time 认得出 0 件；只有 first_online_time 认得出 0 件；两个都没有（缺、null 或认不出）2 件。",
		"      减 apply_review_time（1 件两个都有）：-24.0 小时×1；最小 -24.0、最大 -24.0 小时",
		"      结论：看不出规律（分布见上）。",
		// 第二节
		"  样本：每段每种 status 各 1 件，加从未上架的、同步出来的电脑版、独立的电脑版各 1 件，一共 5 件（最多 12 件，--works-max 可调）。",
		"    1. 作品 4689…0001（列表里 status online、item_real_status 1、sync_pc_flag true；挑它：status online 的第一件）",
		"    2. 作品 4689…0003（列表里 status reject、item_real_status 99、sync_pc_flag false；挑它：status reject 的第一件、从未上架）",
		"    1. 作品 4689…0011（列表里 status online、item_real_status 1、sync_pc_flag true；挑它：status online 的第一件、同步出来的电脑版）",
		"    2. 作品 4689…0012（列表里 status reject、item_real_status 8、sync_pc_flag false；挑它：status reject 的第一件、独立的电脑版）",
		"      res：数组 1 个；元素的键：cdn_info、cdn_url、mc_version、res_id、res_name、res_url；res_url 是占位串 \"res_url\" 的 1 个、别的 0 个；cdn_url 的主机：x19.gph.netease.com×1",
		"      channel：数组 1 个；元素的键：channel_id、channel_url、version；channel_url 的主机：x19.fp.ps.netease.com×1",
		"      video_info_list：数组 0 个",
		"      tag：数组（1 个，对象）；元素的键：name",
		"      label_type_list：数组（2 个，数字）：[1, 3]",
		"      price_type：\"diamond\"",
		"      没有这个字段的：tags、mc_version、relate_item_id\n      和列表里同名的字段（10 个）",
		"      relate_item_id：有（字符串）",
		"      tag：数组（2 个，数字）：[12, 15]",
		"      mc_version：数组（1 个，字符串）：[\"1.20.1\"]",
		"      change_log：数组 1 条；元素的键：content、create_time",
		"      时间字段的写法（数字换成 #）：apply_review_time ####-##-##T##:##:##.######+##:##、first_online_time ####-##-##T##:##:##+##:##、update_time ####-##-##T##:##:##.######+##:##",
		"      和列表里同名的字段（10 个）不一样的：update_time",
		"      can_update_pc：有 4 件（真假×4）；取值 false×3、true×1；按 status：online 2/2、accept 1/1、reject 1/1",
		// 第三节
		"  不带尾斜杠：成功；带尾斜杠：没成功（网易返回错误（HTTP 404））。",
		`  price_type：[{"id":"diamond","max":1000,"min":10,"step":10,"title":"钻石"}]`,
		`"body_type":"` + strings.Repeat("这是一段很长的资源包说明，用来看超过八十个字的字符串会不会被换成长度。", 3) + `"`,
		"  出现过的全部 fp_type：jar、png、zip_package",
		"  别的顶层键（只写键名和类型）：other_key（对象）",
		// 第四节
		"  item_price_setting：对象，键 3 个：item_price_rank（数组）、new_price_rank_switch（数字）、tips（字符串）\n    item_price_rank：[0,10,30,60,90,150,300]\n" +
			"    new_price_rank_switch：1\n    tips：\"价格只能在相邻档位之间调整\"\n",
		`    queue_too_long_notify："当前排队 {{queue_length}} 个，确定继续提交吗？"`,
		// 第五节
		"  prerequisite_switch：真假 true\n  use_price_rank：真假 true\n  can_office_channel：真假 false\n  can_set_conflict_notify：真假 true\n" +
			"  remain_urgent_count：数字 3\n  exempt_review_weak_offline_remain：没有这个字段\n" +
			"  别的键（只写键名和类型，4 个）：card_no（字符串）、ea_item_cd_days（数字）、nickname（字符串）、user_id（字符串）",
		// 第六节
		"  data 是对象，键：count（数字）、tag_list（数组）\n  tag_list：2 条，元素是对象；元素的键：id（数字）、name（字符串）\n" +
			`    tag_list：[{"id":1,"name":"标签甲"},{"id":2,"name":"标签乙"}]`,
		// 第二节手机版样本的表单字段（驳回的那件 P3）
		"      表单字段（给资料表单用；枚举、数字、真假、公开配置里的编号照写，自由文本只写类型和长度，地址只写主机）：\n" +
			"        pri_type：2\n        sub_type：6\n        mod_second_type：201\n        mod_version：\"2.9\"\n        label_type_list：[101,203]\n",
		"        charge_type：\"add on\"\n",
		"        online_platform：\"all\"\n",
		"        discount：数组 1 个；第 1 个：begin_time（字符串，19 字）、discount 0.8、enable true、end_time（字符串，19 字）\n" +
			"        dlc_info：对象，键：dlc_ids（数组）、is_dlc（真假）\n" +
			"        prerequisite_item_ids：1 条，元素是字符串\n" +
			"        prerequisite_items：1 条，元素是对象；元素的键：item_id（字符串）、item_name（字符串）\n" +
			"        item_name：字符串（9 字）\n        brief：字符串（8 字）\n",
		"        charge_desc：字符串（0 字）\n        banner_pic：字符串（0 字）\n        pre_review_video：null\n" +
			"        info：字符串（",
		"）；<img 2 个；src 的主机：x19.fp.ps.netease.com×2；标签：img×2、p×2、br×1\n" +
			"        tags：数组 2 条；每项的键：name、source；source：0×1、1×1；name 的长度：9、7\n",
		"        corp_proof_image：字符串（",
		"），主机 x19.fp.ps.netease.com\n        sync_item_info：对象，键：is_sync（真假）、pc_item_id（字符串）\n" +
			"        channel：2 个\n          第 1 个：channel_id 3、channel_url 字符串（主机 x19.fp.ps.netease.com）、version 2\n" +
			"          第 2 个：channel_id 1001、channel_url 对象（键：body、url；主机 x19.fp.ps.netease.com）、version 1\n" +
			"        video_info_list：1 个\n          第 1 个：cover 字符串（主机 x19.fp.ps.netease.com）、size 5242880、url 字符串（主机 x19.vod.netease.com）\n" +
			"        res：1 个\n          第 1 个：add_version \"1.0.3\"、cdn_info {res_md5（17 字）、res_size 2048、res_time（字符串）}、" +
			"cdn_url 字符串（主机 x19.gph.netease.com）、mc_version \"1.20\"、res_id（数字）、res_name 扩展名 .mcaddon、res_url 占位串 \"res_url\"\n" +
			"        没有这个字段的：mc_version、available_scope、requirement\n",
		// 第七节
		"  被驳回的电脑版作品 1 件，取第 1 件（作品 4689…0012）的反馈：data 是一个对象，1 条。\n" +
			"    第 1 条：feedback（字符串，10 字）、op_time（字符串，25 字）、pack_error_code（数字）、rich_feedback（字符串，0 字）",
		// 第八、九节
		"八、上传凭证（R7；GET filepicker/file_token；加了 --file-token 才做）\n  没加 --file-token，这一节没做（一个凭证都没要）。",
		"九、前置、DLC 的搜索接口（R11）：这次不做。",
		// 第十节
		"  没指定作品：挑列表里 reject、reviewing、preparing、accept 的（按这个先后，同一种手机版在前），最多 6 件；符合的一共 3 件，这次查 3 件。",
		"      第 1 条：op_time \"2026-12-08T18:12:56.827000+00:00\"（北京时间 2026-12-09 02:12:56）；pack_error_code 41；feedback 9 字；rich_feedback 0 字",
		// 结论
		"  1. 冷却字段：未定（repeat_apply_review_time 和各个时间的差，电脑版看不出规律，分布见第一节；手机版 2 件里 2 件都是 apply_review_time 加 72.0 小时）。",
		"  2. 详情两个段的差别：只在手机版样本里出现的键 ",
		"  3. 资源包的 fp_type：sub_type.pc 里 jar；sub_type.pe 里 png、zip_package。",
		"  4. 图位清单：comp 1 个（必填 1 个）：1 封面 1280×720 必填。pe 2 个（必填 1 个）：1 封面 1280×720 必填；2 轮播 1920×1080 仅 VIP。",
		"  5. 定价是不是档位制：是档位制（new_price_rank_switch=1；item_price_rank=[0,10,30,60,90,150,300]；users/me.use_price_rank=true）。",
		"  6. 上传凭证：未定（这次没加 --file-token，没要凭证）。",
		"请求：一共 16 个，全是 GET（相邻两个至少隔 1 秒）。",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺：\n%s", want)
		}
	}
	if i := strings.Index(text, "只在手机版样本里出现的键"); i < 0 || !strings.Contains(text[i:], "mod_version") || !strings.Contains(text[i:], "available_scope") {
		t.Errorf("两个段的差别应该提到 mod_version、available_scope")
	}
	for _, p := range tr.fake.paths {
		if strings.Contains(p, "file_token") {
			t.Errorf("没加 --file-token 不该要凭证：%v", tr.fake.paths)
		}
	}
	if n := len(tr.fake.paths); n != 16 {
		t.Errorf("请求数 %d：%v", n, tr.fake.paths)
	}
	tr.wantFullClean(t, text)
	if t.Failed() {
		t.Log(text)
	}
}

func TestWorksFileToken(t *testing.T) {
	tr := newWorksFullRun(t)
	if code := tr.run(t, "--works", "--file-token"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.worksReport(t)
	expires := time.Unix(1765000000, 0).In(bjtime.Zone).Format("2006-01-02 15:04:05")
	for _, want := range []string{
		"加了 --file-token，要了上传凭证（不传文件、不改作品）",
		"  这一步让网易签发上传凭证，不传文件、不改任何作品。file_type 取 image、video、zip_package、jar、png（后面几个来自第三节的 fp_type），secure 各取 true、false；凭证全文和签名不写。",
		"  file_type=image、secure=true：data 是对象，键：token（字符串）；以 \"Policy \" 开头；冒号前的签名 24 个字符；" +
			"冒号后那段 base64（标准写法）解得开、是 JSON，键：bucket（字符串）、expires（数字）、fsizeLimit（数组）、https（真假）、method（字符串）、" +
			"mimeLimit（数组）、rmMeta（真假）、uid（字符串）、uploadLimit（数字）、url（字符串）；url 的主机 pfp.ps.netease.com、路径 /x19s/file/new/；" +
			"像时间或有效期的键：expires 1765000000（按秒算是北京时间 " + expires + "）；" +
			`限制：fsizeLimit [0,10485760]、mimeLimit ["image/*","video/mp4"]、uploadLimit 1、method "POST"、https true、rmMeta false。`,
		"  file_type=video、secure=false：",
		"url 的主机 fp.ps.netease.com、路径 /x19/file/new/",
		"  file_type=jar、secure=true：没拿到（网易返回错误（HTTP 200，status=error））。",
		"  6. 上传凭证：要了 10 次，拿到 8 个，以 Policy 开头的 8 个；url 的主机：secure=true 时 pfp.ps.netease.com，secure=false 时 fp.ps.netease.com。",
		"请求：一共 26 个",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺：\n%s", want)
		}
	}
	for _, bad := range []string{"SIGSECRET", "BUCKETSECRET", "UIDSECRET", "QUERYSECRET", fullToken("image", true)} {
		if strings.Contains(text, bad) {
			t.Errorf("报告里不该有 %q", bad)
		}
	}
	tr.wantFullClean(t, text)
	if t.Failed() {
		t.Log(text)
	}
}

// 请求数到上限：后面的请求一个不发，报告里写明。
func TestWorksFullBudget(t *testing.T) {
	tr := newWorksFullRun(t)
	if code := tr.run(t, "--works", "--max-requests", "6"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.worksReport(t)
	for _, want := range []string{
		"详情没拿到：请求数到了上限（6 个，可以用 --max-requests 放大）。",
		"请求数到了上限（6 个），到上限之后的请求都没发",
		"请求：一共 6 个",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺：%s\n%s", want, text)
		}
	}
	if n := len(tr.fake.paths); n != 6 {
		t.Errorf("请求数 %d", n)
	}
	tr.wantFullClean(t, text)
}

// 冷却线索的三种情况：全是同一个差（写结论）、混杂（看不出规律）、没有这个字段。
func TestWorksCooldownCases(t *testing.T) {
	tr := newTestRun(t)
	r := &worksRun{a: tr.app, red: newRedactor()}
	rows := func(s ...string) []map[string]json.RawMessage {
		var out []map[string]json.RawMessage
		for _, x := range s {
			var row map[string]json.RawMessage
			if err := json.Unmarshal([]byte(x), &row); err != nil {
				t.Fatal(err)
			}
			out = append(out, row)
		}
		return out
	}
	run := func(rs []map[string]json.RawMessage) (string, *coolFinding) {
		w := &textWriter{}
		f := r.cooldown(w, rs)
		return w.String(), f
	}
	// 全是 online_time 加 72 小时（一件的写法是秒数，一件不带时区），另有一件晚于现在。
	text, f := run(rows(
		`{"status":"online","online_time":"2026-11-01T00:00:00+00:00","repeat_apply_review_time":"2026-11-04T00:00:00+00:00","create_time":"2026-01-01 08:00:00"}`,
		`{"status":"online","online_time":1764000000,"repeat_apply_review_time":1764259200,"create_time":"2026-02-01 08:00:00"}`,
		`{"status":"reject","online_time":"2026-12-07 08:00:00","repeat_apply_review_time":"2026-12-10T00:00:00Z"}`,
	))
	if !strings.Contains(text, "减 online_time（3 件两个都有）：72.0 小时×3；最小 72.0、最大 72.0 小时") ||
		!strings.Contains(text, "晚于现在的 1 件，不晚于现在的 2 件") || !strings.Contains(text, "按 status：online 2 件（晚于现在的 0）、reject 1 件（晚于现在的 1）") ||
		!strings.Contains(text, "结论：3 件里 3 件都是 online_time 加 72.0 小时。") || len(f.rules) != 1 || f.have != 3 {
		t.Errorf("全是 +72：\n%s", text)
	}
	// 混杂：有的比 apply_review_time 早（旧报告里见过），有的晚；认不出的不算。
	text, f = run(rows(
		`{"status":"online","apply_review_time":"2026-11-05T00:00:00+00:00","repeat_apply_review_time":"2026-11-04T00:00:00+00:00"}`,
		`{"status":"online","apply_review_time":"2026-11-01T00:00:00+00:00","repeat_apply_review_time":"2026-11-04T00:00:00+00:00"}`,
		`{"status":"online","apply_review_time":"2026-11-01T00:00:00+00:00","repeat_apply_review_time":"不是时间"}`,
		`{"status":"online","repeat_apply_review_time":null}`,
	))
	if !strings.Contains(text, "有这个字段的 4 件，其中认得出时间的 2 件") ||
		!strings.Contains(text, "减 apply_review_time（2 件两个都有）：-24.0 小时×1、72.0 小时×1；最小 -24.0、最大 72.0 小时") ||
		!strings.Contains(text, "减 online_time：没有一件两个都有。") || !strings.Contains(text, "结论：看不出规律（分布见上）。") || len(f.rules) != 0 {
		t.Errorf("混杂：\n%s", text)
	}
	// 没有这个字段。
	text, f = run(rows(`{"status":"online","online_time":"2026-11-01T00:00:00+00:00"}`))
	if strings.TrimSpace(text) != "冷却线索：这一段没有作品有 repeat_apply_review_time。" || f.have != 0 {
		t.Errorf("没有这个字段：\n%s", text)
	}
}

func TestWorksFullFlags(t *testing.T) {
	for _, args := range [][]string{
		{"--works", "--works-only", "--file-token"},
		{"--works", "--works-only", "--works-max", "3"},
		{"--file-token"},
		{"--works-max", "3"},
		{"--works", "--works-max", "21"},
		{"--works", "--works-max", "0"},
		{"--file-token-only"},
		{"--works", "--works-only", "--file-token-only"},
		{"--works", "--file-token-only", "--works-max", "3"},
		{"--works", fullP1, "--file-token-only"},
	} {
		tr := newWorksFullRun(t)
		if code := tr.run(t, args...); code != exitUsage {
			t.Errorf("%v：退出码 %d", args, code)
		}
		if len(tr.fake.paths) != 0 {
			t.Errorf("%v：参数不对不该发请求", args)
		}
	}
	// --works-max 限制第二节的样本数；指定作品时第二节、第十节都只查指定的。
	tr := newWorksFullRun(t)
	if code := tr.run(t, "--works", fullP3, "--works-max", "1"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.worksReport(t)
	if !strings.Contains(text, "样本：指定的作品在两个段列表里的 1 行（最多 1 件，--works-max 可调）。") ||
		!strings.Contains(text, "  查的是指定的 1 件作品（两个段的列表里作品 ID 是它的都查）。") {
		t.Errorf("%s", text)
	}
	tr.wantFullClean(t, text)
}

// --file-token-only：只读一次表单配置（带尾斜杠）取 fp_type，再要凭证；不读作品列表、详情、设置。限制的值照写，凭证、签名、
// uid、url 的查询串不写。
func TestWorksFileTokenOnly(t *testing.T) {
	tr := newWorksFullRun(t)
	replies := fullReplies()
	replies["/items/mc_consts/"] = replies["/items/mc_consts"]
	delete(replies, "/items/mc_consts")
	tr.fake.custom = func(path string, q url.Values) (string, bool) {
		if path == "/filepicker/file_token" {
			body, _ := json.Marshal(map[string]any{"status": "ok", "data": map[string]string{"token": fullToken(q.Get("file_type"), q.Get("secure") == "true")}})
			return string(body), true
		}
		body, ok := replies[path]
		return body, ok
	}
	if code := tr.run(t, "--works", "--file-token-only"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.worksReport(t)
	for _, want := range []string{
		"这次只做第八节（--file-token-only）",
		"表单配置里出现过的 fp_type：jar、png、zip_package。",
		"file_type 取 image、video、zip_package、jar、png",
		`限制：fsizeLimit [0,10485760]、mimeLimit ["image/*","video/mp4"]、uploadLimit 1、method "POST"、https true、rmMeta false。`,
		"请求：一共 11 个",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺：%s\n%s", want, text)
		}
	}
	for _, p := range tr.fake.paths {
		if p != "/items/mc_consts/" && p != "/filepicker/file_token" {
			t.Errorf("只该读表单配置、要凭证：%v", tr.fake.paths)
			break
		}
	}
	for _, bad := range []string{"SIGSECRET", "BUCKETSECRET", "UIDSECRET", "QUERYSECRET", "一、作品列表", "十、审核轮次"} {
		if strings.Contains(text, bad) {
			t.Errorf("报告里不该有 %q", bad)
		}
	}
	tr.wantFullClean(t, text)
}

// --works-form：只读两个列表、带尾斜杠的表单配置、两项设置、默认标签、手机版 add-ons 作品的详情（在架的、驳回的各一件，
// 待提交的没有）。设置照真机的形状（在 setting 里，item_price_rank 是一段 JSON 字符串）：原文完整写，再解开写一遍。
func TestWorksForm(t *testing.T) {
	tr := newWorksFullRun(t)
	replies := fullReplies()
	replies["/items/mc_consts/"] = replies["/items/mc_consts"]
	delete(replies, "/items/mc_consts")
	ranks := `[{\"rank\":1,\"price\":10},{\"rank\":2,\"price\":30},{\"rank\":3,\"price\":60},{\"rank\":4,\"price\":90},{\"rank\":5,\"price\":150}]`
	replies["/setting/common/?name=item_price_setting"] = `{"status":"ok","data":{"name":"item_price_setting","setting":{"new_price_rank_switch":"1",` +
		`"item_price_rank":"` + ranks + `","adjust_price_tip":"<p>` + strings.Repeat("快速改价只能改到相邻的价格档位。", 8) + `</p>"}}}`
	replies["/setting/common/?name=async_wait_queue_setting"] = `{"status":"ok","data":{"name":"async_wait_queue_setting","setting":{"wait_queue_switch":"1"}}}`
	tr.fake.custom = func(path string, q url.Values) (string, bool) {
		if path == "/setting/common/" {
			path += "?name=" + q.Get("name")
		}
		body, ok := replies[path]
		return body, ok
	}
	if code := tr.run(t, "--works", "--works-form"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.worksReport(t)
	for _, want := range []string{
		"这次只做资料表单要的几样（--works-form）",
		"二、作品详情（--works-form：手机版 add-ons 作品，pri_type 2）\n  样本：在架的、驳回的、待提交的各取先出现的一件，一共 2 件。",
		"挑它：pri_type 2、status online 的第一件",
		"挑它：pri_type 2、status reject 的第一件",
		"        tags：数组 2 条；每项的键：name、source；source：0×1、1×1；name 的长度：9、7",
		"  带尾斜杠：成功。",
		`"body_type":"` + strings.Repeat("这是一段很长的资源包说明，用来看超过八十个字的字符串会不会被换成长度。", 3) + `"`,
		`      item_price_rank："` + strings.ReplaceAll(ranks, `\"`, `\"`) + `"`,
		"item_price_rank（这段字符串是 JSON，解开）：",
		`{"price":150,"rank":5}`,
		strings.Repeat("快速改价只能改到相邻的价格档位。", 8),
		`    tag_list：[{"id":1,"name":"标签甲"},{"id":2,"name":"标签乙"}]`,
		"请求：一共 8 个",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺：%s", want)
		}
	}
	for _, bad := range []string{"一、作品列表里的字段", "五、账号的权限字段", "十、审核轮次", "给二期的结论"} {
		if strings.Contains(text, bad) {
			t.Errorf("--works-form 不该有 %q", bad)
		}
	}
	want := map[string]bool{"/items/categories/pe/": true, "/items/categories/comp/": true, "/items/mc_consts/": true, "/setting/common/": true,
		"/item-tag/": true, "/items/categories/pe/" + fullP1: true, "/items/categories/pe/" + fullP3: true}
	for _, p := range tr.fake.paths {
		if !want[p] {
			t.Errorf("不该请求 %s", p)
		}
	}
	tr.wantFullClean(t, text)
	if t.Failed() {
		t.Log(text)
	}

	// 定价的结论认真机的形状：设置在 setting 里，档位是一段 JSON 字符串。
	r := &worksRun{settings: map[string]json.RawMessage{"item_price_setting": json.RawMessage(replies["/setting/common/?name=item_price_setting"][len(`{"status":"ok","data":`) : len(replies["/setting/common/?name=item_price_setting"])-1])},
		me: map[string]json.RawMessage{"use_price_rank": json.RawMessage("true")}, red: newRedactor()}
	if got := r.priceConclusion(); !strings.HasPrefix(got, `是档位制（new_price_rank_switch="1"；`) {
		t.Errorf("定价结论：%s", got)
	}
}
