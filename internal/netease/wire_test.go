package netease

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestObjectKeepsFieldOrderAndDoesNotEscape(t *testing.T) {
	o := object{
		{"un", "someone@example.com"},
		{"pd", "x19_developer"},
		{"channel", 0},
		{"topURL", "https://mcdev.webapp.163.com/#/login/"},
		{"html", "<a&b>"},
		{"name", "测试"},
		{"nested", object{{"z", 1}, {"a", true}}},
		{"raw", json.RawMessage(`{"b": 2, "a": 1}`)},
	}
	got, err := o.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"un":"someone@example.com","pd":"x19_developer","channel":0,` +
		`"topURL":"https://mcdev.webapp.163.com/#/login/","html":"<a&b>","name":"测试",` +
		`"nested":{"z":1,"a":true},"raw":{"b":2,"a":1}}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestObjectWith(t *testing.T) {
	o := object{{"ticket", "x"}, {"topURL", "old"}}
	o = o.with("channel", 0).with("topURL", "new").with("rtid", "r")
	got, _ := o.MarshalJSON()
	if string(got) != `{"ticket":"x","topURL":"new","channel":0,"rtid":"r"}` {
		t.Fatalf("got %s", got)
	}
	if !o.has("channel") || o.has("missing") {
		t.Fatal("has 不对")
	}
}

type flexProbe struct {
	A flex `json:"a"`
}

func decodeFlex(t *testing.T, doc string) flex {
	t.Helper()
	var p flexProbe
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		t.Fatalf("%s: %v", doc, err)
	}
	return p.A
}

func TestFlexKinds(t *testing.T) {
	cases := []struct {
		doc     string
		kind    flexKind
		str     string
		present bool
	}{
		{`{}`, flexMissing, "", false},
		{`{"a":null}`, flexNull, "", true},
		{`{"a":"201"}`, flexString, "201", true},
		{`{"a":201}`, flexNumber, "201", true},
		{`{"a":true}`, flexBool, "true", true},
		{`{"a":{"x":1}}`, flexOther, "", true},
		{`{"a":[1,2]}`, flexOther, "", true},
		// 19 位作品 ID，超过 2^53：原样保留，不经过 float64
		{`{"a":4668510487232153601}`, flexNumber, "4668510487232153601", true},
		{`{"a":"4668510487232153601"}`, flexString, "4668510487232153601", true},
		{`{"a":9007199254740993}`, flexNumber, "9007199254740993", true},
		{`{"a":"中文"}`, flexString, "中文", true},
	}
	for _, c := range cases {
		f := decodeFlex(t, c.doc)
		if f.kind != c.kind || f.str() != c.str || f.present() != c.present {
			t.Errorf("%s: kind=%d str=%q present=%v", c.doc, f.kind, f.str(), f.present())
		}
	}
}

func TestFlexInteger(t *testing.T) {
	cases := []struct {
		doc  string
		want int64
		ok   bool
	}{
		{`{"a":201}`, 201, true},
		{`{"a":"201"}`, 201, true},
		{`{"a":" 201 "}`, 201, true},
		{`{"a":-5}`, -5, true},
		{`{"a":5.0}`, 5, true},
		{`{"a":"5.00"}`, 5, true},
		{`{"a":5.5}`, 0, false},
		{`{"a":"5.5"}`, 0, false},
		{`{"a":1e3}`, 0, false},
		{`{"a":"abc"}`, 0, false},
		{`{"a":""}`, 0, false},
		{`{"a":null}`, 0, false},
		{`{}`, 0, false},
		{`{"a":true}`, 0, false},
		{`{"a":99999999999999999999}`, 0, false},
		{`{"a":4668510487232153601}`, 4668510487232153601, true},
	}
	for _, c := range cases {
		got, ok := decodeFlex(t, c.doc).integer()
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got %d, %v", c.doc, got, ok)
		}
	}
	if decodeFlex(t, `{"a":"x"}`).intOr0() != 0 || decodeFlex(t, `{"a":"7"}`).intOr0() != 7 {
		t.Error("intOr0 不对")
	}
}

func TestFlexTruthy(t *testing.T) {
	yes := []string{`true`, `1`, `2`, `0.5`, `"true"`, `"TRUE"`, `"1"`, `"yes"`}
	no := []string{`false`, `0`, `"false"`, `"0"`, `""`, `"no"`, `null`, `{}`, `[]`}
	for _, v := range yes {
		if !decodeFlex(t, `{"a":`+v+`}`).truthy() {
			t.Errorf("%s 应为真", v)
		}
	}
	for _, v := range no {
		if decodeFlex(t, `{"a":`+v+`}`).truthy() {
			t.Errorf("%s 应为假", v)
		}
	}
	if decodeFlex(t, `{}`).truthy() {
		t.Error("缺失应为假")
	}
}

func TestFlexInSliceAndMap(t *testing.T) {
	var list []flex
	if err := json.Unmarshal([]byte(`["a", 1, null]`), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].str() != "a" || list[1].str() != "1" || list[2].kind != flexNull {
		t.Fatalf("%+v", list)
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("网易账号中心", 2); got != "网易" {
		t.Fatalf("got %q", got)
	}
	if got := truncateRunes("abc", 5); got != "abc" {
		t.Fatalf("got %q", got)
	}
	if got := truncateRunes("abcdef", 3); got != "abc" {
		t.Fatalf("got %q", got)
	}
}

func TestObjectKeysHelper(t *testing.T) {
	keys, err := objectKeys([]byte(`{"b":1,"a":{"x":2},"c":[1]}`))
	if err != nil || !slices.Equal(keys, []string{"b", "a", "c"}) {
		t.Fatalf("%v %v", keys, err)
	}
}
