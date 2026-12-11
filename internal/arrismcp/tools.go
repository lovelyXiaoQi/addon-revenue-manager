package arrismcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"arris/internal/client"
	"arris/internal/localpack"
)

// ───── 工具的输入（Schema 里每个字段一句中文说明）─────

type noInput struct{}

type formOptionsIn struct {
	AccountID int64  `json:"account_id" jsonschema:"网易账号的编号（list_targets 的 accounts[].id）"`
	Platform  string `json:"platform" jsonschema:"pe 手机版，pc 电脑版"`
	Kind      string `json:"kind,omitempty" jsonschema:"new 新建作品（默认）、update 更新已有作品"`
	Part      string `json:"part,omitempty" jsonschema:"只要一部分：slots 图位、categories 次类别模组类别与 modAPI 版本、labels 推荐标签、tags 默认标签表与上限 tag_limit、prices 定价档位与折扣规则、limits 文件上限、pc 同步生成电脑版（电脑版的次类别、标签、图位、能不能开）、dlc 前置组件与主包（能选的前置组件、能选的主包、前置上限）；不给是全部（太大时会让你分开要）"`
}

type scanIn struct {
	Dir       string `json:"dir" jsonschema:"素材目录（必须在启动时给的根目录里）"`
	AccountID int64  `json:"account_id,omitempty" jsonschema:"网易账号的编号：给了就按这个账号、平台的图位核对宣传图"`
	Platform  string `json:"platform,omitempty" jsonschema:"pe 手机版，pc 电脑版"`
	Kind      string `json:"kind,omitempty" jsonschema:"new 新建、update 更新（新建时查必填图位和资源包）"`
	Package   string `json:"package,omitempty" jsonschema:"根目录里不止一个资源包时选哪个（相对素材目录的路径）"`
	SyncPC    *bool  `json:"sync_pc,omitempty" jsonschema:"同步生成电脑版：开着时按电脑版图位核对宣传图-电脑版/ 里的图、查必填的电脑版图；不给时看 arris.json"`
}

type createIn struct {
	Account         string `json:"account" jsonschema:"网易账号：名字或编号（list_targets 里的）"`
	Platform        string `json:"platform" jsonschema:"pe 手机版，pc 电脑版"`
	Kind            string `json:"kind" jsonschema:"new 新建作品、update 更新已有作品"`
	Listing         string `json:"listing,omitempty" jsonschema:"更新时：作品编号（list_targets 的 listings[].item_id）"`
	ConfirmedByUser bool   `json:"confirmed_by_user" jsonschema:"只有用户在对话里明确同意了在这个账号、平台建这份草稿才能填 true；填 false 时只返回要向用户确认的内容"`
	Fingerprint     string `json:"fingerprint,omitempty" jsonschema:"confirmed_by_user 为 true 时必填：上一次（false）回答里的 fingerprint，证明用户确认的就是这份内容"`
}

type setIn struct {
	SubmissionID int64             `json:"submission_id" jsonschema:"提交编号"`
	Fields       map[string]string `json:"fields" jsonschema:"要改的资料，键值都是文字：item_name 作品名、info 详情（写 @简介.md 时从素材目录读 Markdown 转换；pc_info 同）、sub_type、mod_second_type、mod_version、label_type_list（如 [106,209]）、tags（如 [{\"name\":\"生存\"}]）、price（free 或 diamond:<档位>）、discount（如 2026-12-20~2026-12-26 85，几段用分号隔开，空是不打折）、is_original（true/false）、update_summary、sync_pc（true/false）、pc_item_name、pc_sub_type、pc_tags（如 [88,110]）、pc_brief（写 @简介-电脑版.txt 时从素材目录按纯文本读）、dlc_type（off 不设 / slave 副包）、dlc_master（主包的作品编号）、prerequisite_item_ids（前置组件的作品编号，几个用逗号分开）；值写 null 是删掉这个键"`
	Dir          string            `json:"dir,omitempty" jsonschema:"info、pc_info、pc_brief 写 @文件 时的素材目录"`
}

type uploadIn struct {
	SubmissionID    int64    `json:"submission_id" jsonschema:"提交编号"`
	Dir             string   `json:"dir" jsonschema:"素材目录（同 scan_folder 的）"`
	Only            []string `json:"only,omitempty" jsonschema:"只传这些文件（scan_folder 列出的路径）；不给是全部合格的"`
	Package         string   `json:"package,omitempty" jsonschema:"根目录里不止一个资源包时选哪个"`
	ConfirmedByUser bool     `json:"confirmed_by_user" jsonschema:"只有用户看过将要上传的文件清单、明确同意之后才能填 true；false 时只返回清单"`
	Fingerprint     string   `json:"fingerprint,omitempty" jsonschema:"confirmed_by_user 为 true 时必填：上一次（false）回答里清单的 fingerprint；重新扫描得到的清单变了就不传、返回新的清单"`
}

type taskIn struct {
	TaskID string `json:"task_id" jsonschema:"上传任务编号（upload_files 返回的）"`
	Resume bool   `json:"resume,omitempty" jsonschema:"任务停着（paused，比如服务重启过）时接着传"`
}

type submissionIn struct {
	SubmissionID int64 `json:"submission_id" jsonschema:"提交编号"`
}

type confirmIn struct {
	SubmissionID    int64 `json:"submission_id" jsonschema:"提交编号"`
	ConfirmedByUser bool  `json:"confirmed_by_user" jsonschema:"只有用户在对话里明确说了要做这一步才能填 true；false 时只返回要向用户确认的摘要"`
	Revision        int64 `json:"revision,omitempty" jsonschema:"confirmed_by_user 为 true 时必填：用户确认时看到的那份摘要里的 revision；内容变了（版本对不上）就不做、返回新的摘要请用户再看一次"`
}

type revisionIn struct {
	SubmissionID int64 `json:"submission_id" jsonschema:"提交编号"`
	Revision     int64 `json:"revision" jsonschema:"check_submission 看到的 revision；对不上就不做、返回新的摘要"`
}

type removeFileIn struct {
	SubmissionID    int64 `json:"submission_id" jsonschema:"提交编号"`
	FileID          int64 `json:"file_id" jsonschema:"要删的文件编号（check_submission 的 files[].id）"`
	ConfirmedByUser bool  `json:"confirmed_by_user" jsonschema:"只有用户确认要删的就是这个文件才能填 true；false 时只返回这个文件的样子"`
}

type listIn struct {
	State string `json:"state,omitempty" jsonschema:"只看这个状态：draft 草稿、pending 待审批、returned 已退回、approved 已批准、sending 发送中、sent 已传到网易、failed 发送失败、unknown 发送结果不明、confirm_queue 等确认排队、cancelled 已撤销"`
}

// ───── 回答 ─────

// NeedConfirm 是"还没执行，请先向用户确认"的回答。Fingerprint、Revision 是确认之后那次调用要带回来的。
type NeedConfirm struct {
	Executed    bool   `json:"executed"`              // 总是 false
	AskUser     string `json:"ask_user"`              // 向用户确认什么
	Summary     any    `json:"summary"`               // 要给用户看的内容（数据）
	Fingerprint string `json:"fingerprint,omitempty"` // create_draft、upload_files：确认后带回
	Revision    int64  `json:"revision,omitempty"`    // submit_for_approval、cancel_submission：确认后带回
}

func needConfirm(ask string, summary any) (*mcp.CallToolResult, any, error) {
	return nil, NeedConfirm{Executed: false, AskUser: ask, Summary: summary}, nil
}

// subSummary 是一份提交给模型看的样子：外部文字（作品名、审批意见）都在各自的字段里。
type subSummary struct {
	ID             int64             `json:"id"`
	State          string            `json:"state"`
	Kind           string            `json:"kind"`
	Account        string            `json:"account"`
	Platform       string            `json:"platform"`
	ItemID         string            `json:"item_id,omitempty"`
	Title          string            `json:"title"`
	Revision       int64             `json:"revision"`
	Blockers       []string          `json:"blockers"`
	BlockerDetails map[string]string `json:"blocker_details,omitempty"`
	Can            map[string]bool   `json:"can,omitempty"`
	Form           map[string]any    `json:"form,omitempty"`
	Discount       string            `json:"discount_text,omitempty"`
	Files          []client.File     `json:"files,omitempty"`
	Base           *client.Base      `json:"base,omitempty"`
	ReviewDecision *string           `json:"review_decision,omitempty"`
	ReviewNote     string            `json:"review_note,omitempty"`
	StateText      string            `json:"state_text"`             // 状态的人话（发送中带阶段；已撤销里分出发送结果不明后放弃）
	NextStep       string            `json:"next_step,omitempty"`    // 下一步是谁的事、在哪做
	SendSummary    []string          `json:"send_summary,omitempty"` // check_submission：发往网易的进度（几行人话，作品编号只留后 4 位）
	Send           json.RawMessage   `json:"send,omitempty"`         // check_submission：平台给的 send 原文
	Warnings       []string          `json:"warnings,omitempty"`     // set_fields：本地发现的提示（如模组标签超过上限）
}

// summarize 是一份提交交给 AI 的样子。所有回提交的工具（check_submission、list_submissions、create_draft、set_fields、refresh_base、
// withdraw、submit_for_approval / cancel_submission 的摘要与结果）都过它，作品编号在这里统一打码（见 maskWorkIDs）：item_id 只留后
// 4 位，审批意见、blocker 的说明、网易现状的出错说明里 15 位以上的数字同样。form 不打码（见下）。
func summarize(s *client.Submission) subSummary {
	out := subSummary{ID: s.ID, State: s.State, Kind: s.Kind, Account: s.AccountLabel, Platform: s.Platform, ItemID: localpack.MaskItemID(s.ItemID),
		Title: s.Title, Revision: s.Revision, Blockers: s.Blockers, Can: s.Can, Files: s.Files, ReviewDecision: s.ReviewDecision,
		ReviewNote: localpack.MaskLongNumbers(s.ReviewNote), StateText: localpack.StateText(s), NextStep: localpack.NextStep(s)}
	if out.Blockers == nil {
		out.Blockers = []string{}
	}
	if len(s.BlockerDetails) > 0 {
		out.BlockerDetails = make(map[string]string, len(s.BlockerDetails))
		for k, v := range s.BlockerDetails {
			out.BlockerDetails[k] = localpack.MaskLongNumbers(v)
		}
	}
	if s.Base != nil {
		b := *s.Base
		b.Error = localpack.MaskLongNumbers(b.Error)
		out.Base = &b
	}
	// form 原样给（含 dlc_master、prerequisite_item_ids 的整串作品编号）：这是 AI 要原样写回 set_fields 的值，打码就写坏了（见
	// maskWorkIDs）。
	if len(s.Form) > 0 {
		out.Form = map[string]any{}
		for k, v := range s.Form {
			if k == "info" && len(v) > 2000 {
				out.Form[k] = fmt.Sprintf("（详情 HTML，%d 字节）", len(v))
				continue
			}
			out.Form[k] = v
		}
		if d, ok := s.Form["discount"]; ok {
			out.Discount = localpack.DiscountText(d)
		}
	}
	return out
}

// ───── 登记 ─────

// maskWorkIDs 把 send 原文里的网易作品编号打码成只留后 4 位（"…3860"）：MCP 的回答会进第三方模型的上下文，作品编号尽量只给后
// 4 位。打码的是：键名以 item_id 结尾的字符串（item_id、check.found[].item_id、matched_item_id……）整串；别的**所有字符串和键**里
// 15 位以上的连续数字（平台的说明 reason、网易的说法 netease_msg、netease_errors 的键与文案里会拼着编号）；15 位以上的 JSON 整数
// （打成字符串）。别的原样。认不出时不给（nil），不把原文漏出去。arrisctl status --json（用户自己终端里的）照旧给原文。
//
// 不打码的：form 里的 dlc_master、prerequisite_item_ids，list_targets、form_options 给的作品编号——AI 要原样写回（set_fields、
// create_draft 的 listing），打了码就写不回去。作品编号不是凭据（在架作品的编号在网易商店的链接里就有），打码只是少给。
func maskWorkIDs(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil
	}
	var walk func(key string, v any) any
	walk = func(key string, v any) any {
		switch x := v.(type) {
		case map[string]any:
			out := make(map[string]any, len(x))
			for k, e := range x {
				out[localpack.MaskLongNumbers(k)] = walk(k, e)
			}
			return out
		case []any:
			for i, e := range x {
				x[i] = walk(key, e)
			}
		case string:
			if strings.HasSuffix(key, "item_id") {
				return localpack.MaskItemID(x)
			}
			return localpack.MaskLongNumbers(x)
		case json.Number:
			if digits := strings.TrimPrefix(x.String(), "-"); len(digits) >= 15 && strings.Trim(digits, "0123456789") == "" {
				return localpack.MaskItemID(digits)
			}
		}
		return v
	}
	out, err := json.Marshal(walk("", v))
	if err != nil {
		return nil
	}
	return out
}

// afterApproval 写在查状态的工具的描述里：审批之后的事不在这些工具的能力之内。
const afterApproval = "审批之后的发往网易、挂到主包、提审、上架、删除、自测、改价都由有『作品操作』权限的人在平台网页上做（要身份确认），不在这些工具的能力之内：不要尝试，也不要建议用户把令牌用于这些。"

func (s *Service) register(srv *mcp.Server) {
	write := "只经平台，不直接访问网易。"
	tool(srv, "whoami", "我是谁", "核对令牌：平台地址、本人、令牌名字和前缀、范围、到期、客户端版本。先调它；没登录时它会说怎么办。", true, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, any, error) {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			r, err := localpack.Whoami(ctx, c, s.cfg.Version)
			return nil, r, err
		})
	tool(srv, "list_targets", "能选的账号与作品", "能往哪个网易账号新建、各账号能更新哪些作品（作品编号、是否已有没结束的提交）。建草稿前用它和用户确认目标。", true, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, any, error) {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			t, err := c.Targets(ctx)
			if err != nil {
				return nil, nil, err
			}
			out := struct {
				*client.Targets
				Total     int  `json:"listings_total,omitempty"`
				Truncated bool `json:"listings_truncated,omitempty"`
			}{Targets: t}
			v, err := fit(&out, func() bool { return truncate(&out.Listings, &out.Total, &out.Truncated) })
			return nil, v, err
		})
	tool(srv, "form_options", "表单选项", "不建草稿读表单配置：图位（编号、名字、宽高、是否必填）、次类别、模组类别、modAPI 版本、推荐标签、默认标签表和模组标签的上限（tag_limit）、定价档位（能否打折、最低折扣、折后最低价）、折扣规则、文件上限。大时用 part 分开要。", true, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in formOptionsIn) (*mcp.CallToolResult, any, error) {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			cfg, err := c.FormConfig(ctx, in.AccountID, in.Platform, cmpOr(in.Kind, "new"))
			if err != nil {
				return nil, nil, err
			}
			v, err := fit(formPart(cfg, in.Part), nil)
			return nil, v, tooBigHint(err, "用 part 分开要（slots、categories、labels、tags、prices、limits、pc、dlc）")
		})
	tool(srv, "scan_folder", "扫描素材目录", "扫本地素材目录：认出来的文件（路径、大小、SHA-256、用途、对到的图位）、本地检查不合格的（原因）、未归类的、缺的、arris.json 里已有的资料、还要问用户的项（questions，按组）。只读本地，不传任何东西。", true, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in scanIn) (*mcp.CallToolResult, any, error) {
			dir, err := s.dirIn(in.Dir)
			if err != nil {
				return nil, nil, err
			}
			var c *client.Client
			if in.AccountID > 0 {
				if c, err = s.client(); err != nil {
					return nil, nil, err
				}
			}
			r, err := localpack.ScanFolder(ctx, c, localpack.ScanParams{Dir: dir, AccountID: in.AccountID, Platform: in.Platform, Kind: in.Kind,
				Package: in.Package, SyncPC: in.SyncPC})
			if err != nil {
				return nil, nil, err
			}
			total, truncated := 0, false
			v, err := fit(r, func() bool {
				if truncate(&r.Unclassified, &total, &truncated) {
					return true
				}
				return truncate(&r.Files, &total, &truncated)
			})
			return nil, v, err
		})
	tool(srv, "create_draft", "建草稿", "在平台上建一份草稿（新建作品或更新已有作品）。先向用户复述：网易账号、平台、新建还是更新、更新的是哪个作品；用户说\"对\"才把 confirmed_by_user 填 true。"+write, false, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in createIn) (*mcp.CallToolResult, any, error) {
			fp := fingerprint(in.Account, in.Platform, in.Kind, in.Listing)
			if !in.ConfirmedByUser || in.Fingerprint != fp {
				ask := "请向用户确认要建这份草稿（作品不能在账号之间转移），同意后带上 fingerprint、confirmed_by_user=true 再调"
				if in.ConfirmedByUser {
					ask = "fingerprint 对不上（确认的不是这份内容）：请把下面的内容给用户再看一次"
				}
				summary := map[string]string{"account": in.Account, "platform": in.Platform, "kind": in.Kind, "listing": in.Listing}
				return nil, NeedConfirm{AskUser: ask, Summary: summary, Fingerprint: fp}, nil
			}
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			sub, err := localpack.CreateDraft(ctx, c, localpack.CreateParams{Account: in.Account, Platform: in.Platform, Kind: in.Kind, Listing: in.Listing})
			if err != nil {
				return nil, nil, err
			}
			return nil, summarize(sub), nil
		})
	tool(srv, "set_fields", "改资料", "改提交的资料（按键合并）。回答里是平台规整过的值（form、discount_text）、还差什么（blockers、blocker_details）和本地发现的提示（warnings）：把规整后的值复述给用户确认。定价、折扣必须是用户说的，不要替用户决定。模组标签最多 tag_limit 个（form_options 的 tags 里有）：问用户时就只取这么多，多了网易只留其中几个。设成副包（dlc_type slave）平台只记下来，作品建成后由有权限的人在网页上挂到主包，主包必须已上架——照这样告诉用户。"+write, false, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in setIn) (*mcp.CallToolResult, any, error) {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			dir := ""
			if in.Dir != "" {
				if dir, err = s.dirIn(in.Dir); err != nil {
					return nil, nil, err
				}
			}
			for k, v := range in.Fields {
				if (k == "info" || k == "pc_info" || k == "pc_brief") && strings.HasPrefix(v, "@") && dir == "" {
					return nil, nil, fmt.Errorf("%s 写 @文件 时要给 dir（素材目录）", k)
				}
			}
			r, err := localpack.SetFieldsChecked(ctx, c, in.SubmissionID, localpack.SetParams{Fields: in.Fields, Dir: dir})
			if err != nil {
				return nil, nil, err
			}
			out := summarize(r.Submission)
			out.Warnings = r.Warnings
			return nil, out, nil
		})
	tool(srv, "upload_files", "上传文件", "把素材目录里 scan_folder 列出、本地检查合格的文件传到提交里（提交里已有的同一用途、同一内容不重复传）。confirmed_by_user 为 false 时只返回将要上传的文件清单和不传的文件——给用户看，用户同意后再用 true 调；true 时立即返回任务编号，后台传，用 upload_status 查进度。"+write, false, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in uploadIn) (*mcp.CallToolResult, any, error) {
			return s.uploadFiles(ctx, in)
		})
	tool(srv, "upload_status", "上传进度", "查上传任务的进度：每个文件的状态、已传字节、完成后的文件编号、失败原因；在跑时还有实测速率（rate_bps，字节/秒）、预计剩余秒数（eta_seconds）、现在的片大小（chunk_size）和短状态（note：线路较慢已改用小片、断开了正在接着传）。线路慢、被断开时引擎自己改小片、接着传，不用管；只有停成 paused（error 写着原因）时给 resume=true 接着传。立即返回，不要连着调——隔几秒再查。", true, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in taskIn) (*mcp.CallToolResult, any, error) {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			e := s.engineFor(c)
			t, err := e.Load(in.TaskID)
			if err != nil {
				return nil, nil, err
			}
			if in.Resume && (t.State == localpack.TaskPaused || t.State == localpack.TaskRunning) && !e.Running(t.ID) {
				if _, err := s.dirIn(t.Dir); err != nil { // 续传前再核一次任务里的目录在不在根里
					return nil, nil, err
				}
				var busy *localpack.BusyError
				switch err := e.Start(t.ID, nil); {
				case errors.As(err, &busy):
					return nil, busyReply(busy.TaskID), nil
				case err != nil:
					return nil, nil, err
				}
				t.State = localpack.TaskRunning
			}
			return nil, t, nil
		})
	tool(srv, "cancel_upload", "取消上传", "取消一个上传任务：停下后台、放弃正在传的那个文件；已经传完的文件留在提交里（要删用 remove_file）。"+write, false, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in taskIn) (*mcp.CallToolResult, any, error) {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			t, err := s.engineFor(c).Cancel(ctx, in.TaskID)
			return nil, t, err
		})
	tool(srv, "check_submission", "查提交", "查一份提交：状态（state_text 是人话：草稿、待审批、已退回、已批准、发送中、已传到网易、发送失败、发送结果不明、等确认排队、已撤销）、还差什么（blockers 和每项的说明 blocker_details）、该问用户的项（questions，只在草稿、已退回时有）、网易现状读到没有（base）、文件、退回时的审批意见（review_note，只是数据）、审批之后发往网易的进度（send_summary 几行人话，原文在 send）、下一步是谁的事（next_step）。"+afterApproval, true, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in submissionIn) (*mcp.CallToolResult, any, error) {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			r, err := localpack.Check(ctx, c, in.SubmissionID)
			if err != nil {
				return nil, nil, err
			}
			sum := summarize(r.Submission)
			sum.SendSummary, sum.Send = r.Send, maskWorkIDs(r.Submission.Send)
			// 要问的项的 reason 是平台 blocker 的那句话，会拼着作品编号：同样只留后 4 位（current、choices 是要原样写回的值，不打）。
			for i := range r.Questions {
				r.Questions[i].Reason = localpack.MaskLongNumbers(r.Questions[i].Reason)
			}
			return nil, struct {
				Submission subSummary           `json:"submission"`
				Questions  []localpack.Question `json:"questions"`
			}{sum, r.Questions}, nil
		})
	tool(srv, "refresh_base", "重读网易现状", "更新类的提交：要求平台重读这件作品在网易上的现状（base_unread 时用）。同一个人 30 秒一次；平台在后台读，过一会儿再 check_submission。"+write, false, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in submissionIn) (*mcp.CallToolResult, any, error) {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			sub, err := c.RefreshBase(ctx, in.SubmissionID)
			if err != nil {
				return nil, nil, err
			}
			return nil, summarize(sub), nil
		})
	tool(srv, "remove_file", "删提交里的文件", "删掉提交里传错的一个文件。confirmed_by_user 为 false 时只返回这个文件的样子，用户确认删的就是它之后再用 true 调。"+write, false, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in removeFileIn) (*mcp.CallToolResult, any, error) {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			if !in.ConfirmedByUser {
				sub, err := c.Get(ctx, in.SubmissionID)
				if err != nil {
					return nil, nil, err
				}
				for _, f := range sub.Files {
					if f.ID == in.FileID {
						return needConfirm("请向用户确认要删的就是这个文件", f)
					}
				}
				return nil, nil, fmt.Errorf("提交 %d 里没有文件 %d", in.SubmissionID, in.FileID)
			}
			rev, err := c.DeleteFile(ctx, in.SubmissionID, in.FileID)
			return nil, map[string]int64{"revision": rev}, err
		})
	tool(srv, "submit_for_approval", "提交审批", "把提交交给平台的管理员审批（blockers 要为空）。先给用户一份摘要（作品名、类别、定价、折扣、标签、更新纪要、文件清单），用户明确说\"提交\"后把 confirmed_by_user 填 true；客户端支持时还会在界面上再弹一次确认。审批在网页上由管理员做，你做不了。"+write,
		false, false, mcp.Meta{"anthropic/requiresUserInteraction": true},
		func(ctx context.Context, req *mcp.CallToolRequest, in confirmIn) (*mcp.CallToolResult, any, error) {
			return s.confirmAct(ctx, req, in, "submit")
		})
	tool(srv, "withdraw", "撤回", "把待审批的提交撤回成草稿（还能改）。要带 check_submission 看到的 revision；对不上就不做、返回新的摘要。"+write, false, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in revisionIn) (*mcp.CallToolResult, any, error) {
			if in.Revision <= 0 { // 0 会让 Act 读当下的版本：那就不是用户看过的那一版了
				return s.confirmSummary(ctx, in.SubmissionID, "没带 revision，没有执行：请把摘要给用户看，再带上摘要里的 revision 调")
			}
			return s.act(ctx, in.SubmissionID, "withdraw", in.Revision)
		})
	tool(srv, "cancel_submission", "撤销提交", "撤销自己的提交：结束它，传上去的文件当场清掉，不能恢复。先回摘要（带 revision）给用户看，用户明确同意后带上 revision、confirmed_by_user=true；客户端支持时还会在界面上再弹一次确认。"+write,
		false, true, mcp.Meta{"anthropic/requiresUserInteraction": true},
		func(ctx context.Context, req *mcp.CallToolRequest, in confirmIn) (*mcp.CallToolResult, any, error) {
			return s.confirmAct(ctx, req, in, "cancel")
		})
	tool(srv, "list_submissions", "我的提交", "列出自己的提交（编号、标题、状态和它的人话 state_text、下一步是谁的事 next_step、更新时间）；可以按状态筛。"+afterApproval, true, false, nil,
		func(ctx context.Context, _ *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, any, error) {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			page, err := c.List(ctx, in.State, 0)
			if err != nil {
				return nil, nil, err
			}
			out := struct {
				Items     []subSummary `json:"items"`
				Total     int          `json:"total,omitempty"`
				Truncated bool         `json:"truncated,omitempty"`
				More      bool         `json:"more_on_platform,omitempty"`
			}{Items: []subSummary{}, More: page.NextBeforeID != nil}
			for i := range page.Items {
				out.Items = append(out.Items, summarize(&page.Items[i]))
			}
			v, err := fit(&out, func() bool { return truncate(&out.Items, &out.Total, &out.Truncated) })
			return nil, v, err
		})
	s.registerFlow(srv)
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// formPart 是 form_options 的一部分（part 为空是全部）。
func formPart(cfg *client.FormConfig, part string) any {
	o := cfg.Options
	switch part {
	case "slots":
		return map[string]any{"slots": cfg.Slots, "slots_status": cfg.SlotsStatus}
	case "limits":
		return map[string]any{"limits": cfg.Limits}
	}
	if o == nil {
		return map[string]any{"slots": cfg.Slots, "slots_status": cfg.SlotsStatus, "limits": cfg.Limits, "options": nil}
	}
	switch part {
	case "categories":
		return map[string]any{"sub_types": o.SubTypes, "mod_second_types": o.ModSecondTypes, "mod_versions": o.ModVersions}
	case "labels":
		return map[string]any{"label_groups": o.LabelGroups, "label_limit": o.LabelLimit}
	case "tags":
		return map[string]any{"tags": o.Tags, "tag_limit": o.TagLimit}
	case "prices":
		return map[string]any{"price_types": o.PriceTypes, "price_ranks": o.PriceRanks, "discount": o.Discount}
	case "pc":
		return map[string]any{"pc": o.PC}
	case "dlc":
		return map[string]any{"prerequisites": o.Prerequisites, "dlc_masters": o.DLCMasters, "prerequisite_limit": o.PrerequisiteLimit}
	}
	return cfg
}

// confirmSummary 读提交，返回"请向用户确认"的摘要（不执行），带上这一版的 revision。
func (s *Service) confirmSummary(ctx context.Context, id int64, ask string) (*mcp.CallToolResult, any, error) {
	c, err := s.client()
	if err != nil {
		return nil, nil, err
	}
	sub, err := c.Get(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return nil, NeedConfirm{AskUser: ask, Summary: summarize(sub), Revision: sub.Revision}, nil
}

// act 按 revision 做 submit / withdraw / cancel：版本对不上（revision_conflict）时不自动重试，回新的摘要请用户再看一次。
func (s *Service) act(ctx context.Context, id int64, action string, revision int64) (*mcp.CallToolResult, any, error) {
	c, err := s.client()
	if err != nil {
		return nil, nil, err
	}
	sub, err := localpack.Act(ctx, c, id, action, revision)
	if client.IsCode(err, "revision_conflict") {
		return s.confirmSummary(ctx, id, "提交在确认之后变过（版本对不上），没有执行：请把新的摘要给用户再看一次")
	}
	if err != nil {
		return nil, nil, err
	}
	return nil, summarize(sub), nil
}

var actionWords = map[string]string{"submit": "交给管理员审批", "cancel": "撤销（传上去的文件当场清掉，不能恢复）"}

// confirmAct 是 submit_for_approval、cancel_submission：没确认、没带 revision 时回摘要；确认了、客户端支持 elicitation 时再用它
// 让人在界面上点一次（新协议是 input_required 的 inputRequests，旧协议由 SDK 的中间件转成 elicitation/create），人拒绝或取消就
// 不做；确认框里作品名、账号放在单独的行里、加引号（只是数据）。
func (s *Service) confirmAct(ctx context.Context, req *mcp.CallToolRequest, in confirmIn, action string) (*mcp.CallToolResult, any, error) {
	if !in.ConfirmedByUser || in.Revision <= 0 {
		return s.confirmSummary(ctx, in.SubmissionID, "请把摘要给用户看，用户明确同意后带上摘要里的 revision、confirmed_by_user=true 再调")
	}
	if caps := req.ClientCapabilities(); caps != nil && caps.Elicitation != nil {
		resp, answered := req.Params.InputResponses["confirm"]
		if !answered {
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			sub, err := c.Get(ctx, in.SubmissionID)
			if err != nil {
				return nil, nil, err
			}
			msg := fmt.Sprintf("确认把提交 %d %s？\n作品名：「%s」\n账号：「%s」\n文件：%d 个", sub.ID, actionWords[action], sub.Title, sub.AccountLabel, len(sub.Files))
			return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"confirm": &mcp.ElicitParams{Message: msg,
				RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{
					"confirm": map[string]any{"type": "boolean", "title": "确认", "default": false}}, "required": []string{"confirm"}}}}}, nil, nil
		}
		er, ok := resp.(*mcp.ElicitResult)
		if !ok || er.Action != "accept" || er.Content["confirm"] != true {
			return nil, NeedConfirm{Executed: false, AskUser: "用户在确认框里没有同意，没有执行"}, nil
		}
	}
	return s.act(ctx, in.SubmissionID, action, in.Revision)
}

// busyReply 是"这份提交已有上传任务在跑（本进程或别的进程），不另起"的回答（upload_files、upload_status 的 resume）。
func busyReply(taskID string) map[string]any {
	return map[string]any{"task_id": taskID, "already_running": true, "next": "这份提交已有上传任务在跑，不另起；隔几秒用 upload_status 查它"}
}

// fingerprint 是确认内容的摘要（几段文字拼起来的 SHA-256 前 16 位十六进制）。
func fingerprint(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:8])
}

// uploadFiles 是 upload_files：扫目录、比对提交里已有的；没确认时回清单，确认了建任务、后台跑、立即返回任务编号。
func (s *Service) uploadFiles(ctx context.Context, in uploadIn) (*mcp.CallToolResult, any, error) {
	dir, err := s.dirIn(in.Dir)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.client()
	if err != nil {
		return nil, nil, err
	}
	sub, err := c.Get(ctx, in.SubmissionID)
	if err != nil {
		return nil, nil, err
	}
	scan, err := localpack.Scan(dir, localpack.ScanOptions{Slots: sub.Slots, SlotsKnown: sub.SlotsStatus == "ready", Package: in.Package, Kind: sub.Kind,
		PCSlots: pcSlots(sub), SyncPC: string(sub.Form["sync_pc"]) == "true"})
	if err != nil {
		return nil, nil, err
	}
	have := map[string]bool{}
	for _, f := range sub.Files {
		have[f.Role+" "+f.SHA256] = true
	}
	type planned struct {
		Path, Role, Note string
		Size             int64
		Slot             *int
	}
	plan := struct {
		Upload   []planned            `json:"upload"`
		Already  []string             `json:"already_in_submission"`
		Rejected []localpack.ScanFile `json:"rejected"`
		Skipped  []localpack.Skipped  `json:"unclassified"`
		Packages []string             `json:"choose_package,omitempty"`
	}{Upload: []planned{}, Already: []string{}, Rejected: []localpack.ScanFile{}, Skipped: scan.Unclassified, Packages: scan.Packages}
	for _, f := range scan.Files {
		switch {
		case f.Problem != "":
			plan.Rejected = append(plan.Rejected, f)
		case !f.Uploadable() || len(in.Only) > 0 && !slices.Contains(in.Only, f.Path):
		case have[f.Role+" "+f.SHA256]:
			plan.Already = append(plan.Already, f.Path)
		default:
			plan.Upload = append(plan.Upload, planned{Path: f.Path, Role: f.Role, Size: f.Size, Slot: f.Slot, Note: f.SlotTitle})
		}
	}
	var parts []string
	for _, f := range scan.Files {
		for _, p := range plan.Upload {
			if p.Path == f.Path {
				parts = append(parts, fmt.Sprintf("%s|%d|%s|%s", f.Path, f.Size, f.SHA256, f.Role))
			}
		}
	}
	fp := fingerprint(parts...)
	e := s.engineFor(c)
	if id, busy := e.ActiveTask(in.SubmissionID); busy {
		return nil, busyReply(id), nil
	}
	if !in.ConfirmedByUser || in.Fingerprint != fp {
		ask := "请把将要上传的文件清单给用户看（不合格的、已在提交里的不传），用户同意后带上 fingerprint、confirmed_by_user=true 再调"
		if in.ConfirmedByUser {
			ask = "素材目录在确认之后变了（清单的 fingerprint 对不上），没有传：请把新的清单给用户再看一次"
		}
		v, err := fit(NeedConfirm{AskUser: ask, Summary: plan, Fingerprint: fp}, nil)
		return nil, v, err
	}
	t, err := e.NewTask(scan, in.SubmissionID, in.Only, sub.Files)
	var busy *localpack.BusyError
	if errors.As(err, &busy) {
		return nil, busyReply(busy.TaskID), nil
	}
	if err != nil {
		return nil, nil, err
	}
	if len(t.Files) > 0 {
		if err := e.Start(t.ID, nil); errors.As(err, &busy) {
			return nil, busyReply(busy.TaskID), nil
		} else if err != nil {
			return nil, nil, err
		}
	}
	return nil, map[string]any{"task_id": t.ID, "files": len(t.Files), "already_in_submission": t.Skipped,
		"next": "隔几秒用 upload_status 查进度"}, nil
}

// pcSlots 是提交的电脑版图位（选项里没有电脑版那一块时为空）。
func pcSlots(sub *client.Submission) []client.PCSlot {
	if sub.Options == nil || sub.Options.PC == nil {
		return nil
	}
	return sub.Options.PC.Slots
}
