package localpack

import (
	"encoding/json"
	"strings"
	"testing"

	"arris/internal/client"
)

// 模组标签的问题写明上限：服务端给了 tag_limit 按它，老的服务端没给（0）按 3。
func TestTagsQuestionLimit(t *testing.T) {
	for limit, want := range map[int]string{5: "最多 5 个", 0: "最多 3 个"} {
		cfg := &client.FormConfig{Options: &client.FormOptions{Supported: true, TagLimit: limit}}
		var tags *Question
		qs := Questions(cfg, map[string]json.RawMessage{}, nil, nil, "new")
		for i := range qs {
			if qs[i].Key == "tags" {
				tags = &qs[i]
			}
		}
		if tags == nil || !strings.Contains(tags.Limit, want) {
			t.Fatalf("tag_limit %d：%+v", limit, tags)
		}
	}
}
