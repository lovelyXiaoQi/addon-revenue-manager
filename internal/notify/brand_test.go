package notify

import (
	"strings"
	"testing"

	"arris/internal/brand"
)

// b150：飞书消息标题的前缀是「团队名称｜」，关键词不对时的说明写团队名称；没设过名称时都是「组件管理平台」。名称每次发送前读库里
// 的当前值：改了下一条就用新的，不用重启。
func TestFeishuTitleFollowsBrandName(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	send := func() string {
		t.Helper()
		if res, err := e.svc.TestChannel(e.ctx, ch, "frank"); err != nil || !res.OK {
			t.Fatalf("测试消息：%+v %v", res, err)
		}
		bodies := e.feishu.received()
		return parseFeishu(t, bodies[len(bodies)-1]).text()
	}
	if got := send(); !strings.HasPrefix(got, "组件管理平台｜测试消息\n") {
		t.Fatalf("没设过名称：%q", got)
	}
	store := &brand.Store{DB: e.conn}
	if _, err := store.SetName(e.ctx, "  星河工作室 ", 0); err != nil {
		t.Fatal(err)
	}
	if got := send(); !strings.HasPrefix(got, "星河工作室｜测试消息\n") || strings.Contains(got, "组件管理平台") {
		t.Fatalf("设了名称：%q", got)
	}
	e.feishu.reply(200, `{"code":19024,"msg":"Key Words Not Found"}`)
	res, err := e.svc.TestChannel(e.ctx, ch, "frank")
	if err != nil || res.OK || res.Code != "keyword_mismatch" || res.Error != "关键词校验未通过（飞书 19024），关键词必须设成「星河工作室」" {
		t.Fatalf("关键词不对：%+v %v", res, err)
	}
	if _, err := store.SetName(e.ctx, "银河", 0); err != nil {
		t.Fatal(err)
	}
	if res, _ := e.svc.TestChannel(e.ctx, ch, "frank"); res.Error != "关键词校验未通过（飞书 19024），关键词必须设成「银河」" {
		t.Fatalf("改名之后：%+v", res)
	}
}
