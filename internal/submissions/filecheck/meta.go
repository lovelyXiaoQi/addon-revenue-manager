package filecheck

import (
	"encoding/json"
)

// FitZipMeta 把资源包的 meta 压到 MaxMetaBytes 以内。
func FitZipMeta(m *ZipMeta) []byte {
	for i := range m.Files {
		if p := LimitRunes(m.Files[i].Path, MaxMetaPathRunes); p != m.Files[i].Path {
			m.Files[i].Path, m.Truncated = p, true
		}
	}
	if len(m.Files) > ZipListedEntries {
		m.Files, m.Truncated = m.Files[:ZipListedEntries], true
	}
	if len(m.Manifests) > MaxManifests {
		m.Manifests, m.Truncated = m.Manifests[:MaxManifests], true
	}
	for i := range m.Manifests {
		if trimManifest(&m.Manifests[i]) {
			m.Truncated = true
		}
	}
	for {
		raw, err := json.Marshal(m)
		if err != nil {
			return []byte(`{"truncated":true}`)
		}
		if len(raw) <= MaxMetaBytes {
			return raw
		}
		m.Truncated = true
		switch {
		case len(m.Files) > 0:
			// 多出来多少，从末尾按每个路径大约占的字节数（路径加 {"path":"","size":…}, 约 24 字节）一次去掉够数的，再量一遍。
			over := len(raw) - MaxMetaBytes
			k := len(m.Files)
			for k > 0 && over > 0 {
				k--
				over -= len(m.Files[k].Path) + 24
			}
			m.Files = m.Files[:k]
		case len(m.Manifests) > 0:
			m.Manifests = m.Manifests[:len(m.Manifests)-1]
		default:
			return []byte(`{"truncated":true}`)
		}
	}
}

// trimManifest 截断 manifest 摘要的各字段，截过时返回真。
func trimManifest(m *ManifestInfo) bool {
	cut := false
	trim := func(s *string, n int) {
		if t := LimitRunes(*s, n); t != *s {
			*s, cut = t, true
		}
	}
	trim(&m.Path, MaxMetaPathRunes)
	trim(&m.Name, MaxManifestNameRunes)
	trim(&m.UUID, 64)
	if len(m.Version) > 64 {
		m.Version, cut = nil, true
	}
	if len(m.Modules) > MaxManifestModules {
		m.Modules, cut = m.Modules[:MaxManifestModules], true
	}
	for i := range m.Modules {
		trim(&m.Modules[i], 32)
	}
	return cut
}
