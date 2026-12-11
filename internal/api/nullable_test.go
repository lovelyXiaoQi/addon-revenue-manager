package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

func TestNullableDistinguishesAbsentNullAndValue(t *testing.T) {
	type patch struct {
		MemberID Nullable[int64]  `json:"member_id,omitempty"`
		Note     Nullable[string] `json:"note,omitempty"`
	}
	for _, tc := range []struct {
		body        string
		set         bool
		value       *int64
		noteSet     bool
		description string
	}{
		{`{}`, false, nil, false, "没传"},
		{`{"member_id": null}`, true, nil, false, "传了 null"},
		{`{"member_id": 3, "note": "x"}`, true, ptr(int64(3)), true, "传了值"},
		{`{"member_id": 0}`, true, ptr(int64(0)), false, "传了零值也算传了"},
	} {
		var p patch
		if err := json.Unmarshal([]byte(tc.body), &p); err != nil {
			t.Fatalf("%s：%v", tc.description, err)
		}
		if p.MemberID.Set != tc.set || (p.MemberID.Value == nil) != (tc.value == nil) ||
			(tc.value != nil && *p.MemberID.Value != *tc.value) || p.Note.Set != tc.noteSet {
			t.Fatalf("%s：%+v", tc.description, p)
		}
	}
	var p patch
	if err := json.Unmarshal([]byte(`{"member_id": "3"}`), &p); err == nil {
		t.Fatal("类型不对应报错")
	}
	out, _ := json.Marshal(patch{MemberID: Nullable[int64]{Set: true, Value: ptr(int64(5))}})
	if string(out) != `{"member_id":5,"note":null}` {
		t.Fatalf("输出：%s", out)
	}
}

// 经过 Huma：校验时它是"整数或 null"，不传不算缺参数。
func TestNullableThroughHuma(t *testing.T) {
	h := newHarness(t)
	type in struct {
		Body struct {
			MemberID Nullable[int64] `json:"member_id,omitempty"`
		}
	}
	type result struct {
		Set   bool   `json:"set"`
		Value *int64 `json:"value"`
	}
	addTestRoute(h, http.MethodPatch, "/api/test/nullable", func(_ context.Context, i *in) (*body[result], error) {
		return respond(result{Set: i.Body.MemberID.Set, Value: i.Body.MemberID.Value}), nil
	})
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	for body, want := range map[string]string{
		`{}`:                  `{"set":false,"value":null}`,
		`{"member_id": null}`: `{"set":true,"value":null}`,
		`{"member_id": 7}`:    `{"set":true,"value":7}`,
	} {
		r := c.patch("/api/test/nullable", body)
		r.wantStatus(http.StatusOK)
		var got, exp map[string]any
		r.decode(&got)
		_ = json.Unmarshal([]byte(want), &exp)
		if gb, _ := json.Marshal(got); string(gb) != mustJSON(exp) {
			t.Fatalf("%s：%s", body, r.body)
		}
	}
	c.patch("/api/test/nullable", `{"member_id": "7"}`).wantError(http.StatusBadRequest, "invalid_input")
	c.patch("/api/test/nullable", `{"member_id": 1.5}`).wantError(http.StatusBadRequest, "invalid_input")

	s := Nullable[int64]{}.Schema(huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer))
	if s.Type != huma.TypeInteger || !s.Nullable {
		t.Fatalf("schema：%+v", s)
	}
}

func ptr[T any](v T) *T { return &v }

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
