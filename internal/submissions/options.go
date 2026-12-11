package submissions

import (
	"context"
	"slices"
	"strconv"
	"strings"
)

// 资料表单的选项：来自网易的公开配置（mc_consts、定价设置、默认标签表，internal/formconfig 存着、解析），按账号给。这一版只管
// 手机版的 add-ons（pri_type 2）：别的平台、别的主类别 supported 为假，不给选项、不查规则（资料里不认识的键照旧保留）。

// AddonsPriType 是手机版 add-ons 的主类别（pri_type）：这一版唯一支持的。
const AddonsPriType = 2

// OptionSource 给出一个网易账号的资料表单选项（formconfig.Store 实现）。
type OptionSource interface {
	FormOptions(ctx context.Context, accountID int64) (FormOptions, error)
}

// IDTitle 是一个编号加名字的选项（次类别、模组类别、推荐标签）。
type IDTitle struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}

// LabelGroup 是推荐标签的一组（label_type 的一个键）：1 玩法、2 主题。
type LabelGroup struct {
	Group int       `json:"group" doc:"组：1 玩法、2 主题（mc_consts.label_type 的键）"`
	Title string    `json:"title" doc:"组的名字（平台起的：网易的配置里没有）"`
	Items []IDTitle `json:"items"`
}

// PriceTypeOption 是一种定价方式。
type PriceTypeOption struct {
	ID    string `json:"id" enum:"free,diamond"`
	Title string `json:"title"`
}

// PriceRankOption 是一个钻石定价档位。
type PriceRankOption struct {
	Rank           int   `json:"rank" doc:"档位：定价设置里原数组的下标，就是资料里的 price_rank"`
	Price          int64 `json:"price" doc:"这一档的价格（钻石），资料里的 price 要等于它"`
	MinDiamond     int64 `json:"min_diamond" doc:"打折后最低多少钻石"`
	CanUseDiscount bool  `json:"can_use_discount" doc:"这一档能不能打折"`
	MinDiscount    int64 `json:"min_discount" doc:"最低折扣（百分数，100 是不打折）"`
}

// FormOptions 是详情里的 options：一个账号的资料表单选项，加上这份提交支不支持。配置不是 ready 时各列表是空的。
type FormOptions struct {
	Status         string       `json:"status" enum:"ready,pending,failed" doc:"同 slots_status：ready 三样配置（mc_consts、定价设置、默认标签表）都读到了；pending 还没读齐；failed 读失败过、还没有能用的"`
	FetchedAt      *int64       `json:"fetched_at" doc:"配置是什么时候读到的（Unix 秒）；没有时 null"`
	Supported      bool         `json:"supported" doc:"这份提交的平台、主类别这一版支不支持（手机版 add-ons 为真）；为假时平台不提供选项、不查资料的值"`
	SubTypes       []IDTitle    `json:"sub_types" doc:"次类别（sub_type.pe[\"2\"]，不含只有 VIP 能选的），原样的先后"`
	ModSecondTypes []IDTitle    `json:"mod_second_types" doc:"模组类别（mod_second_type[\"2\"]），原样的先后"`
	ModVersions    []string     `json:"mod_versions" doc:"modAPI 版本，新的在前（按版本号的数值比：3.10 在 3.9 之前；认不出的排最后，保持原来的先后）"`
	LabelGroups    []LabelGroup `json:"label_groups" doc:"推荐标签，按组号排：每组至少选 1 个，合计不超过 label_limit"`
	// LabelLimit：item_tag_limit 已证实管模组标签（tags，见 TagLimit）；推荐标签的上限是不是它没有单独证实（真机上推荐标签发 3 个、
	// 读回 3 个，没有反例），先照旧取它。
	LabelLimit int               `json:"label_limit" doc:"推荐标签合计最多几个（item_tag_limit）；0 是配置里没有"`
	Tags       []string          `json:"tags" doc:"默认标签表（item-tag），原样的先后；资料的 tags 可以选这些，也可以自己写"`
	TagLimit   int               `json:"tag_limit" doc:"模组标签（资料的 tags）最多几个：表单配置的 item_tag_limit，读不到时 3。超了保存不拦，提交审批、发送前挡（blocker tags）——网易收下多的不报错、只留其中几个"`
	PriceTypes []PriceTypeOption `json:"price_types" doc:"定价方式：只给 free、diamond"`
	PriceRanks []PriceRankOption `json:"price_ranks" doc:"钻石定价的档位，按 price 升序"`
	// PriceAdjustTip 是定价设置里 adjust_price_tip 的原文（HTML）：只给作品操作的改价预览用，不在提交的接口里给出（b114）。
	PriceAdjustTip string `json:"-"`
	// Discount 是折扣的全局限制：不来自网易的配置，由 OptionsFor 填（配置没读到时也给）。
	Discount DiscountLimits `json:"discount" doc:"限时折扣（资料的 discount）的全局限制；每档能不能打折、最低折扣、折后最低价在 price_ranks 里"`
	// PC 是同步生成电脑版那一块（pc.go）；不是手机版 add-ons 的提交没有。
	PC *PCOptions `json:"pc,omitempty" doc:"同步生成电脑版：电脑版的次类别、标签、图位，这份提交能不能开、开了能不能关；不是手机版 add-ons 的提交没有这个键"`
	// 前置组件与主包 / 副包（dlc.go）：候选出自平台定时读的作品列表，不来自网易的配置，由 OptionsFor 填（配置没读到时也给）。
	Prerequisites     []WorkOption `json:"prerequisites" doc:"能选的前置组件（资料的 prerequisite_item_ids）：同一个网易账号、手机版、pri_type 9（前置模组）、在架的作品，按名字排"`
	DLCMasters        []WorkOption `json:"dlc_masters" doc:"能选的主包（资料的 dlc_master）：同一个网易账号、手机版、pri_type 2（add-ons）、在架的作品，不含这份提交自己的作品，按名字排"`
	PrerequisiteLimit int          `json:"prerequisite_limit" doc:"前置组件最多几个（这一版 1）"`
}

// emptyOptions 是没有可用配置时的选项（各列表是空数组）。
func emptyOptions(status string) FormOptions {
	return FormOptions{Status: status, TagLimit: DefaultTagLimit, SubTypes: []IDTitle{}, ModSecondTypes: []IDTitle{}, ModVersions: []string{},
		LabelGroups: []LabelGroup{}, Tags: []string{}, PriceTypes: []PriceTypeOption{}, PriceRanks: []PriceRankOption{}, PC: emptyPCOptions(status),
		Prerequisites: []WorkOption{}, DLCMasters: []WorkOption{}, PrerequisiteLimit: MaxPrerequisites}
}

// EmptyOptions 是给 OptionSource 的实现用的：没有可用配置时的选项。
func EmptyOptions(status string) FormOptions { return emptyOptions(status) }

// DefaultTagLimit：表单配置里读不到 item_tag_limit 时模组标签最多几个（真机 2026-12-10：配置里是 3；发了 5 个，网易不报错、
// 只留了 3 个，留的不是前三个）。
const DefaultTagLimit = 3

// tagLimitOf 是选项里的模组标签上限（没有时 DefaultTagLimit）。
func tagLimitOf(o FormOptions) int {
	if o.Status == SlotsReady && o.TagLimit > 0 {
		return o.TagLimit
	}
	return DefaultTagLimit
}

// LabelGroupTitle 是推荐标签的组名（参考实现的叫法）。
func LabelGroupTitle(group int) string {
	switch group {
	case 1:
		return "玩法"
	case 2:
		return "主题"
	}
	return ""
}

// unknownOptions 是没有接配置时的实现：总是"还没读到"。
type unknownOptions struct{}

func (unknownOptions) FormOptions(context.Context, int64) (FormOptions, error) {
	return emptyOptions(SlotsPending), nil
}

func (s *Store) optionSource() OptionSource {
	if s.Forms == nil {
		return unknownOptions{}
	}
	return s.Forms
}

// supported：这份提交这一版支不支持——手机版，资料里的主类别是 add-ons（没填的也算：新建的草稿默认就是它，更新的会从
// 网易的现状预填）。
func supported(sub *Submission) bool { return supportedForm(sub.Platform, sub.Form) }

// supportedForm 是 supported 按平台和一份资料的说法（保存时资料还没存进提交）。
func supportedForm(platform string, f Form) bool {
	if platform != "pe" {
		return false
	}
	pt, ok := f.integer(FieldPriType)
	return !ok || pt == AddonsPriType
}

// OptionsFor 是详情里的 options：这个账号的选项，加上这份提交支不支持（不支持时各列表照样给，前端按 supported 决定画不画）。
func (s *Store) OptionsFor(ctx context.Context, sub *Submission) (FormOptions, error) {
	o, err := s.optionSource().FormOptions(ctx, sub.AccountID)
	if err != nil {
		return FormOptions{}, err
	}
	if o.Status == "" {
		o.Status = SlotsPending
	}
	if o.Status != SlotsReady {
		at := o.FetchedAt
		o = emptyOptions(o.Status)
		o.FetchedAt = at
	}
	o.Supported = supported(sub)
	o.Discount = discountLimits(s.now())
	o.ModVersions = newestFirst(o.ModVersions)
	var base *baseState
	if sub.Kind == KindUpdate {
		states, err := baseStates(ctx, s.DB, []int64{sub.ID})
		if err != nil {
			return FormOptions{}, err
		}
		if st, ok := states[sub.ID]; ok {
			base = &st
		}
	}
	o.PC = pcFor(o, sub, base)
	prereqs, masters, err := workCandidates(ctx, s.DB, sub.AccountID)
	if err != nil {
		return FormOptions{}, err
	}
	o.Prerequisites, o.DLCMasters, o.PrerequisiteLimit = prereqs, withoutItem(masters, sub.ItemID), MaxPrerequisites
	return o, nil
}

// newestFirst 把 modAPI 版本排成新的在前（负责人：最新的在最上面）：按点分的数字比（"3.10" 在 "3.9" 之前），认不出的（有不是
// 数字的段）排最后、保持原来的相对先后。返回新的切片，不动配置里的那份。只改给出去的顺序，"在不在选项里"的校验不受影响。
func newestFirst(list []string) []string {
	out := slices.Clone(list)
	parse := func(v string) ([]int, bool) {
		var nums []int
		for _, p := range strings.Split(v, ".") {
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 {
				return nil, false
			}
			nums = append(nums, n)
		}
		return nums, len(nums) > 0
	}
	slices.SortStableFunc(out, func(a, b string) int {
		na, okA := parse(a)
		nb, okB := parse(b)
		switch {
		case okA && !okB:
			return -1
		case !okA && okB:
			return 1
		case !okA && !okB:
			return 0
		}
		return -slices.Compare(na, nb)
	})
	return out
}

// tagTable 是账号的默认标签表（配置不是 ready 时为 nil）：规整资料时定新加的标签的 source。
func (s *Store) tagTable(ctx context.Context, accountID int64) (map[string]bool, error) {
	o, err := s.optionSource().FormOptions(ctx, accountID)
	if err != nil || o.Status != SlotsReady {
		return nil, err
	}
	return setOf(o.Tags), nil
}
