package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"arris/internal/bjtime"
	"arris/internal/netease"
	"arris/internal/promotions"
)

func (a *app) promotions(ctx context.Context, in *input, maxRequests int, dataDir string) int {
	client, pacer := a.pacedClient(maxRequests)
	report := func(s string) int {
		return a.saveReport(fmt.Sprintf("%s\n请求 %d 次，全部为 GET。\n", s, pacer.count()), dataDir, "promotions")
	}
	step := "核对登录状态"
	info, err := client.UserInfo(ctx, in.session)
	var snap *promotions.Snapshot
	if err == nil && info.UserID == "" {
		return report("网易没有返回账号身份，已停止。")
	}
	if err == nil {
		snap, err = promotions.Read(ctx, info.PromotionAgreement, func(ctx context.Context, what string, get func(*netease.Client, *netease.Session) error) error {
			step = what
			return get(client, in.session)
		})
	}
	if err != nil {
		switch {
		case errors.Is(err, netease.ErrNotLoggedIn):
			return report("网易登录已失效。")
		case pacer.hit:
			return report("请求数已到上限，未读全。")
		default:
			return report(step + "失败，未读全。")
		}
	}
	// 只核实申请页配置是否能读懂。即便没有近期记录，也只读取提示模板，不取上传凭证。
	summary := promotionSummary(snap)
	gate, err := client.PromotionGate(ctx, in.session)
	if err != nil {
		return report(summary + "\n手机版账号限制未能核实。")
	}
	if gate.Limited {
		summary += "\n账号的手机版推广申请受限。"
	} else {
		summary += "\n未发现手机版账号申请限制。"
	}
	tip, err := client.PromotionApplyTip(ctx, in.session)
	if err != nil || tip == "" {
		return report(summary + "\n近期申请提示模板未能核实。")
	}
	return report(summary + "\n近期申请提示模板可读取。")
}

// 只写受控的文字和计数，连网易返回的错误消息和拒绝原文也不写。
func promotionSummary(s *promotions.Snapshot) string {
	var b strings.Builder
	pe, blocked, resource := 0, 0, 0
	status := map[string]int{}
	for _, app := range s.Applications {
		if app.Platform == netease.PlatformPE {
			pe++
			if app.PositionID == "6" {
				resource++
			}
		}
		switch app.Status {
		case "init", "reviewing_1", "reviewing_2", "reviewing", "accept", "to_modify", "unselected", "reject", "ready", "auto_offline", "force_offline", "cancel":
			status[app.Status]++
		default:
			status["未知"]++
		}
	}
	for _, r := range s.Items {
		if r.RejectReason != "" {
			blocked++
		}
	}
	yn := func(v *bool) string {
		if v == nil {
			return "未知"
		}
		if *v {
			return "是"
		}
		return "否"
	}
	fmt.Fprintf(&b, "需确认协议 %s，资源中心申请位 %s。\n", yn(s.AgreementRequired), yn(&s.ResourcePosition))
	fmt.Fprintf(&b, "申请记录　手机版 %d，电脑版 %d。手机版资源中心 %d 条。\n", pe, len(s.Applications)-pe, resource)
	counts := make([]string, 0, len(status))
	for name, count := range status {
		counts = append(counts, fmt.Sprintf("%s %d", name, count))
	}
	if len(counts) > 0 {
		sort.Strings(counts)
		fmt.Fprintf(&b, "申请状态　%s。\n", strings.Join(counts, "，"))
	}
	fmt.Fprintf(&b, "手机版推广组件 %d 件，其中受限 %d 件。\n", len(s.Items), blocked)
	for _, wk := range s.Weeks {
		remaining := "待核实"
		if wk.Remaining != nil {
			remaining = fmt.Sprint(*wk.Remaining)
		}
		fmt.Fprintf(&b, "%s　允许申请 %s，近期记录 %s，已申请 %d，预计剩余 %s。\n", bjtime.Of(time.Unix(wk.Start, 0)), yn(&wk.Permit), yn(wk.Recent), wk.Used, remaining)
	}
	return strings.TrimSpace(b.String())
}
