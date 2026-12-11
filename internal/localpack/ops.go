package localpack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"arris/internal/client"
)

// 每个命令的实现：输入输出都是结构体，命令行（cmd/arrisctl）只解析参数和打印；以后 MCP 那层直接调这些函数。

// WhoamiResult 是 whoami：平台地址、本人、令牌（只有前缀）、范围、到期、客户端版本。
type WhoamiResult struct {
	URL           string   `json:"url"`
	DisplayName   string   `json:"display_name"`
	Username      string   `json:"username"`
	TokenName     string   `json:"token_name"`
	TokenPrefix   string   `json:"token_prefix"`
	Scopes        []string `json:"scopes"`
	ExpiresAt     int64    `json:"expires_at"`
	ServerVersion string   `json:"server_version"`
	ClientVersion string   `json:"client_version"`
}

// Whoami 用 token-info 核对令牌。
func Whoami(ctx context.Context, c *client.Client, clientVersion string) (*WhoamiResult, error) {
	ti, err := c.TokenInfo(ctx)
	if err != nil {
		return nil, err
	}
	return &WhoamiResult{URL: c.BaseURL(), DisplayName: ti.DisplayName, Username: ti.Username, TokenName: ti.Name, TokenPrefix: ti.Prefix,
		Scopes: ti.EffectiveScopes, ExpiresAt: ti.ExpiresAt, ServerVersion: ti.ServerVersion, ClientVersion: clientVersion}, nil
}

// ScanParams 是 scan 的参数：素材目录；给了账号、平台时先读表单配置（图位）再扫。
type ScanParams struct {
	Dir       string `json:"dir"`
	AccountID int64  `json:"account_id,omitempty"`
	Platform  string `json:"platform,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Package   string `json:"package,omitempty"`
	SyncPC    *bool  `json:"sync_pc,omitempty"` // 同步生成电脑版：不给时看清单 arris.json 的 fields.sync_pc
}

// ScanReport 是 scan 的结果：认出来的文件、不合格的、缺的、清单里已有的资料、还要问人的项。
type ScanReport struct {
	*ScanResult
	Manifest  *Manifest  `json:"manifest"`
	Questions []Question `json:"questions"`
}

// ScanFolder 扫素材目录（c 为 nil 或没给账号时不读表单配置，不按图位查）。
func ScanFolder(ctx context.Context, c *client.Client, p ScanParams) (*ScanReport, error) {
	m, err := LoadManifest(p.Dir)
	if err != nil {
		return nil, err
	}
	kind := cmpText(p.Kind, cmpText(m.Kind, "new"))
	var cfg *client.FormConfig
	opt := ScanOptions{Package: p.Package, Kind: kind}
	if c != nil && p.AccountID > 0 && p.Platform != "" {
		if cfg, err = c.FormConfig(ctx, p.AccountID, p.Platform, kind); err != nil {
			return nil, err
		}
		opt.Slots, opt.SlotsKnown = cfg.Slots, cfg.SlotsStatus == "ready"
		if cfg.Options != nil && cfg.Options.PC != nil {
			opt.PCSlots = cfg.Options.PC.Slots
		}
	}
	opt.SyncPC = string(m.Fields["sync_pc"]) == "true"
	if p.SyncPC != nil {
		opt.SyncPC = *p.SyncPC
	}
	res, err := Scan(p.Dir, opt)
	if err != nil {
		return nil, err
	}
	qs := Questions(cfg, m.Fields, nil, nil, kind)
	folderDefaults(qs, res.Files)
	return &ScanReport{ScanResult: res, Manifest: m, Questions: qs}, nil
}

// folderDefaults：素材目录里找到的电脑版简介、介绍文件当这两项的现有值（清单里没写时），写成 set 认的 @文件。
func folderDefaults(qs []Question, files []ScanFile) {
	found := map[string]string{}
	for _, f := range files {
		switch {
		case f.Problem != "":
		case f.Role == RolePCBrief:
			found["pc_brief"] = "@" + f.Path
		case f.Role == RolePCIntro:
			found["pc_info"] = "@" + f.Path
		}
	}
	for i := range qs {
		if p, ok := found[qs[i].Key]; ok && len(qs[i].Current) == 0 {
			qs[i].Current, _ = json.Marshal(p)
		}
	}
}

// CreateParams 是 draft：账号（编号或名字）、平台、新建 / 更新；更新时 Listing 是作品编号或上架项编号。
type CreateParams struct {
	Account  string `json:"account"`
	Platform string `json:"platform"`
	Kind     string `json:"kind"`
	Listing  string `json:"listing,omitempty"`
}

// CreateDraft 按名字或编号找到账号（和更新的上架项）再建草稿。
func CreateDraft(ctx context.Context, c *client.Client, p CreateParams) (*client.Submission, error) {
	t, err := c.Targets(ctx)
	if err != nil {
		return nil, err
	}
	in := client.CreateInput{Kind: p.Kind, Platform: p.Platform}
	for _, a := range t.Accounts {
		if a.Label == p.Account || strconv.FormatInt(a.ID, 10) == p.Account {
			in.AccountID = a.ID
		}
	}
	if in.AccountID == 0 {
		return nil, fmt.Errorf("没有账号 %q（arrisctl targets 看能选的）", p.Account)
	}
	if p.Kind == "update" {
		for _, l := range t.Listings {
			if l.AccountID == in.AccountID && l.Platform == p.Platform && (l.ItemID == p.Listing || strconv.FormatInt(l.ID, 10) == p.Listing) {
				id := l.ID
				in.ListingID = &id
			}
		}
		if in.ListingID == nil {
			return nil, fmt.Errorf("这个账号、平台下没有能更新的作品 %q", p.Listing)
		}
	}
	return c.Create(ctx, in)
}

// SetParams 是 set 的参数：要改的键值（值是 JSON 时按 JSON，否则当文字；price 写 free 或 diamond:<档位>；discount 写人话；
// info、pc_info 写 @简介.md 时从素材目录读 Markdown 转 HTML，图片要先传成详情插图；pc_brief 写 @简介-电脑版.txt 时按纯文本读）。
// 纯文本键（textKeys）的 \r\n、\r 规整成 \n，从文件读的再去掉首尾空白。
type SetParams struct {
	Fields map[string]string `json:"fields"`
	Dir    string            `json:"dir,omitempty"`
}

// SetFields 改资料：先读详情拿 revision，revision_conflict 时重读一次再试（只一次）。
func SetFields(ctx context.Context, c *client.Client, id int64, p SetParams) (*client.Submission, error) {
	r, err := SetFieldsChecked(ctx, c, id, p)
	if err != nil {
		return nil, err
	}
	return r.Submission, nil
}

// SetResult 是 set 的结果：改好之后的提交，和本地发现的提示（模组标签超过上限这类平台保存不拦、提交审批前才挡的）。
type SetResult struct {
	Submission *client.Submission `json:"submission"`
	Warnings   []string           `json:"warnings,omitempty"`
}

// SetFieldsChecked 同 SetFields，另外按这份提交的选项在本地查要写的值，给出提示（照样写）。
func SetFieldsChecked(ctx context.Context, c *client.Client, id int64, p SetParams) (*SetResult, error) {
	sub, err := c.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	form, err := buildForm(sub, p)
	if err != nil {
		return nil, err
	}
	var warnings []string
	if w := TagWarning(form["tags"], sub.Options); w != "" {
		warnings = append(warnings, w)
	}
	out, err := c.UpdateForm(ctx, id, sub.Revision, form)
	if client.IsCode(err, "revision_conflict") {
		if sub, err = c.Get(ctx, id); err != nil {
			return nil, err
		}
		out, err = c.UpdateForm(ctx, id, sub.Revision, form)
	}
	if err != nil {
		return nil, err
	}
	return &SetResult{Submission: out, Warnings: warnings}, nil
}

func buildForm(sub *client.Submission, p SetParams) (map[string]json.RawMessage, error) {
	form := map[string]json.RawMessage{}
	for k, v := range p.Fields {
		switch {
		case k == "discount":
			segs, err := ParseDiscount(v)
			if err != nil {
				return nil, err
			}
			form[k] = DiscountForm(segs)
		case k == "price":
			if err := setPrice(form, sub, v); err != nil {
				return nil, err
			}
		case k == "pc_brief" && strings.HasPrefix(v, "@"):
			text, err := ReadText(p.Dir, strings.TrimPrefix(v, "@"))
			if err != nil {
				return nil, err
			}
			form[k], _ = json.Marshal(strings.TrimSpace(plainText(text)))
		case textKeys[k] && v != "null":
			form[k], _ = json.Marshal(plainText(v))
		case k == "prerequisite_item_ids" && v != "null" && !strings.HasPrefix(strings.TrimSpace(v), "["):
			// 作品编号，几个用逗号分开（不当 JSON 数字：19 位的编号超出数字能精确表示的范围）。
			ids := []string{}
			for _, id := range strings.Split(v, ",") {
				if id = strings.TrimSpace(id); id != "" {
					ids = append(ids, id)
				}
			}
			form[k], _ = json.Marshal(ids)
		case (k == "info" || k == "pc_info") && strings.HasPrefix(v, "@"):
			md, err := ReadText(p.Dir, strings.TrimPrefix(v, "@"))
			if err != nil {
				return nil, err
			}
			html, missing := MarkdownToHTML(md, func(ref string) (int64, bool) { return detailImageID(sub, p.Dir, ref) })
			if len(missing) > 0 {
				return nil, fmt.Errorf("详情里的图还没传成详情插图：%s（先 push 详情图）", strings.Join(missing, "、"))
			}
			form[k], _ = json.Marshal(html)
		case v == "null":
			form[k] = json.RawMessage("null")
		case json.Valid([]byte(v)) && k != "item_name" && k != "update_summary" && k != "mod_version" && k != "review_note" &&
			k != "pc_item_name" && k != "pc_brief" && k != "dlc_master" && k != "dlc_type":
			form[k] = json.RawMessage(v)
		default:
			form[k], _ = json.Marshal(v)
		}
	}
	return form, nil
}

// textKeys 是纯文本的键：值一律当文字（不按 JSON），换行规整成 \n。
var textKeys = map[string]bool{"update_summary": true, "review_note": true, "pc_brief": true}

// plainText 把 \r\n、\r 换成 \n（Windows 上的文本、粘贴进来的）。
func plainText(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// setPrice：free → 免费（价格 0、不带档位）；diamond:<档位> → 钻石，价格取这一档的。
func setPrice(form map[string]json.RawMessage, sub *client.Submission, v string) error {
	if v == "free" {
		form["price_type"], form["price"], form["price_rank"] = json.RawMessage(`"free"`), json.RawMessage("0"), json.RawMessage("null")
		return nil
	}
	rank, err := strconv.Atoi(strings.TrimPrefix(v, "diamond:"))
	if !strings.HasPrefix(v, "diamond:") || err != nil {
		return errors.New("price 写 free 或 diamond:<档位>")
	}
	if sub.Options != nil {
		for _, r := range sub.Options.PriceRanks {
			if r.Rank == rank {
				form["price_type"], form["price_rank"] = json.RawMessage(`"diamond"`), json.RawMessage(strconv.Itoa(rank))
				form["price"] = json.RawMessage(strconv.FormatInt(r.Price, 10))
				return nil
			}
		}
	}
	return fmt.Errorf("没有档位 %d（arrisctl options 看档位）", rank)
}

// detailImageID：Markdown 里的图（素材目录里的路径）已经传成这份提交的详情插图时，给出文件编号（按 SHA-256 对）。
func detailImageID(sub *client.Submission, dir, ref string) (int64, bool) {
	data, err := ReadFile(dir, ref, 10<<20)
	if err != nil {
		return 0, false
	}
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])
	for _, f := range sub.Files {
		if f.Role == "detail_image" && f.SHA256 == want {
			return f.ID, true
		}
	}
	return 0, false
}

// CheckResult 是 status：提交、还要问人的项（只在草稿、已退回时有）、状态的人话、发往网易的进度（几行）、下一步是谁的事。
type CheckResult struct {
	Submission *client.Submission `json:"submission"`
	Questions  []Question         `json:"questions"`
	StateText  string             `json:"state_text"`
	Send       []string           `json:"send_summary,omitempty"`
	NextStep   string             `json:"next_step,omitempty"`
}

// Check 读提交的现状（不替人等网易现状）。提交审批之后（待审批、已批准、发往网易的各状态、已撤销）资料改不了，不列要问人的项。
func Check(ctx context.Context, c *client.Client, id int64) (*CheckResult, error) {
	sub, err := c.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	qs := []Question{}
	if sub.State == "draft" || sub.State == "returned" {
		cfg := &client.FormConfig{Options: sub.Options, Slots: sub.Slots, SlotsStatus: sub.SlotsStatus}
		qs = Questions(cfg, sub.Form, sub.Blockers, sub.BlockerDetails, sub.Kind)
	}
	return &CheckResult{Submission: sub, Questions: qs, StateText: StateText(sub), Send: SendLines(sub), NextStep: NextStep(sub)}, nil
}

// Act 是 submit、withdraw、cancel，按 revision（用户确认时看到的那一版）做：平台回 revision_conflict 时不自动重试，原样返回
// （评审 L1：要人再看一次）。revision 不大于 0 时先读一次详情、用此刻的版本（只给不经确认的调用）。
func Act(ctx context.Context, c *client.Client, id int64, action string, revision int64) (*client.Submission, error) {
	if revision <= 0 {
		sub, err := c.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		revision = sub.Revision
	}
	return c.Action(ctx, id, revision, action)
}
