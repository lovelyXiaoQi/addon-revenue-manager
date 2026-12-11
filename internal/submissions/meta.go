package submissions

import (
	"arris/internal/submissions/filecheck"

	"encoding/json"
	"unicode/utf8"
)

// 文件的 meta 有上限 MaxMetaBytes（评审 M1）：资源包的清单摘要最大，列的路径数、每个路径、manifest 的各字段都截断，
// 加起来还超就从末尾往前去掉路径、再去掉 manifest，截过就标 truncated: true（entries 总是真实的条目数）。
// 库里已有的行（上限加上之前写进去的）读出来时也按这个上限给，不原样吐出去。

// fitZipMeta 把资源包的 meta 压到 MaxMetaBytes 以内（在 filecheck，进门检查时就做）。
var fitZipMeta = filecheck.FitZipMeta

// capMeta 是读出来给出去的 meta：不超过 MaxMetaBytes 的原样给；超了的（上限之前写进库的）资源包摘要按上限截断，认不出
// 的只给 {"truncated":true}。
func capMeta(raw []byte) []byte {
	if len(raw) <= MaxMetaBytes && utf8.Valid(raw) {
		return raw
	}
	var m zipMeta
	if json.Unmarshal(raw, &m) == nil && m.Entries > 0 {
		if m.Files == nil {
			m.Files = []zipFile{}
		}
		if m.Manifests == nil {
			m.Manifests = []manifestInfo{}
		}
		m.Truncated = true
		return fitZipMeta(&m)
	}
	return []byte(`{"truncated":true}`)
}
