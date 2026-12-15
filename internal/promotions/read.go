// Package promotions 读取一个开发者的推广记录与手机版资源中心申请资格，管理本地素材版本并预演各周排期。
// 记录会由官网、其他工具和本平台共同产生，名额按开发者的整个展示周计算。
package promotions

import (
	"context"
	"net/http"
	"sort"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/netease"
)

const WeeklyLimit = 5

type Week struct {
	netease.PromotionWeek
	Used int `json:"used"`
	// 特殊档期未核实算在哪一周时不报余量。可用名额和是否获准申请是两件事。
	Remaining *int `json:"remaining" nullable:"true"`
}

type Snapshot struct {
	AgreementRequired *bool                          `json:"agreement_required" nullable:"true"`
	ResourcePosition  bool                           `json:"resource_position"`
	WeeklyLimit       int                            `json:"weekly_limit"`
	Weeks             []Week                         `json:"weeks"`
	Applications      []netease.PromotionApplication `json:"applications"`
	Items             []netease.PromotionItem        `json:"items"`
}

// Request 每次只执行一条 GET。服务端由账号管理器取得会话和排队，诊断工具使用自己的会话与限速。
type Request func(ctx context.Context, what string, get func(*netease.Client, *netease.Session) error) error

func Read(ctx context.Context, agreement *bool, request Request) (*Snapshot, error) {
	out := &Snapshot{AgreementRequired: agreement, WeeklyLimit: WeeklyLimit, Weeks: []Week{}, Applications: []netease.PromotionApplication{}}
	var weeks []netease.PromotionWeek
	err := request(ctx, "读取推广位可申请周", func(c *netease.Client, s *netease.Session) error {
		var err error
		weeks, err = c.PromotionWeeks(ctx, s)
		return err
	})
	if err != nil {
		return nil, err
	}
	err = request(ctx, "读取推广位置", func(c *netease.Client, s *netease.Session) error {
		var err error
		out.ResourcePosition, err = c.PromotionResourcePosition(ctx, s)
		return err
	})
	if err != nil {
		return nil, err
	}
	out.Applications, err = ReadApplications(ctx, request)
	if err != nil {
		return nil, err
	}
	out.Items, err = pages(ctx, request, "推广位组件", func(c *netease.Client, s *netease.Session, start int) (netease.PromotionPage[netease.PromotionItem], error) {
		return c.PromotionItems(ctx, s, start)
	}, func(r netease.PromotionItem) string { return r.ItemID })
	if err != nil {
		return nil, err
	}
	for _, wk := range weeks {
		out.Weeks = append(out.Weeks, availability(wk, out.Applications))
	}
	return out, nil
}

// ReadApplications 在写出后独立回读两端。即使该周已关闭、候选已消失，也要能核实是否受理。
func ReadApplications(ctx context.Context, request Request) ([]netease.PromotionApplication, error) {
	records := []netease.PromotionApplication{}
	seen := make(map[string]netease.PromotionApplication)
	for _, p := range []netease.Platform{netease.PlatformPE, netease.PlatformPC} {
		apps, err := pages(ctx, request, "推广位申请记录", func(c *netease.Client, s *netease.Session, start int) (netease.PromotionPage[netease.PromotionApplication], error) {
			return c.PromotionApplications(ctx, s, p, start)
		}, func(row netease.PromotionApplication) string { return row.ID })
		if err != nil {
			return nil, err
		}
		for _, r := range apps {
			if old, ok := seen[r.ID]; ok {
				if old.Start != r.Start || old.PositionID != r.PositionID || old.ItemID != r.ItemID || old.Applied != r.Applied || old.Status != r.Status {
					return nil, incomplete("推广位申请记录")
				}
				continue
			}
			seen[r.ID] = r
			records = append(records, r)
		}
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].Applied > records[j].Applied })
	return records, nil
}

func incomplete(what string) error {
	return apperr.New(http.StatusBadGateway, "promotions_incomplete", what+"未读全或在查询期间有变化")
}

func pages[T any](ctx context.Context, request Request, what string, get func(*netease.Client, *netease.Session, int) (netease.PromotionPage[T], error), id func(T) string) ([]T, error) {
	seen := map[string]bool{}
	rows := []T{}
	var total int64
	for page := 0; page < 40; page++ {
		var result netease.PromotionPage[T]
		err := request(ctx, "读取"+what, func(c *netease.Client, s *netease.Session) error {
			var err error
			result, err = get(c, s, len(rows))
			return err
		})
		if err != nil {
			return nil, err
		}
		if page == 0 {
			total = result.Count
		}
		if result.Count != total || int64(len(rows)+len(result.Rows)) > total {
			return nil, incomplete(what)
		}
		for _, r := range result.Rows {
			key := id(r)
			if seen[key] {
				return nil, incomplete(what)
			}
			seen[key] = true
			rows = append(rows, r)
		}
		if int64(len(rows)) == total {
			return rows, nil
		}
		if len(result.Rows) == 0 {
			break
		}
	}
	return nil, incomplete(what)
}

func availability(w netease.PromotionWeek, apps []netease.PromotionApplication) Week {
	out := Week{PromotionWeek: w}
	uncertain := false
	const week = 7 * 24 * 60 * 60
	for _, r := range apps {
		// 官网对 12、13、14 号位分别按月、双周或偏移起点展示；重叠时不能直接按普通周推余量。
		end := r.Start + week
		switch r.PositionID {
		case "12":
			end = time.Unix(r.Start, 0).In(bjtime.Zone).AddDate(0, 1, 0).Unix()
		case "13":
			end = r.Start + 2*week
		}
		if end <= w.Start || r.Start >= w.Start+week {
			continue
		}
		if r.Start != w.Start || r.PositionID == "" || r.PositionID == "12" || r.PositionID == "13" || r.PositionID == "14" {
			uncertain = true
		}
		if r.Start == w.Start {
			out.Used++
		}
	}
	if !uncertain {
		left := max(0, WeeklyLimit-out.Used)
		out.Remaining = &left
	}
	return out
}
