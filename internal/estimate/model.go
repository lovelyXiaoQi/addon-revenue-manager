package estimate

import "math/big"

// 模型的常量：生态费率的默认值、分成返还和分成比例的档位、模组激励和流水激励的档位与金额、封顶线、税。
//
// 全部取自参考实现（MCDevManager 的 ProfitUtils.kt，见 NOTICE）的模型，不是网易公布的
// 规则：网易改了规则这里不会跟着变，算出来的数会过时；真机核实过的只有"结算单的税前收益含激励收益""个人代扣的税与下面的
// 税公式对得上"两条。改这里要同时改 model_test.go 里各档边界的测试。

// DefaultEcoPPM 是反推不出来时用的生态费率：30%（百万分之）。
const DefaultEcoPPM = 300_000

// PPM 是费率、比例的分母：百万分之。
const PPM = 1_000_000

// CapDiamonds：账号本期总流水 S 到这个数（含）以上，没有模组激励和流水激励（分成返还在这之前早就是 0）。
const CapDiamonds = 50_000_000

// MaxPerTier：模组激励每一档最多几件作品；多出来的按流水从高到低依次降一档。
const MaxPerTier = 3

// MinProjectDays：本期有完整流水的天数不到这么多天时不外推总流水（见 Project）。
const MinProjectDays = 3

// MinDerivedPPM、MaxDerivedPPM：反推出来的生态费率只在 15%～50%（含两端）之间才算合理、才拿来用（真机今年反推出来的在
// 31%～36%）；之外的按 out_of_range，接着往前找或退回 DefaultEcoPPM。这条是平台自己定的，不是参考实现的。
const (
	MinDerivedPPM = 150_000
	MaxDerivedPPM = 500_000
)

// UnusableStatuses 是不拿来反推的结算单状态：结算失败、结算信息待更正（金额可能还要改）。别的状态（init、applying、
// pay_success、pay_fail、不认识的）照用。
var UnusableStatuses = map[string]bool{"fail": true, "need_modify": true}

// step 是一档：小于 below 时取 value（百万分之，或分）。
type step struct {
	below int64
	value int64
}

// pick 在 steps 里找第一档 below > v 的，都不是时取 rest。
func pick(steps []step, v, rest int64) int64 {
	for _, s := range steps {
		if v < s.below {
			return s.value
		}
	}
	return rest
}

// rebateSteps 是按账号总流水 S（钻石）的分成返还比例 r：不到 10 万 50%，不到 30 万 30%，不到 50 万 20%，不到 100 万 10%，以上 0。
var rebateSteps = []step{{100_000, 500_000}, {300_000, 300_000}, {500_000, 200_000}, {1_000_000, 100_000}}

// shareSteps 是按单件作品本期流水 D（钻石）的开发者分成比例 s：不到 100 万 50%，不到 1000 万 52.5%，以上 55%。
var shareSteps = []step{{1_000_000, 500_000}, {10_000_000, 525_000}}

const shareTop = 550_000

// tierSteps 是按单件作品本期流水 D（钻石）的模组激励档位：不到 10 万 0，不到 50 万 1，不到 100 万 2，不到 300 万 3，不到 500 万 4，
// 不到 5000 万 5，以上 0。
var tierSteps = []step{{100_000, 0}, {500_000, 1}, {1_000_000, 2}, {3_000_000, 3}, {5_000_000, 4}, {50_000_000, 5}}

// tierFen 是各档的模组激励（分）：0、100、500、1000、3000、5000 元。
var tierFen = [6]int64{0, 10_000, 50_000, 100_000, 300_000, 500_000}

// flowIncentiveSteps 是按账号总流水 S（钻石）的流水激励（分）：不到 100 万 0，不到 500 万 200 元，不到 1000 万 1000 元，以上 0
// （参考实现的代码如此）。
var flowIncentiveSteps = []step{{1_000_000, 0}, {5_000_000, 20_000}, {10_000_000, 100_000}}

// 税（参考实现的劳务报酬公式，只有 20% 一档，不加 30%、40% 两档）：税前不到 800 元不扣；不到 4000 元扣超出 800 元部分的 20%；
// 以上扣税前的 16%（80% × 20%）。只有个人代扣代缴（individual_withhold）的账号估税。
const (
	taxFreeFen      = 80_000
	taxFlatFen      = 400_000
	PayTypeWithhold = "individual_withhold"
)

var (
	taxLowRate  = big.NewRat(1, 5)
	taxHighRate = big.NewRat(4, 25)
)
