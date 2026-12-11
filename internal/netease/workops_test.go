package netease

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// 作品操作的路径白名单（b92、b102）：每一种只认自己的方法和路径——删除（DELETE 作品本身）、上架、预约上架、自测、取消自测、改价
// （POST）打不到别的，别的也打不到它们；删除不带正文、别的要带；不认识的操作一个字节都不发。
func TestWorkOperationWhitelist(t *testing.T) {
	const id = "4600000000000000001"
	ops := []string{WorkApplyReview, WorkCancelReview, WorkSelfTest, WorkCancelSelfTest, WorkOnline, WorkAppointOnline, WorkChangePrice, WorkDelete}
	for _, op := range ops {
		for _, other := range ops {
			got := WorkOperationAllowed(op, WorkOperationMethod(other), WorkOperationPath(id, other))
			if got != (op == other) {
				t.Errorf("%s 能发 %s 的 %s %s：%v", op, other, WorkOperationMethod(other), WorkOperationPath(id, other), got)
			}
		}
		for _, bad := range []string{"items/categories/pe/123/" + op, "items/categories/pc/" + id + "/" + op, "items/categories/pe/" + id + "/" + op + "/x"} {
			if WorkOperationAllowed(op, WorkOperationMethod(op), bad) {
				t.Errorf("%s 认了 %s", op, bad)
			}
		}
		// 方法不对的（同一条路径换成别的方法）也不认。
		for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodPost, http.MethodDelete, http.MethodPatch} {
			if m != WorkOperationMethod(op) && WorkOperationAllowed(op, m, WorkOperationPath(id, op)) {
				t.Errorf("%s 认了方法 %s", op, m)
			}
		}
	}
	if WorkOperationMethod(WorkChangePrice) != http.MethodPost || WorkOperationPath(id, WorkSelfTest) != "items/categories/pe/"+id+"/self-test-apply" ||
		WorkOperationMethod(WorkCancelSelfTest) != http.MethodPut {
		t.Fatal("自测、改价的方法 / 路径")
	}
	if WorkOperationMethod(WorkDelete) != http.MethodDelete || WorkOperationPath(id, WorkDelete) != "items/categories/pe/"+id ||
		WorkOperationMethod(WorkOnline) != http.MethodPut || WorkOperationPath(id, WorkAppointOnline) != "items/categories/pe/"+id+"/appoint_online" {
		t.Fatal("方法 / 路径")
	}
	var hits atomic.Int32
	var method, path string
	var length int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		method, path, length = r.Method, r.URL.Path, r.ContentLength
		_, _ = w.Write([]byte(`{"status":"ok","data":{}}`))
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), APIBase: srv.URL, URSBase: srv.URL}
	s, _ := SessionFromCookieHeader("NTES_SESS=x")
	ctx := context.Background()
	for _, bad := range []struct {
		op   string
		body []byte
	}{{"self-test", []byte(`{}`)}, {"price", []byte(`{}`)}, {WorkDelete, []byte(`{}`)}, {WorkOnline, nil}, {WorkChangePrice, nil}, {"", []byte(`{}`)}} {
		if res := c.OperateWork(ctx, s, id, bad.op, bad.body); res.Outcome != WriteNotSent {
			t.Errorf("%s 发出去了：%+v", bad.op, res)
		}
	}
	if res := c.OperateWork(ctx, s, "12", WorkDelete, nil); res.Outcome != WriteNotSent {
		t.Errorf("编号不对也发了：%+v", res)
	}
	if hits.Load() != 0 {
		t.Fatalf("不该发的发了 %d 次", hits.Load())
	}
	if res := c.OperateWork(ctx, s, id, WorkDelete, nil); res.Outcome != WriteOK || method != http.MethodDelete || path != "/items/categories/pe/"+id ||
		length > 0 || hits.Load() != 1 {
		t.Fatalf("删除：%+v %s %s %d", res, method, path, length)
	}
	if res := c.OperateWork(ctx, s, id, WorkAppointOnline, []byte(`{"appoint_online_time":null,"op_platform":"all"}`)); res.Outcome != WriteOK ||
		method != http.MethodPut || path != "/items/categories/pe/"+id+"/appoint_online" {
		t.Fatalf("预约：%+v %s %s", res, method, path)
	}
	if res := c.OperateWork(ctx, s, id, WorkChangePrice, []byte(`{"price":600,"price_rank":1,"price_type":"diamond"}`)); res.Outcome != WriteOK ||
		method != http.MethodPost || path != "/items/categories/pe/"+id+"/change_price" {
		t.Fatalf("改价：%+v %s %s", res, method, path)
	}
	if res := c.OperateWork(ctx, s, id, WorkSelfTest, []byte(`{"is_check_apply":false,"self_test_pass_check":false}`)); res.Outcome != WriteOK ||
		method != http.MethodPut || path != "/items/categories/pe/"+id+"/self-test-apply" {
		t.Fatalf("自测：%+v %s %s", res, method, path)
	}
}
