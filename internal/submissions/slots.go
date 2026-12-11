package submissions

import (
	"arris/internal/submissions/filecheck"

	"context"
	"fmt"
	"strconv"
	"strings"
)

// Slot 是一个宣传图图位（来自网易作品表单配置 mc_consts 的 channel，见 internal/formconfig）。
type Slot struct {
	ID     int    `json:"id"`
	Title  string `json:"title"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	// Required：配置里标了必填（真机只有手机版那组带 required：3 迭代ICON、5 组件ICON、6 pos机 是 1）。新建作品提交审批时
	// 这些图位要有图（Blockers 的 required_images）。
	Required bool `json:"required"`
	// Version 是配置里这个图位规格的版本（发往网易时 channel 的每一项带上它；真机新建时用的就是它）；没有时 0。
	Version int `json:"version"`
}

// 图位配置的状态（SlotSet.Status，详情里的 slots_status）。
const (
	SlotsReady   = "ready"   // 读到了这个账号的表单配置：slots 就是这个平台的图位（可能是空的：这个平台没有图位）
	SlotsPending = "pending" // 还没读到（新加的账号、刚升级；后台读到之前不按图位查）
	SlotsFailed  = "failed"  // 读过、都没成功，还没有一份能用的配置（不按图位查）
)

// SlotSet 是一个网易账号、平台的宣传图图位和配置的状态。
type SlotSet struct {
	Status    string
	Slots     []Slot // 只在 Status 是 SlotsReady 时有意义；按编号排
	FetchedAt *int64 // 配置是什么时候读到的（Unix 秒）；没有时为 nil
}

// SlotSource 给出一个网易账号、平台的宣传图图位（formconfig.Store 实现）。
//
// 图位配置变了的时候：进门检查只在传的那一刻按当时的图位做；草稿的 blockers 和提交审批（Blockers 的 required_images、
// image_slots）按看的那一刻的配置把已经传上来的图再核一遍（复查 N6：配置读到之前传的、配置变了之前传的都在这里拦下）；
// 批准时不因为配置变了而拒、不重查——审批的人看得见图，批的是看到的那一版（见 Approve 的核对）。
type SlotSource interface {
	Slots(ctx context.Context, accountID int64, platform string) (SlotSet, error)
}

// unknownSlots 是没有接配置时的实现：总是"还没读到"。
type unknownSlots struct{}

func (unknownSlots) Slots(context.Context, int64, string) (SlotSet, error) {
	return SlotSet{Status: SlotsPending}, nil
}

func (s *Store) slotSource() SlotSource {
	if s.Slots == nil {
		return unknownSlots{}
	}
	return s.Slots
}

// SlotsFor 是详情里给前端的图位：配置还没读到、读失败时 Slots 是空数组（前端据 Status 区分"没有图位"和"还没读到"）。
func (s *Store) SlotsFor(ctx context.Context, accountID int64, platform string) (SlotSet, error) {
	set, err := s.slotSource().Slots(ctx, accountID, platform)
	if err != nil {
		return SlotSet{}, err
	}
	if set.Status != SlotsReady || set.Slots == nil {
		set.Slots = []Slot{}
	}
	if set.Status == "" {
		set.Status = SlotsPending
	}
	return set, nil
}

// findSlot 找图位 slot：known 为假时不知道这个账号、平台的图位（不查）；知道却没有这个图位时 found 为假，available 是有的
// 那些图位的编号（写进说明；最多列 maxListedSlots 个，多的写"等 N 个"）。
func (s *Store) findSlot(ctx context.Context, accountID int64, platform string, slot int) (sl Slot, known, found bool, available string, err error) {
	set, err := s.slotSource().Slots(ctx, accountID, platform)
	if err != nil || set.Status != SlotsReady {
		return Slot{}, false, false, "", err
	}
	ids := make([]string, 0, min(len(set.Slots), maxListedSlots))
	for _, x := range set.Slots {
		if x.ID == slot {
			return x, true, true, "", nil
		}
		if len(ids) < maxListedSlots {
			ids = append(ids, strconv.Itoa(x.ID))
		}
	}
	switch {
	case len(set.Slots) == 0:
		return Slot{}, true, false, "没有图位", nil
	case len(set.Slots) > maxListedSlots:
		return Slot{}, true, false, fmt.Sprintf("有的图位：%s 等 %d 个", strings.Join(ids, "、"), len(set.Slots)), nil
	}
	return Slot{}, true, false, "有的图位：" + strings.Join(ids, "、"), nil
}

// maxListedSlots：bad_slot、file_rejected 的说明里最多列几个图位编号（复查 N5）。
const maxListedSlots = 20

// noSlotText 是"没有这个图位"的说明。
func noSlotText(platform string, slot int, available string) string {
	return fmt.Sprintf("这个账号的%s没有图位 %d（%s）", platformLabel(platform), slot, available)
}

// slotLabel 是图位写进说明的样子：编号加名字。
func slotLabel(sl Slot) string { return filecheck.SlotLabel(sl.ID, sl.Title) }

func platformLabel(platform string) string {
	switch platform {
	case "pe":
		return "手机版"
	case "pc":
		return "电脑版"
	}
	return platform
}
