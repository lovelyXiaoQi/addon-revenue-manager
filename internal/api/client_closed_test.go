package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/catalog"
	"arris/internal/flow"
)

// 客户端自己断开（点了"立即拉取"后切走页面）：等拉取结果的接口返回了取消，这不是服务器的错——记 499、普通的一行请求日志，
// 不记 ERROR；已经转到后台的拉取照常跑完、照常记审计。
func TestClientClosedIsNotAServerError(t *testing.T) {
	h := newHarness(t, withDeps(func(d *Deps) { d.SyncWait = time.Minute }))
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	c := h.loggedIn(admin)
	acct := h.addAccount("账号 1", 0)
	gear := h.addComponent(acct, itemGear, "齿轮工坊", catalog.PlatformPE)
	hold, started := make(chan struct{}), make(chan string, 4)
	h.syncer.set(func(f *fakeSyncer) {
		f.hold, f.started = hold, started
		f.summary = flow.Summary{RunIDs: []int64{1}, Total: 1, Succeeded: 1}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *response, 1)
	go func() {
		done <- c.do(http.MethodPost, "/api/components/"+itoa(gear)+"/sync", nil, func(r *http.Request) { *r = *r.WithContext(ctx) })
	}()
	wantStarted(t, started, "sync")
	cancel()
	var r *response
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("取消之后接口应马上返回")
	}
	if r.status != statusClientClosed {
		t.Fatalf("状态 %d：%s", r.status, r.body)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, "status=499") || strings.Contains(logs, "level=ERROR") || strings.Contains(logs, "context canceled") {
		t.Fatalf("日志：\n%s", logs)
	}
	close(hold)
	h.waitJob("component:" + itoa(gear))
	if n := h.auditCount("sync.component_synced"); n != 1 {
		t.Fatalf("后台的拉取照常跑完：%d", n)
	}
}

// 请求的 context 没被取消时，处理函数返回的取消（比如自己的下游超时取消了）照旧是服务器内部错误。
func TestCanceledErrorWithoutClientGoneIsInternal(t *testing.T) {
	if clientGone(context.Background(), context.Canceled) {
		t.Fatal("请求还在，不算客户端断开")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if !clientGone(ctx, errors.Join(errors.New("x"), context.Canceled)) || clientGone(ctx, errors.New("x")) {
		t.Fatal("请求取消了、错误也是取消，才算客户端断开")
	}
	if he := toHTTPError(ctx, context.Canceled); he.status != statusClientClosed || he.Code != "client_closed" {
		t.Fatalf("%+v", he)
	}
	if he := toHTTPError(context.Background(), context.Canceled); he.status != http.StatusInternalServerError {
		t.Fatalf("%+v", he)
	}
}
