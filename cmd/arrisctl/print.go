package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"arris/internal/client"
	"arris/internal/localpack"
)

// displayWidth 是文字在终端里占几列：中日韩文字、全角符号算 2 列，别的算 1 列（够对齐状态这一列用，不管组合字符、emoji）。
func displayWidth(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

func runeWidth(r rune) int {
	switch {
	case r < 0x1100:
		return 1
	case r <= 0x115F, // 谚文字母
		r >= 0x2E80 && r <= 0xA4CF && r != 0x303F, // 中日韩部首、标点、假名、汉字、彝文
		r >= 0xAC00 && r <= 0xD7A3,                // 谚文音节
		r >= 0xF900 && r <= 0xFAFF,                // 兼容汉字
		r >= 0xFE30 && r <= 0xFE4F,                // 竖排标点
		r >= 0xFF00 && r <= 0xFF60,                // 全角字符（含全角括号、冒号）
		r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x20000 && r <= 0x3FFFD: // 扩展区汉字
		return 2
	}
	return 1
}

// padRight 在 s 后面补空格到 w 列（按 displayWidth）。
func padRight(s string, w int) string {
	if pad := w - displayWidth(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

func stdinIsTerminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func printOptions(w io.Writer, cfg *client.FormConfig) {
	fmt.Fprintf(w, "图位（%s）\n", cfg.SlotsStatus)
	for _, s := range cfg.Slots {
		req := ""
		if s.Required {
			req = "  必填"
		}
		fmt.Fprintf(w, "  %-5d %-10s %d×%d%s\n", s.ID, s.Title, s.Width, s.Height, req)
	}
	if o := cfg.Options; o != nil {
		fmt.Fprintf(w, "选项（%s）\n", o.Status)
		ids := func(items []client.IDTitle) string {
			var p []string
			for _, it := range items {
				p = append(p, fmt.Sprintf("%d %s", it.ID, it.Title))
			}
			return strings.Join(p, "、")
		}
		fmt.Fprintf(w, "  次类别 %s\n  模组类别 %s\n  modAPI 版本 %s\n", ids(o.SubTypes), ids(o.ModSecondTypes), strings.Join(o.ModVersions, "、"))
		for _, g := range o.LabelGroups {
			fmt.Fprintf(w, "  推荐标签·%s %s\n", g.Title, ids(g.Items))
		}
		fmt.Fprintf(w, "  推荐标签合计 ≤ %d；折扣 ≤ %d，最多 %d 段\n", o.LabelLimit, o.Discount.Max, o.Discount.MaxSegments)
		tagLimit := o.TagLimit
		if tagLimit <= 0 {
			tagLimit = 3 // 老的服务端没给 tag_limit
		}
		fmt.Fprintf(w, "  模组标签最多 %d 个（多了网易只留其中几个）；默认标签表 %s\n", tagLimit, strings.Join(o.Tags, "、"))
		for _, r := range o.PriceRanks {
			fmt.Fprintf(w, "  钻石档位 %d：%d（能打折 %v，最低 %d，折后 ≥ %d）\n", r.Rank, r.Price, r.CanUseDiscount, r.MinDiscount, r.MinDiamond)
		}
		works := func(list []client.WorkOption) string {
			var p []string
			for _, it := range list {
				p = append(p, it.ItemID+" "+it.Name)
			}
			if len(p) == 0 {
				return "（没有）"
			}
			return strings.Join(p, "、")
		}
		fmt.Fprintf(w, "  前置组件（最多 %d 个）%s\n  主包 %s\n", o.PrerequisiteLimit, works(o.Prerequisites), works(o.DLCMasters))
	}
	if l := cfg.Limits; l != nil {
		fmt.Fprintf(w, "上限：%v；一份提交合计 %d 字节\n", l.Files, l.Submission)
	}
}

func printScan(w io.Writer, r *localpack.ScanReport) {
	for _, f := range r.Files {
		slot := ""
		if f.Slot != nil {
			slot = fmt.Sprintf(" 图位 %d %s", *f.Slot, f.SlotTitle)
		}
		mark := "  "
		if f.Problem != "" {
			mark = "✗ "
		}
		fmt.Fprintf(w, "%s%-12s %-30s %10d%s %s\n", mark, f.Role, f.Path, f.Size, slot, f.Problem)
	}
	const maxListed = 50
	for i, s := range r.Unclassified {
		if i == maxListed {
			fmt.Fprintf(w, "? 未归类的一共 %d 个，只列了前 %d 个（--json 看全部）\n", len(r.Unclassified), maxListed)
			break
		}
		fmt.Fprintf(w, "? 未归类     %-30s %s\n", s.Path, s.Reason)
	}
	if len(r.Packages) > 0 {
		fmt.Fprintf(w, "根目录里有几个资源包，用 --package 选一个：%s\n", strings.Join(r.Packages, "、"))
	}
	if len(r.Missing) > 0 {
		fmt.Fprintln(w, "缺："+strings.Join(r.Missing, "、"))
	}
	printQuestions(w, r.Questions)
}

func printQuestions(w io.Writer, qs []localpack.Question) {
	group := ""
	for _, q := range qs {
		if q.Group != group {
			group = q.Group
			fmt.Fprintln(w, "["+group+"]")
		}
		line := "  " + q.Label + "（" + q.Key + "）"
		if q.Reason != "" {
			line += "：" + q.Reason
		} else if q.Limit != "" {
			line += "：" + q.Limit
		}
		if len(q.Current) > 0 {
			line += "  现有 " + string(q.Current)
		}
		fmt.Fprintln(w, line)
	}
}

// progressLine 是在跑、停着的任务的速率、预计剩余时间和短状态，如"38.2 KiB/s  预计剩余 12 分 30 秒  线路较慢，已改用 128 KiB 的片"。
func progressLine(t *localpack.Task) string {
	if t.State != localpack.TaskRunning && t.State != localpack.TaskPaused {
		return ""
	}
	var p []string
	if t.RateBPS > 0 {
		p = append(p, localpack.RateText(float64(t.RateBPS)))
	}
	if t.ETASeconds > 0 {
		p = append(p, "预计剩余 "+localpack.ETAText(t.ETASeconds))
	}
	if t.Note != "" {
		p = append(p, t.Note)
	}
	return strings.Join(p, "  ")
}

func printSubmission(w io.Writer, s *client.Submission) {
	fmt.Fprintf(w, "提交 %d  %s（%s）  %s  %s  revision %d\n", s.ID, localpack.StateText(s), s.State, s.Kind, s.Title, s.Revision)
	if len(s.Blockers) > 0 {
		fmt.Fprintln(w, "还差："+strings.Join(s.Blockers, "、"))
	}
}

func printCheck(w io.Writer, r *localpack.CheckResult) {
	printSubmission(w, r.Submission)
	if b := r.Submission.Base; b != nil {
		fmt.Fprintf(w, "网易现状：%s %s\n", b.Status, b.Error)
	}
	if r.Submission.ReviewNote != "" {
		fmt.Fprintln(w, "审批意见："+r.Submission.ReviewNote)
	}
	if len(r.Send) > 0 {
		fmt.Fprintln(w, "发往网易：")
		for _, line := range r.Send {
			fmt.Fprintln(w, "  "+line)
		}
	}
	for _, f := range r.Submission.Files {
		fmt.Fprintf(w, "  文件 %d %s %s %d\n", f.ID, f.Role, f.Name, f.Size)
	}
	printQuestions(w, r.Questions)
	if r.NextStep != "" {
		fmt.Fprintln(w, "下一步："+r.NextStep)
	}
}

func printTask(w io.Writer, t *localpack.Task) {
	fmt.Fprintf(w, "任务 %s  提交 %d  %s %s\n", t.ID, t.SubmissionID, t.State, t.Error)
	if line := progressLine(t); line != "" {
		fmt.Fprintln(w, "  "+line)
	}
	for _, f := range t.Files {
		fmt.Fprintf(w, "  %-9s %-30s %d/%d  文件编号 %d %s\n", f.State, f.Path, f.Received, f.Size, f.FileID, f.Error)
	}
}
