package notify

import (
	"sort"
	"sync"
)

// 兜底接住的程序错误连续出现时要看得见：每一处兜底（guard 的 where）各记连续接住了几次 panic，成功跑完一次就清零。
// 连续 faultsToReport 次以上的，每一轮对照时算成一件 program_fault（状态型：开始时发一次、每日汇总里列出、排着的通知里
// 看得到），也由 Faults 交给总览的待处理事项。只在内存里：服务重启后从零数起（这时说不准好没好，所以不发恢复）。
//
// 对照本身（"对照数据"）一直 panic 时，这件事记不进库、发不出去，只有日志里的 ERROR。

// faultsToReport：同一处兜底连续接住这么多次 panic 才算。
const faultsToReport = 3

// Fault 是一处后台处理连续出的程序错误。
type Fault struct {
	Where string // 哪一处（如"读网易：看站内消息"）
	Count int    // 连续几次
	Since int64  // 这一串的第一次（Unix 秒）
}

type faultTracker struct {
	mu   sync.Mutex
	runs map[string]Fault
}

// note 记下 where 这一处的一次结果。
func (f *faultTracker) note(where string, ok bool, now int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ok {
		delete(f.runs, where)
		return
	}
	if f.runs == nil {
		f.runs = map[string]Fault{}
	}
	r, seen := f.runs[where]
	if !seen {
		r = Fault{Where: where, Since: now}
	}
	r.Count++
	f.runs[where] = r
}

// list 返回连续至少 min 次的，按第一次的先后、再按哪一处排。
func (f *faultTracker) list(min int) []Fault {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Fault
	for _, r := range f.runs {
		if r.Count >= min {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Since != out[j].Since {
			return out[i].Since < out[j].Since
		}
		return out[i].Where < out[j].Where
	})
	return out
}

// Faults 返回现在连续出了 faultsToReport 次以上程序错误的后台处理（给总览的待处理事项用）。
func (s *Service) Faults() []Fault { return s.faults.list(faultsToReport) }
