package netease

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// loggedIn 返回一个登录过的会话：NTES_SESS 属于 .163.com，设备 Cookie 只属于 dl.reg.163.com。
func loggedIn(t *testing.T) *Session {
	t.Helper()
	s := &Session{}
	s.store(mustURL(t, ursLoginL), setCookies(sessCookie, deviceCookie), testNow)
	s.ResetChanged()
	return s
}

func asAPIError(t *testing.T, err error) *APIError {
	t.Helper()
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("应返回 *APIError，得到 %T：%v", err, err)
	}
	return ae
}

func TestUserInfo(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/users/me", reply(`{"status":"ok","data":{"nickname":"小明","level":"3","exp":120,"onsale_item_count":12}}`))
	info, err := c.UserInfo(context.Background(), loggedIn(t))
	if err != nil {
		t.Fatal(err)
	}
	if *info != (UserInfo{Nickname: "小明", Level: 3, OnSaleItemCount: 12}) {
		t.Fatalf("%+v", info)
	}
	call := f.find("/users/me")[0]
	h := call.Header
	if call.Method != http.MethodGet || call.Query != "" ||
		h.Get("Accept") != "application/json, text/plain, */*" ||
		h.Get("Accept-Language") != "zh-CN,zh;q=0.9,en-US;q=0.8,en;q=0.7" ||
		h.Get("Origin") != "https://mcdev.webapp.163.com" || h.Get("Referer") != "https://mcdev.webapp.163.com/" ||
		h.Get("User-Agent") != DefaultUserAgent {
		t.Fatalf("%s ?%s %v", call.Method, call.Query, h)
	}
	// 业务接口只带属于 mc-launcher 的 Cookie：登录服务的设备 Cookie 不带。
	if call.Cookie != "NTES_SESS=sess-from-login" {
		t.Fatalf("Cookie：%q", call.Cookie)
	}
}

func TestAPINotLoggedIn(t *testing.T) {
	for _, a := range []answer{
		reply(`{"status":"no_login","msg":"请登录"}`),
		{status: http.StatusUnauthorized, body: `{"status":"ok"}`},
	} {
		f, c, _ := newFakeNetEase(t)
		f.on("/users/me", a)
		if _, err := c.UserInfo(context.Background(), loggedIn(t)); !errors.Is(err, ErrNotLoggedIn) {
			t.Fatalf("%d %s: %v", a.status, a.body, err)
		}
	}
	f, c, _ := newFakeNetEase(t)
	if _, err := c.UserInfo(context.Background(), nil); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("没有会话：%v", err)
	}
	if len(f.allCalls()) != 0 {
		t.Fatal("没有会话时不该发请求")
	}
}

func TestAPIFailures(t *testing.T) {
	cases := []struct {
		name   string
		answer answer
		http   int
		status string
		text   string // Error() 的内容
	}{
		{"status 不是 ok", reply(`{"status":"error","msg":"系统繁忙"}`), 200, "error", "网易开发者平台返回错误（status=error）：系统繁忙"},
		{"message 字段", reply(`{"status":"fail","message":"没有权限"}`), 200, "fail", "网易开发者平台返回错误（status=fail）：没有权限"},
		{"没有说明", reply(`{"status":"error"}`), 200, "error", "网易开发者平台返回错误（status=error）"},
		{"缺 status", reply(`{"data":{}}`), 200, "", "网易开发者平台的回复里没有 status"},
		{"缺 status 有说明", reply(`{"msg":"x"}`), 200, "", "网易开发者平台的回复里没有 status：x"},
		{"status 是数字", reply(`{"status":200,"data":{}}`), 200, "200", "网易开发者平台返回错误（status=200）"},
		{"HTTP 500", answer{status: 500, body: `{"status":"ok","data":{}}`}, 500, "", "网易开发者平台请求失败（HTTP 500）"},
		{"HTTP 403 不算未登录", answer{status: 403}, 403, "", "网易开发者平台请求失败（HTTP 403）"},
		{"重定向不跟", redirect("https://mcdev.webapp.163.com/#/login"), 302, "", "网易开发者平台请求失败（HTTP 302）"},
		{"不是 JSON", reply("<html>"), 200, "", "网易开发者平台的回复不是 JSON"},
		{"data 格式不对", reply(`{"status":"ok","data":[]}`), 200, "", "网易返回的账号信息格式不对"},
	}
	for _, tc := range cases {
		f, c, _ := newFakeNetEase(t)
		f.on("/users/me", tc.answer)
		_, err := c.UserInfo(context.Background(), loggedIn(t))
		ae := asAPIError(t, err)
		if ae.HTTPStatus != tc.http || ae.Status != tc.status || ae.Error() != tc.text {
			t.Errorf("%s: %d %q %q", tc.name, ae.HTTPStatus, ae.Status, ae.Error())
		}
		if errors.Is(err, ErrNotLoggedIn) {
			t.Errorf("%s 不该算未登录", tc.name)
		}
	}

	// 连不上
	f, c, _ := newFakeNetEase(t)
	f.srv.Close()
	_, err := c.UserInfo(context.Background(), loggedIn(t))
	ae := asAPIError(t, err)
	if ae.HTTPStatus != 0 || errors.Unwrap(ae) == nil || !strings.HasPrefix(ae.Error(), "连接网易开发者平台失败：") ||
		strings.Contains(ae.Error(), "/users/me") {
		t.Fatalf("%+v", ae)
	}
	// 取消
	_, c, _ = newFakeNetEase(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.UserInfo(ctx, loggedIn(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

func TestAPISessionRotation(t *testing.T) {
	f, c, clock := newFakeNetEase(t)
	f.on("/users/me",
		reply(`{"status":"ok","data":{}}`, "NTES_SESS=rotated; Domain=.163.com; Path=/; Secure"),
		reply(`{"status":"ok","data":{}}`, "short=1; Path=/; Max-Age=60"),
		reply(`{"status":"ok","data":{}}`),
	)
	s := loggedIn(t)
	ctx := context.Background()
	if _, err := c.UserInfo(ctx, s); err != nil {
		t.Fatal(err)
	}
	if !s.Changed() {
		t.Fatal("NTES_SESS 换了，应标记变化")
	}
	s.ResetChanged()
	if _, err := c.UserInfo(ctx, s); err != nil {
		t.Fatal(err)
	}
	if got := f.find("/users/me")[1].Cookie; got != "NTES_SESS=rotated" {
		t.Fatalf("应带新的 NTES_SESS：%q", got)
	}
	if !s.Changed() {
		t.Fatal("新增 Cookie 应标记变化")
	}
	s.ResetChanged()
	if _, err := c.UserInfo(ctx, s); err != nil {
		t.Fatal(err)
	}
	if s.Changed() {
		t.Fatal("什么都没变时不该标记")
	}
	if got := f.find("/users/me")[2].Cookie; got != "NTES_SESS=rotated; short=1" {
		t.Fatalf("Cookie：%q", got)
	}
	// 过了一分钟，short 过期：发请求前清掉，并标记变化
	clock.Advance(2 * time.Minute)
	if _, err := c.UserInfo(ctx, s); err != nil {
		t.Fatal(err)
	}
	if !s.Changed() || f.find("/users/me")[3].Cookie != "NTES_SESS=rotated" {
		t.Fatalf("过期的 Cookie 应被清掉：%q", f.find("/users/me")[3].Cookie)
	}
}

func TestListItems(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/items/categories/pe/", reply(`{"status":"ok","data":{"count":5,"item":[
		{"item_id":"4668510487232153601","item_name":"甲","status":"online","price_type":"diamond","price":"1500","online_time":"2026-01-02 10:00:00","pri_type":0},
		{"item_id":4668510487232153602,"item_name":"乙","status":"reviewing","price_type":"free","price":0,"online_time":1767225600,"pri_type":9},
		{"item_id":"4668510487232153601","item_name":"重复"},
		{"item_id":"","item_name":"没有 ID"},
		{"item_id":" 9007199254740993 ","item_name":"丙","price":"abc"}
	]}}`))
	items, err := listItems(c, context.Background(), loggedIn(t), PlatformPE)
	if err != nil {
		t.Fatal(err)
	}
	pri0, pri9 := int64(0), int64(9)
	want := []Item{
		{ItemID: "4668510487232153601", Name: "甲", Status: "online", PriceType: "diamond", Price: 1500, OnlineTime: "2026-01-02 10:00:00", PriType: &pri0},
		// 数字形式的 19 位 ID 原样保留，不经过 float64
		{ItemID: "4668510487232153602", Name: "乙", Status: "reviewing", PriceType: "free", Price: 0, OnlineTime: "1767225600", PriType: &pri9},
		{ItemID: "9007199254740993", Name: "丙"},
	}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("got %+v", items)
	}
	// count=5 = 3 个作品 + 1 行空 ID + 同一页里重复的 1 行：一页就算拿全，不再往后翻
	calls := f.find("/items/categories/pe/")
	if len(calls) != 1 || calls[0].Query != "start=0&span=114514&sort=create_time&order=ASC" {
		t.Fatalf("请求：%d %q", len(calls), calls[0].Query)
	}

	f.on("/items/categories/comp/", reply(`{"status":"ok","data":{"count":0,"item":[]}}`))
	if _, err := listItems(c, context.Background(), loggedIn(t), PlatformPC); err != nil {
		t.Fatal(err)
	}
	if len(f.find("/items/categories/comp/")) != 1 {
		t.Fatalf("电脑版的路径段应是 comp：%v", f.names())
	}
}

// 电脑版作品是另一个作品 ID，用 relate_item_id 指向手机版的那件（实测：带的是字符串，没有关联的不带这个字段）。
func TestListItemsRelateItemID(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/items/categories/comp/", reply(`{"status":"ok","data":{"count":7,"item":[
		{"item_id":"4668510487232159001","item_name":"甲","relate_item_id":"4668510487232153601"},
		{"item_id":"4668510487232159002","item_name":"乙","relate_item_id":4668510487232153602},
		{"item_id":"4668510487232159003","item_name":"只在电脑版"},
		{"item_id":"4668510487232159004","item_name":"空串","relate_item_id":""},
		{"item_id":"4668510487232159005","item_name":"零","relate_item_id":"0"},
		{"item_id":"4668510487232159006","item_name":"不像 ID","relate_item_id":"abc"},
		{"item_id":"4668510487232159007","item_name":"带空白","relate_item_id":" 4668510487232153607 ","sync_item_info":null}
	]}}`))
	items, err := listItems(c, context.Background(), loggedIn(t), PlatformPC)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.Name+"→"+it.RelateItemID)
	}
	// 数字形式的 19 位 ID 原样保留，不经过 float64；没有、空串、"0"、不像作品 ID 的都当作没有关联。
	want := []string{"甲→4668510487232153601", "乙→4668510487232153602", "只在电脑版→", "空串→", "零→", "不像 ID→",
		"带空白→4668510487232153607"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

// 提审时间 apply_review_time：字符串原样留着（精度到微秒，不解析、不去空白）；没有、null、数字、空串、全是空白、带控制字符、
// 超过 MaxApplyReviewTime 个字节的当作没有。
func TestListItemsApplyReviewTime(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/items/categories/pe/", reply(`{"status":"ok","data":{"count":8,"item":[
		{"item_id":"4668510487232159001","item_name":"有","status":"reject","apply_review_time":"2026-12-08T18:12:47.203000+00:00"},
		{"item_id":"4668510487232159002","item_name":"没有","status":"reject"},
		{"item_id":"4668510487232159003","item_name":"null","apply_review_time":null},
		{"item_id":"4668510487232159004","item_name":"数字","apply_review_time":1765217567},
		{"item_id":"4668510487232159005","item_name":"空串","apply_review_time":""},
		{"item_id":"4668510487232159006","item_name":"空白","apply_review_time":"  "},
		{"item_id":"4668510487232159007","item_name":"超长","apply_review_time":"2026-12-08T18:12:47.203000+00:000000000000000000000000000000000000000000"},
		{"item_id":"4668510487232159008","item_name":"控制字符","apply_review_time":"2026-12-08\t18:12"}
	]}}`))
	items, err := listItems(c, context.Background(), loggedIn(t), PlatformPE)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.Name+"→"+it.ApplyReviewTime)
	}
	want := []string{"有→2026-12-08T18:12:47.203000+00:00", "没有→", "null→", "数字→", "空串→", "空白→", "超长→", "控制字符→"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

// itemIDs 把作品列表写成 "1,2,3" 方便比较。
func itemIDs(items []Item) string {
	var ids []string
	for _, it := range items {
		ids = append(ids, it.ItemID)
	}
	return strings.Join(ids, ",")
}

// starts 列出每次请求作品列表时的 start。
func starts(calls []fakeCall) string {
	var out []string
	for _, c := range calls {
		q, _ := url.ParseQuery(c.Query)
		out = append(out, q.Get("start"))
	}
	return strings.Join(out, ",")
}

func TestListItemsPaging(t *testing.T) {
	ctx := context.Background()
	const path = "/items/categories/pe/"

	// 截断了、start 起作用：一页一页往后翻，拿全为止
	f, c, _ := newFakeNetEase(t)
	f.on(path,
		reply(`{"status":"ok","data":{"count":"5","item":[{"item_id":"1"},{"item_id":"2"}]}}`),
		reply(`{"status":"ok","data":{"count":5,"item":[{"item_id":"3"},{"item_id":"4"}]}}`),
		reply(`{"status":"ok","data":{"count":5,"item":[{"item_id":"5"}]}}`),
	)
	items, err := listItems(c, ctx, loggedIn(t), PlatformPE)
	if err != nil || itemIDs(items) != "1,2,3,4,5" || starts(f.find(path)) != "0,2,4" {
		t.Fatalf("%v %v，start：%s", itemIDs(items), err, starts(f.find(path)))
	}
	if q := f.find(path)[1].Query; q != "start=2&span=114514&sort=create_time&order=ASC" {
		t.Fatalf("翻页请求：%q", q)
	}

	// 有重复但总数够：第二页和第一页重了一个（翻页途中列表动了），去重后正好 count 个
	f, c, _ = newFakeNetEase(t)
	f.on(path,
		reply(`{"status":"ok","data":{"count":4,"item":[{"item_id":"1"},{"item_id":"2"},{"item_id":"3"}]}}`),
		reply(`{"status":"ok","data":{"count":4,"item":[{"item_id":"3"},{"item_id":"4"}]}}`),
	)
	items, err = listItems(c, ctx, loggedIn(t), PlatformPE)
	if err != nil || itemIDs(items) != "1,2,3,4" || starts(f.find(path)) != "0,3" {
		t.Fatalf("%v %v，start：%s", itemIDs(items), err, starts(f.find(path)))
	}

	// 截断了、start 不起作用（每次都给第一页）：报错，不交出残缺的列表。
	// 旧的写法按收到的行数（含重复）算，第二页之后就以为拿全了，悄悄少交两个作品。
	f, c, _ = newFakeNetEase(t)
	f.on(path, reply(`{"status":"ok","data":{"count":5,"item":[{"item_id":"1"},{"item_id":"2"},{"item_id":"3"}]}}`))
	items, err = listItems(c, ctx, loggedIn(t), PlatformPE)
	if ae := asAPIError(t, err); items != nil || !errors.Is(err, errItemsIncomplete) || ae.HTTPStatus != http.StatusOK ||
		ae.Error() != "网易作品列表不完整：网易说有 5 个作品，翻了 2 页只拿到 3 个，后面的页给的都是已经拿到过的作品" {
		t.Fatalf("%v %v", items, err)
	}
	if starts(f.find(path)) != "0,3" {
		t.Fatalf("看到重复的页就该停：%s", starts(f.find(path)))
	}

	// item_id 为空的行不进结果，count 也算了它们，翻页照常算到够数；但认不出是哪件作品，就不能断定别的作品不在了：
	// 列表标成不完整（调用方只增改、不标消失）。
	f, c, _ = newFakeNetEase(t)
	f.on(path,
		reply(`{"status":"ok","data":{"count":3,"item":[{"item_id":"1"},{"item_id":"2"}]}}`),
		reply(`{"status":"ok","data":{"count":3,"item":[{"item_id":"  "}]}}`),
	)
	list, err := c.ListItems(ctx, loggedIn(t), PlatformPE)
	if err != nil || itemIDs(list.Items) != "1,2" || starts(f.find(path)) != "0,2" || list.Complete || list.Problem != "有 1 行没有能用的作品 ID" {
		t.Fatalf("%+v %v，start：%s", list, err, starts(f.find(path)))
	}
	// 但重复给的页里的空 ID 行不算数（分不清是不是同一行）：start 不起作用时照样报不完整
	f, c, _ = newFakeNetEase(t)
	f.on(path, reply(`{"status":"ok","data":{"count":4,"item":[{"item_id":"1"},{"item_id":""},{"item_id":"2"}]}}`))
	_, err = listItems(c, ctx, loggedIn(t), PlatformPE)
	if !errors.Is(err, errItemsIncomplete) || !strings.Contains(err.Error(), "网易说有 4 个作品，翻了 2 页只拿到 2 个") {
		t.Fatalf("%v", err)
	}

	// 没有 count：只取一页，和以前一样
	f, c, _ = newFakeNetEase(t)
	f.on(path, reply(`{"status":"ok","data":{"item":[{"item_id":"1"},{"item_id":"2"}]}}`))
	items, err = listItems(c, ctx, loggedIn(t), PlatformPE)
	if err != nil || itemIDs(items) != "1,2" || len(f.find(path)) != 1 {
		t.Fatalf("%v %v", itemIDs(items), err)
	}

	// 空页即停
	f, c, _ = newFakeNetEase(t)
	f.on("/items/categories/pe/",
		reply(`{"status":"ok","data":{"count":10,"item":[{"item_id":"1"},{"item_id":"2"}]}}`),
		reply(`{"status":"ok","data":{"count":10,"item":[]}}`),
	)
	items, err = listItems(c, context.Background(), loggedIn(t), PlatformPE)
	if err != nil || len(items) != 2 || len(f.find("/items/categories/pe/")) != 2 {
		t.Fatalf("%v %v", items, err)
	}

	// 翻不完就报错，不交出不完整的列表
	f, c, _ = newFakeNetEase(t)
	var pages []answer
	for i := range maxItemsPages + 1 {
		pages = append(pages, reply(fmt.Sprintf(`{"status":"ok","data":{"count":100000,"item":[{"item_id":"%d"}]}}`, i+1)))
	}
	f.on("/items/categories/pe/", pages...)
	_, err = listItems(c, context.Background(), loggedIn(t), PlatformPE)
	if ae := asAPIError(t, err); ae.Message != "网易作品列表翻页次数超过上限" {
		t.Fatalf("%v", ae)
	}
	if n := len(f.find("/items/categories/pe/")); n != maxItemsPages {
		t.Fatalf("请求了 %d 页", n)
	}
}

func TestListItemsFormat(t *testing.T) {
	empty := []string{
		`{"status":"ok","data":{"count":0}}`,
		`{"status":"ok","data":{"count":"0","item":null}}`,
		`{"status":"ok","data":{"item":[]}}`,
	}
	for _, body := range empty {
		f, c, _ := newFakeNetEase(t)
		f.on("/items/categories/pe/", reply(body))
		items, err := listItems(c, context.Background(), loggedIn(t), PlatformPE)
		if err != nil || items == nil || len(items) != 0 {
			t.Errorf("%s: %v %v", body, items, err)
		}
	}
	bad := []string{
		`{"status":"ok","data":{"count":3}}`, // 有作品却没给列表：不能当成空列表
		`{"status":"ok","data":{}}`,
		`{"status":"ok","data":{"item":"x"}}`,
		`{"status":"ok","data":{"item":["x"]}}`,
		`{"status":"ok","data":[]}`,
		`{"status":"ok"}`,
	}
	for _, body := range bad {
		f, c, _ := newFakeNetEase(t)
		f.on("/items/categories/pe/", reply(body))
		_, err := listItems(c, context.Background(), loggedIn(t), PlatformPE)
		if ae := asAPIError(t, err); ae.Message != "网易返回的作品列表格式不对" {
			t.Errorf("%s: %v", body, ae)
		}
	}
	f, c, _ := newFakeNetEase(t)
	if _, err := listItems(c, context.Background(), loggedIn(t), Platform("java")); err == nil || len(f.allCalls()) != 0 {
		t.Fatalf("未知平台应直接报错：%v", err)
	}
}

func TestItemOrders(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	const path = "/items/categories/pe/4668510487232153601/incomes/"
	f.on(path, reply(`{"status":"ok","data":{"count":3,"total_diamonds":"600","total_points":0,"orders":[
		{"app_orderid":"o1","app_uid":"buyer","point":100,"point_type":"付费钻石","refund_status":"","ship_time":"2026-11-04T00:01:39+08:00","price":1},
		{"point":"200","point_type":"付费钻石","refund_status":"已退款","ship_time":"2026-11-03T16:30:00Z"},
		{"point":300,"point_type":"绿宝石","refund_status":null}
	]}}`))
	day := bjtime.MustParse("2026-11-04")
	o, err := c.ItemOrders(context.Background(), loggedIn(t), PlatformPE, "4668510487232153601", day.Start(), day.End())
	if err != nil {
		t.Fatal(err)
	}
	call := f.find(path)[0]
	// 北京日 D = (D-1)T16:00:00.000Z 到 DT15:59:59.999Z；冒号不转义
	if call.Query != "begin_time=2026-11-03T16:00:00.000Z&end_time=2026-11-04T15:59:59.999Z" || call.Method != http.MethodGet {
		t.Fatalf("查询串：%q", call.Query)
	}
	if o.Count != 3 || o.TotalDiamonds != 600 || o.TotalPoints != 0 || len(o.Orders) != 3 || o.Truncated() {
		t.Fatalf("%+v", o)
	}
	first := o.Orders[0]
	if first.Point != 100 || !first.Paid() || first.Refunded() || !first.ShipTimeOK ||
		!first.ShipTime.Equal(time.Date(2026, 11, 3, 16, 1, 39, 0, time.UTC)) || first.ShipTimeRaw != "2026-11-04T00:01:39+08:00" {
		t.Fatalf("%+v", first)
	}
	if second := o.Orders[1]; second.Point != 200 || !second.Refunded() {
		t.Fatalf("%+v", second)
	}
	if third := o.Orders[2]; third.Paid() || third.Point != 300 || third.ShipTimeOK || third.RefundStatus != "" {
		t.Fatalf("%+v", third)
	}

	f.on("/items/categories/comp/123/incomes/", reply(`{"status":"ok","data":{"count":5,"orders":[{"point":1,"point_type":"付费钻石","refund_status":""}]}}`))
	o, err = c.ItemOrders(context.Background(), loggedIn(t), PlatformPC, "123", day.Start(), day.End())
	if err != nil {
		t.Fatal(err)
	}
	if !o.Truncated() {
		t.Fatal("5 条只给了 1 条，应判为截断")
	}
}

func TestItemOrdersRejectsBadInput(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	from := time.Date(2026, 11, 3, 16, 0, 0, 0, time.UTC)
	for _, id := range []string{"", "../1", "12a", "1/2", "1?x=1", strings.Repeat("1", 33)} {
		if _, err := c.ItemOrders(context.Background(), loggedIn(t), PlatformPE, id, from, from.Add(time.Hour)); err == nil {
			t.Errorf("%q 应被拒绝", id)
		}
	}
	if _, err := c.ItemOrders(context.Background(), loggedIn(t), PlatformPE, "1", from, from.Add(-time.Millisecond)); err == nil {
		t.Error("时间段颠倒应报错")
	}
	if _, err := c.ItemOrders(context.Background(), loggedIn(t), Platform(""), "1", from, from); err == nil {
		t.Error("未知平台应报错")
	}
	if len(f.allCalls()) != 0 {
		t.Fatal("参数不对时不该发请求")
	}
}

func TestItemOrdersStrictness(t *testing.T) {
	cases := []struct {
		data string
		err  string // 空表示应成功
	}{
		{`{"count":1,"orders":[{"point":"5.5","point_type":"付费钻石","refund_status":""}]}`, "网易返回的第 1 条订单的 point 不是整数"},
		{`{"count":1,"orders":[{"point_type":"付费钻石","refund_status":""}]}`, "网易返回的第 1 条订单的 point 不是整数"},
		{`{"count":1,"orders":[{"point":null,"point_type":"付费钻石","refund_status":""}]}`, "网易返回的第 1 条订单的 point 不是整数"},
		{`{"count":1,"orders":[{"point":true,"point_type":"付费钻石","refund_status":""}]}`, "网易返回的第 1 条订单的 point 不是整数"},
		{`{"count":2,"orders":[{"point":1,"point_type":"x"},{"point":5,"refund_status":""}]}`, "网易返回的第 2 条订单缺少 point_type"},
		{`{"count":1,"orders":[{"point":5,"point_type":"付费钻石"}]}`, "网易返回的第 1 条订单缺少 refund_status"},
		{`{"count":2}`, "网易返回的订单列表格式不对"},
		{`{"count":2,"orders":{}}`, "网易返回的订单列表格式不对"},
		{`[]`, "网易返回的订单列表格式不对"},
		// 以下应成功
		{`{"count":1,"orders":[{"point":5,"point_type":"付费钻石","refund_status":null}]}`, ""},
		{`{"count":1,"orders":[{"point":"abc","point_type":"绿宝石"}]}`, ""}, // 不算流水的订单宽松
		{`{"count":1,"orders":[{"point":5.0,"point_type":"付费钻石","refund_status":"退款中"}]}`, ""},
		{`{"count":1,"orders":[{"point":5,"point_type":null}]}`, ""}, // point_type 为 null：不是付费订单
		{`{"count":0}`, ""},
		{`{"count":0,"orders":null}`, ""},
	}
	for _, tc := range cases {
		o, err := decodeOrders([]byte(tc.data))
		if tc.err == "" {
			if err != nil || o == nil {
				t.Errorf("%s: %v", tc.data, err)
			}
			continue
		}
		if ae := asAPIError(t, err); ae.Error() != tc.err {
			t.Errorf("%s: %q", tc.data, ae.Error())
		}
	}
}

// Item、DayTotals 要能直接类型转换成 catalog.RemoteItem、flow.Totals（本包不 import 它们，这里钉住字段）。
func TestTypesMatchTheirConsumers(t *testing.T) {
	layout := func(v any) string {
		var parts []string
		typ := reflect.TypeOf(v)
		for i := range typ.NumField() {
			parts = append(parts, typ.Field(i).Name+" "+typ.Field(i).Type.String())
		}
		return strings.Join(parts, ", ")
	}
	if got := layout(Item{}); got != "ItemID string, Name string, Status string, PriceType string, Price int64, OnlineTime string, RelateItemID string, ApplyReviewTime string, SyncPC *bool, CanSyncPC *bool, PriType *int64, CreateTime string, AppointOnlineTime string" {
		t.Errorf("Item 与 catalog.RemoteItem 不一致：%s", got)
	}
	if got := layout(DayTotals{}); got != "OrderCount int64, RefundCount int64, GrossDiamonds int64, RefundDiamonds int64, NetDiamonds int64" {
		t.Errorf("DayTotals 与 flow.Totals 不一致：%s", got)
	}
}

// listItems 只取作品（大多数测试不关心列表完不完整）。
func listItems(c *Client, ctx context.Context, s *Session, p Platform) ([]Item, error) {
	list, err := c.ListItems(ctx, s, p)
	return list.Items, err
}

// 翻到空页时作品还不够网易说的 count：交出拿到的那些，但标明不完整（调用方据此不把没拿到的作品标成消失）；
// 拿全了的是完整的；网易没给 count 的不完整（证据不够）。
func TestListItemsReportsIncompleteList(t *testing.T) {
	ctx := context.Background()
	f, c, _ := newFakeNetEase(t)
	f.on("/items/categories/pe/",
		reply(`{"status":"ok","data":{"count":10,"item":[{"item_id":"1"},{"item_id":"2"}]}}`),
		reply(`{"status":"ok","data":{"count":10,"item":[]}}`),
	)
	list, err := c.ListItems(ctx, loggedIn(t), PlatformPE)
	if err != nil || list.Complete || list.Want != 10 || len(list.Items) != 2 || list.Problem != "网易说有 10 件，只拿到 2 件" {
		t.Fatalf("不完整：%+v, %v", list, err)
	}
	f, c, _ = newFakeNetEase(t)
	f.on("/items/categories/pe/", reply(`{"status":"ok","data":{"count":2,"item":[{"item_id":"1"},{"item_id":"2"}]}}`))
	if list, err := c.ListItems(ctx, loggedIn(t), PlatformPE); err != nil || !list.Complete || list.Want != 2 {
		t.Fatalf("拿全了：%+v, %v", list, err)
	}
	f, c, _ = newFakeNetEase(t)
	f.on("/items/categories/pe/", reply(`{"status":"ok","data":{"item":[{"item_id":"1"}]}}`))
	if list, err := c.ListItems(ctx, loggedIn(t), PlatformPE); err != nil || list.Complete || list.Problem != "网易没有给作品总数" {
		t.Fatalf("没给 count：%+v, %v", list, err)
	}
}
