package promotions

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/bjtime"
)

// Draft 是一份本地素材。空字段可以先存草稿，排期只使用通过目标周检查的版本。
type Draft struct {
	Mode     string `json:"mode"`
	Feature  string `json:"feature"`
	Activity string `json:"activity"`
	Update   string `json:"update"`
	Extra    string `json:"extra"`
	// 旧库和旧客户端用 regular 区分不限周与只参加指定周。文案的回填规则与参加范围无关。
	Regular        bool       `json:"regular"`
	WeekScope      string     `json:"week_scope,omitempty"`
	ValidFrom      string     `json:"valid_from"`
	ValidUntil     string     `json:"valid_until"`
	Overrides      []WeekText `json:"overrides"`
	ImageConfirmed bool       `json:"image_confirmed"`
}

// WeekText 指定一个展示周。活动和更新分别取值，空白栏实时沿用默认文案。
type WeekText struct {
	Week     string `json:"week"`
	Activity string `json:"activity"`
	Update   string `json:"update"`
}

type Material struct {
	ComponentID int64      `json:"component_id"`
	ItemID      string     `json:"item_id"`
	Name        string     `json:"name"`
	Version     int64      `json:"version"`
	UpdatedAt   int64      `json:"updated_at"`
	Image       *ImageInfo `json:"image,omitempty"`
	Source      *ImageInfo `json:"source_image,omitempty"`
	Crop        *Crop      `json:"crop,omitempty"`
	Draft
}

type SaveInput struct {
	Version      int64  `json:"version"`
	ItemID       string `json:"item_id"`
	ImageAction  string `json:"image_action"`
	ImageVersion int64  `json:"image_version"`
	Crop         *Crop  `json:"crop,omitempty"`
	Draft
}

type MaterialSummary struct {
	ComponentID int64    `json:"component_id"`
	ItemID      string   `json:"item_id"`
	Name        string   `json:"name"`
	Version     int64    `json:"version"`
	UpdatedAt   int64    `json:"updated_at"`
	Mode        string   `json:"mode"`
	HasImage    bool     `json:"has_image"`
	ImageSHA256 string   `json:"image_sha256,omitempty" doc:"成图的 SHA-256；取缩略图时带上前 12 位（v）就能长期缓存"`
	Regular     bool     `json:"regular"`
	WeekScope   string   `json:"week_scope"`
	ValidFrom   string   `json:"valid_from"`
	ValidUntil  string   `json:"valid_until"`
	Weeks       []string `json:"weeks"`
	ReadyWeeks  []string `json:"ready_weeks"`
	BaseReady   bool     `json:"base_ready"`
	Missing     []string `json:"missing"`
}

func badInput(s string) error { return apperr.BadRequest("invalid_input", s) }
func conflict() error {
	return apperr.New(http.StatusConflict, "promotion_conflict", "资料已被修改，请重新读取后再保存")
}

func monday(s string) bool {
	d, err := bjtime.Parse(s)
	return err == nil && d.Start().Weekday() == time.Monday
}

func cleanText(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", badInput("文案编码有误")
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(strings.ReplaceAll(line, "\t", " "))
		if strings.ContainsFunc(line, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
			return "", badInput("文案含有不可见控制字符")
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	text := strings.Join(lines, "\n")
	if utf8.RuneCountInString(text) > 2000 {
		return "", badInput("每栏文案最多 2000 字")
	}
	return text, nil
}

func (d *Draft) prepare() error {
	switch d.Mode {
	case "off", "priority", "rotate":
	default:
		return badInput("请选择参与方式")
	}
	d.WeekScope = d.scope()
	switch d.WeekScope {
	case "every", "selected":
		if d.ValidFrom != "" || d.ValidUntil != "" {
			return badInput("请在日期范围中设置起止日期")
		}
		if d.WeekScope == "selected" && len(d.Overrides) == 0 {
			return badInput("请至少选择一个展示周")
		}
	case "range":
		from, err1 := bjtime.Parse(d.ValidFrom)
		to, err2 := bjtime.Parse(d.ValidUntil)
		if err1 != nil || err2 != nil || from > to {
			return badInput("适用日期需要完整，结束日期不能早于开始日期")
		}
	default:
		return badInput("请选择参加的展示周")
	}
	d.Regular = d.WeekScope != "selected"
	fields := []*string{&d.Feature, &d.Activity, &d.Update, &d.Extra}
	if len(d.Overrides) > 26 {
		return badInput("每个版本最多设置 26 个展示周")
	}
	if d.Overrides == nil {
		d.Overrides = []WeekText{}
	}
	seen := map[string]bool{}
	for i := range d.Overrides {
		w := &d.Overrides[i]
		if !monday(w.Week) {
			return badInput("展示周起点必须是北京日期的周一")
		}
		if seen[w.Week] {
			return badInput("同一个展示周只能填一份文案")
		}
		seen[w.Week] = true
		fields = append(fields, &w.Activity, &w.Update)
	}
	slices.SortFunc(d.Overrides, func(a, b WeekText) int { return strings.Compare(a.Week, b.Week) })
	for _, p := range fields {
		text, err := cleanText(*p)
		if err != nil {
			return err
		}
		*p = text
	}
	// 每周/日期范围下，没改过任何字段的记录无需另外保存。仅选几周时，日期本身也代表选择。
	if d.WeekScope != "selected" {
		d.Overrides = slices.DeleteFunc(d.Overrides, func(w WeekText) bool { return w.Activity == "" && w.Update == "" })
	}
	return nil
}

// 兼容原来的三种设置。没有选过周且没有日期的旧素材，以每周参加为默认值。
func (d Draft) scope() string {
	if d.WeekScope != "" {
		return d.WeekScope
	}
	if d.ValidFrom != "" || d.ValidUntil != "" {
		return "range"
	}
	if !d.Regular && len(d.Overrides) > 0 {
		return "selected"
	}
	return "every"
}

func (d Draft) resolved(w WeekText) WeekText {
	if strings.TrimSpace(w.Activity) == "" {
		w.Activity = d.Activity
	}
	if strings.TrimSpace(w.Update) == "" {
		w.Update = d.Update
	}
	return w
}

func (m Material) basicMissing() []string {
	out := []string{}
	if m.Image == nil {
		out = append(out, "缺宣传图")
	} else if !m.ImageConfirmed {
		out = append(out, "宣传图未确认")
	}
	if m.Feature == "" {
		out = append(out, "缺模组特色")
	}
	return out
}

func missingCopy(activity, update string) []string {
	var missing []string
	if activity == "" {
		missing = append(missing, "缺活动说明")
	}
	if update == "" {
		missing = append(missing, "缺更新说明")
	}
	return missing
}

func (m Material) summary() MaterialSummary {
	scope := m.scope()
	out := MaterialSummary{ComponentID: m.ComponentID, ItemID: m.ItemID, Name: m.Name, Version: m.Version, UpdatedAt: m.UpdatedAt,
		Mode: m.Mode, HasImage: m.Image != nil, Regular: scope != "selected", WeekScope: scope, ValidFrom: m.ValidFrom, ValidUntil: m.ValidUntil,
		Weeks: []string{}, ReadyWeeks: []string{}, Missing: m.basicMissing()}
	if m.Image != nil {
		out.ImageSHA256 = m.Image.SHA256
	}
	baseMissing := missingCopy(m.Activity, m.Update)
	out.BaseReady = len(out.Missing) == 0 && scope != "selected" && len(baseMissing) == 0
	incomplete := 0
	for _, w := range m.Overrides {
		if scope != "selected" && w.Activity == "" && w.Update == "" {
			continue
		}
		out.Weeks = append(out.Weeks, w.Week)
		week := m.resolved(w)
		if week.Activity == "" || week.Update == "" {
			incomplete++
		} else if len(out.Missing) == 0 {
			out.ReadyWeeks = append(out.ReadyWeeks, w.Week)
		}
	}
	switch {
	case scope != "selected":
		out.Missing = append(out.Missing, baseMissing...)
	case len(out.Weeks) == 0:
		out.Missing = append(out.Missing, "未选择展示周")
	case incomplete > 0:
		out.Missing = append(out.Missing, fmt.Sprintf("%d 周缺活动或更新说明", incomplete))
	}
	return out
}

// 预演、手动提交、每周自动申请共用这个取值入口。先检查范围，再逐栏合并对应周和默认文案。
func (m Material) forWeek(start bjtime.Day) (WeekText, []string) {
	week := WeekText{Week: string(start)}
	missing := m.basicMissing()
	if m.ValidFrom != "" {
		switch {
		case m.ValidUntil < string(start):
			missing = append(missing, "素材已过期")
		case m.ValidFrom > string(start.AddDays(6)):
			missing = append(missing, "素材尚未生效")
		case m.ValidFrom > string(start) || m.ValidUntil < string(start.AddDays(6)):
			missing = append(missing, "适用期未覆盖整个展示周")
		}
	}
	found := false
	for _, w := range m.Overrides {
		if w.Week == week.Week {
			week = w
			found = true
			break
		}
	}
	if !found && m.scope() == "selected" {
		return week, append(missing, "不在选定的展示周内")
	}
	week = m.resolved(week)
	return week, append(missing, missingCopy(week.Activity, week.Update)...)
}

// Rule 是预演和周排期共用的名额与时间。单独保存规则不会启用自动申请。
type Rule struct {
	Version   int64  `json:"version" minimum:"0"`
	WeeklyCap int    `json:"weekly_cap" minimum:"1" maximum:"5"`
	LeadWeeks int    `json:"lead_weeks" minimum:"2" maximum:"4"`
	Weekday   int    `json:"weekday" minimum:"1" maximum:"7"`
	RunTime   string `json:"run_time"`
}

func defaultRule() Rule {
	return Rule{WeeklyCap: WeeklyLimit, LeadWeeks: 2, Weekday: 1, RunTime: "10:00"}
}

func (r Rule) validate() error {
	if r.Version < 0 || r.WeeklyCap < 1 || r.WeeklyCap > WeeklyLimit {
		return badInput(fmt.Sprintf("每周上限为 1 到 %d", WeeklyLimit))
	}
	if r.LeadWeeks < 2 || r.LeadWeeks > 4 || r.Weekday < 1 || r.Weekday > 7 {
		return badInput("预演周次或星期不对")
	}
	if v, err := time.Parse("15:04", r.RunTime); err != nil || v.Format("15:04") != r.RunTime {
		return badInput("预演时间格式应为 HH:MM")
	}
	return nil
}
