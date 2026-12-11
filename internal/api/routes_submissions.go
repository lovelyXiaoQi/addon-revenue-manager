package api

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/iam"
	"arris/internal/perm"
	"arris/internal/submissions"
	"arris/internal/works"
)

// 接口组「上传」：二期 2.1 平台内的提交与审批（规则都在 internal/submissions，这一层把它们接到 HTTP 上）。
//
//   - 提交单：列表、建草稿、详情、改资料、提交审批、撤回、批准（要身份确认）、退回、撤销，建草稿时能选什么（options）；
//   - 文件：建上传会话、传一片（PUT，原始字节，不走 JSON）、问进度、结束、放弃；删文件；取文件（预览、下载，支持 Range）。
//
// 权限（internal/perm 的「上传」组）：看列表和详情要 uploads.view.own / uploads.view.all、uploads.review 或 uploads.submit
// 之一（view.all 和 review 看全部，别的只看自己建的；看不到的和不存在的一样 404）；建草稿、改、传文件、提交审批、撤回要
// uploads.submit（并且是提交人）；批准、退回要 uploads.review（特权）；撤销两者之一。update 能选的上架项：他在流水里能看到的
// 组件（同 /api/flow 的可见范围），有 uploads.view.all、uploads.review 的不限。
//
// 传一片（PUT /api/uploads/{upload_id}）的请求体上限单独放宽到 4 MiB 加 64 KiB（别的接口仍是 1 MiB，见 bodyLimit），也不按
// 普通写请求限速（见 limitWrites），它自己的限制是并发：同一个用户同一时间一片、全站两片，多的 429 upload_busy（有别人在等时
// 刚传完一片的人排到后面，连续占用的上限见 submissions.Gate）。来源检查、登录、CSRF 照旧。传一片、取文件两个接口不经过
// Huma（要流式读请求体、要支持 Range），访问检查同 s.op，文档另外补进 OpenAPI（rawRoute）。
//
// 审计、通知都由 internal/submissions 在自己的事务里写（动作见那边的包说明）。
const groupUploads = "上传"

// chunkBodyLimit 是传一片的请求体上限：一片最多 4 MiB，加一点余量（超出的部分由业务包按 413 chunk_too_large 回答）。
const chunkBodyLimit = submissions.MaxChunkSize + 64<<10

func (s *Server) routesSubmissions(api huma.API) {
	view := needAnyOrScope([]string{"uploads.review", "uploads.submit"}, "uploads.view")
	submit := need("uploads.submit")
	review := need("uploads.review")
	// 个人访问令牌能打的（tokens.go 的白名单）：读的要 uploads.read，写的要 uploads.write。取文件、批准、退回不接令牌。
	viewTok := view.viaToken(iam.ScopeUploadsRead)
	submitRead := submit.viaToken(iam.ScopeUploadsRead)
	submitTok := submit.viaToken(iam.ScopeUploadsWrite)
	op := func(method, path, summary, desc string, r rule) huma.Operation {
		return s.op(huma.Operation{Method: method, Path: path, Summary: summary, Description: desc, Tags: []string{groupUploads}}, r)
	}
	huma.Register(api, op(http.MethodGet, "/api/submissions", "提交列表",
		"编号从新到旧。有 uploads.view.all 或 uploads.review 的看全部，别的只看自己建的；mine=true 只看自己建的。"+
			"每一项带文件（只有 id、role、slot、name、size、content_type、uploaded_at、purged_at，不带 meta、sha256；资料 form、limits、"+
			"slots 也不带，那些在详情里）、can（当前这个人能做的操作）、blockers（提交审批还差的，只在草稿、已退回时有）。"+
			"一页最多 50 份（limit 1–50，默认 50）。翻页：把 next_before_id 作为下一页的 before_id。", viewTok), s.listSubmissions)
	huma.Register(api, op(http.MethodPost, "/api/submissions", "建草稿",
		"kind 是 new（新建作品，不带 listing_id）或 update（更新已有上架项，listing_id 要属于 account_id、platform）。"+
			"账号不存在 404、停用 409 account_inactive；上架项不对（不属于这个账号和平台、已经从网易作品列表里消失）400 bad_listing、"+
			"看不到或不存在 404；这个上架项已有没结束的提交 409 submission_open；自己草稿、待审批、已退回的提交已有 10 份 "+
			"409 quota_exceeded（已批准的不算）。"+
			"update 能选的上架项：有 uploads.review 的不限，别的人按流水的可见范围。new 的手机版资料先填上 pri_type 2（add-ons）；"+
			"update 的资料先填上组件名作为 item_name，后台读到网易上的现状之后把还没动过的键预填成网易上的值（revision 加 1）。", submitTok), s.createSubmission)
	huma.Register(api, op(http.MethodGet, "/api/submissions/options", "建草稿时能选的",
		"启用中的网易账号，以及各账号各平台里当前这个人能更新的上架项（从网易作品列表里消失了的不列）。has_open_submission 为 "+
			"true 的已有一份没结束的提交（再建会 409）；open_submission_id 只在他看得到那份提交时给，否则为 null。", submitRead), s.submissionOptions)
	huma.Register(api, op(http.MethodGet, "/api/submissions/form-config", "表单配置",
		"不建草稿就能读的表单配置：在 account_id 这个网易账号的 platform 上建一份 kind 种类的草稿时，详情里会给的 limits、slots、"+
			"slots_status、slots_fetched_at、options——形状和算法同提交详情里的那几块（同一段代码；limits.used 恒为 0；更新类的 "+
			"options.supported 按刚建好、还没读到网易现状时算）。权限同建草稿（uploads.submit）；kind、platform 不对 400 "+
			"invalid_input，账号不存在 404、停用 409 account_inactive。", submitRead), s.submissionFormConfig)
	huma.Register(api, op(http.MethodGet, "/api/submissions/{submission_id}", "提交详情",
		"另带资料 form、limits（各类文件的大小上限、一份提交的合计上限和已用、详情插图最多几个、建议的分片大小）和 slots"+
			"（这个账号、平台的宣传图图位，来自网易的作品表单配置，按编号排；不含只有 VIP 能用的；required 照配置，新建作品"+
			"提交审批时必填的图位要有图，缺了 blockers 里有 required_images；已传的宣传图图位不在里面或宽高不符的，blockers 里有 "+
			"image_slots）、"+
			"slots_status（ready 读到了配置——slots 为空就是这个平台没有图位；pending 还没读到；failed 读失败过、还没有能用的"+
			"配置。后两种 slots 是空数组，传宣传图时不按图位查）和 slots_fetched_at（配置是什么时候读到的；没有时 null）、"+
			"options（资料表单的选项：次类别、模组类别、modAPI 版本、推荐标签、默认标签表、定价方式和档位、折扣的全局限制 discount；"+
			"supported 为假时平台不查资料的值）、base（只有更新类的提交：网易上的现状，建草稿后后台去读，status pending / ready / "+
			"failed；form 是预填的那些键在网易上的值，images、video、packages 是网易上的宣传图、视频、资源包，地址只给白名单主机上的；"+
			"activity_discounts 是平台活动的折扣，只读）。", viewTok), s.getSubmission)
	huma.Register(api, op(http.MethodPatch, "/api/submissions/{submission_id}", "改资料",
		"按键合并：form 里带了的键换成新值，值为 null 的键删掉，没带的键不动（不认识的键原样保留）。只有提交人、只有草稿和"+
			"已退回能改。info（详情 HTML）在服务端过滤，只留 p、span、img、br、strong、em、u，img 只留 src 且只能是 "+
			"arris-file:<这份提交的详情插图的文件编号>，或者这份提交的网易现状正文里原本就有的网易图片地址（逐字相同），回答里是过滤后的"+
			"样子。新键只查类型和形状（值合不合规在提交审批时进 blockers）：pri_type、sub_type、mod_second_type 整数；mod_version、"+
			"price_type 字符串（没有空白）；label_type_list 整数数组（≤ 16 个）；tags [{name, source}]（≤ 20 个，name 1–20 个字、没有"+
			"空白和控制字符；source 由服务端定：网易现状里原有的照旧，新加的在默认标签表里给 1、不在给 0）；price、price_rank 整数；"+
			"discount（限时折扣）[{begin_at, end_at, discount, vip_discount}]（≤ 10 段；起止是 Unix 秒、折扣是 0–100 的整数；"+
			"vip_discount 没带时等于 discount；只认这四个键，is_activity_discount 不能填；存成按 begin_at 排好的；空数组是不打折）；"+
			"is_original 真假值；dlc_type（主包 / 副包）\"off\" 或 \"slave\"（\"master\" 只从网易现状预填，设了进 blockers）；dlc_master（副包指向的主包）"+
			"作品编号，19 位数字的字符串；prerequisite_item_ids（前置组件）作品编号字符串的数组（≤ 20 个，值的上限见 options.prerequisite_limit），"+
			"去重；这三个键只对手机版 add-ons，别的提交里原样保留不查。错误：409 revision_conflict、409 bad_state、400 bad_item_name / bad_info / bad_update_summary / "+
			"bad_review_note / bad_pri_type / bad_sub_type / bad_mod_second_type / bad_mod_version / bad_label_type_list / bad_tags / "+
			"bad_price_type / bad_price / bad_price_rank / bad_discount / bad_is_original / bad_dlc_type / bad_dlc_master / bad_prerequisite_item_ids / bad_form、413 form_too_large。",
		submitTok), s.updateSubmissionForm)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/base/refresh", "重读网易上的现状",
		"只有更新类的提交（新建作品的 409 bad_kind），只有提交人，只在草稿、已退回时（409 bad_state）。后台去读这件作品在网易上的"+
			"详情（不在这个请求里等网易），回答里 base.status 变成 pending，读完变成 ready 或 failed；之前读到的照旧给出，已经填的"+
			"资料不动。限频两道，都要过：同一个人 30 秒一次（不论哪一份提交）；同一份提交离上一次要求（建草稿也算）30 秒（见 "+
			"base.refresh_after）。没过的 429 refresh_too_soon（带 retry_after 和 Retry-After 头，取两道里要等得久的）。后台读网易另有"+
			"按网易账号的预算（每分钟 6 次），超了的晚一点读，base.status 照旧是 pending。",
		submitTok), s.refreshSubmissionBase)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/submit", "提交审批",
		"草稿、已退回 → 待审批。只有提交人。还差的 409 submission_incomplete，detail 只列名目，分三段、没有的段不写，"+
			"说不清的各一句短话接在后面，段与段、短话之间用「；」：「未上传：资源包、视频、视频封面、授权证明、迭代ICON、pos机；不符："+
			"组件ICON 992×558（应为 1000×1000）、图位 1005 已不在配置里、次类别、折扣：最低 60，时间重叠；未填：作品名、详情、模组类别、"+
			"modAPI 版本、推荐标签、定价；推荐标签：主题至少选 1 个；更新里不能改定价；没有改动；网易上的现状还没读到」。哪一处要标出来"+
			"看详情的 blockers 代号。",
		submitTok), s.submitSubmission)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/withdraw", "撤回", "待审批 → 草稿。只有提交人。", submitTok),
		s.withdrawSubmission)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/approve", "批准",
		"待审批 → 已批准（这一版到此为止，不往网易传）。先回答不用确认身份就能判定的：看不到 404、revision 对不上 409 "+
			"revision_conflict、不是待审批 409 bad_state、提交人批自己的 403 self_approval（有 uploads.review.own 的可以批自己的；没有的只在有审批权的有效账号只有他一个时可以）；都没有"+
			"才要身份确认（403 reauth_required，什么都没改）。批准前核对内容摘要（409 content_changed）、每个文件都在（409 "+
			"file_missing）、SHA-256 没变（409 file_changed）。", review), s.approveSubmission)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/return", "退回",
		"待审批 → 已退回，要写意见（400 note_required）。", review), s.returnSubmission)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/cancel", "撤销",
		"提交人能撤销自己的草稿、待审批、已退回（不用写原因）；有 uploads.review 的人能撤销任何没结束的，以审批人的身份撤销"+
			"（别人的，或者自己已批准的）都要写原因（400 note_required，看 can.cancel_needs_note），原因记进 review_note；撤销已批准的"+
			"还要先完成身份确认（403 reauth_required，什么都没改；不用确认身份就能判定的——看不到、状态不对、没写原因——先回答）。"+
			"这份提交上进行中的上传会话一起作废。文件清掉（行和 SHA-256 "+
			"留着，files_purged_at、各文件的 purged_at 有值，取文件 410 file_purged）：提交人撤销自己的当场清，审批人撤销的满 14 天后清。"+
			"个人访问令牌只能走提交人撤销自己的草稿、待审批、已退回这一支：令牌借不到审批权，别人的提交看不到（404），自己已批准的 "+
			"409 bad_state；万一会以审批人身份撤销，一律 403 token_not_allowed。",
		needAny("uploads.submit", "uploads.review").viaToken(iam.ScopeUploadsWrite)), s.cancelSubmission)
	// 永久删除只接网页的会话（不进令牌的白名单）。
	huma.Register(api, op(http.MethodDelete, "/api/submissions/{submission_id}", "删除提交",
		"永久删除一份已撤销的提交：提交本身、文件记录和磁盘上的文件、进行中的上传会话、网易现状的快照、审批信息；还没发出去的、关于它"+
			"的通知不再发。审计留一份摘要（uploads.submission_deleted），审计日志本身不删。提交人删自己的（uploads.submit），有 "+
			"uploads.review 的删任何人的；不要身份确认。看不到的、不存在的 404；没有删的权 403 forbidden；不是已撤销的 409 "+
			"not_cancelled（草稿、已退回的先撤销；已批准的永远不能删）。回答 {\"ok\": true}。",
		needAny("uploads.submit", "uploads.review")), s.deleteSubmission)
	huma.Register(api, op(http.MethodPost, "/api/submissions/delete-cancelled", "删除全部已撤销的提交",
		"一次永久删除调用者有权删的已撤销提交：默认（mine 不带或 true）只删自己建的；mine=false 时有 uploads.review 的人删全部人的"+
			"（没有审批权的照样只删自己的）。一次最多 500 份，remaining 不为 0 时再调一次。一份都没有时什么都不写。审计一条 "+
			"uploads.submissions_deleted（详情 count、ids、all）。",
		needAny("uploads.submit", "uploads.review")), s.deleteCancelledSubmissions)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/uploads", "建上传会话",
		"一个会话传一个文件。只有提交人、只有草稿和已退回。按声明的大小先挡一次上限：413 file_too_large（单个文件）、"+
			"409 submission_too_large（一份提交合计）、409 storage_full（全站暂存）、409 too_many_files（详情插图 20 个、宣传图 30 张）、"+
			"409 quota_exceeded（每人，只算草稿、待审批、已退回的提交：进行中的会话 8 个、文件和会话合计 1 GiB；自己过期的会话"+
			"先清掉不算；已批准的算全站的）；"+
			"400 bad_role / bad_slot / bad_name / bad_file_type / bad_size / bad_sha256。同一个位置已有的会话作废。"+
			"然后 PUT /api/uploads/{upload_id}?offset=N 一片一片传（每片 ≤ max_chunk_size，建议 chunk_size），"+
			"再 POST /api/uploads/{upload_id}/complete。", submitTok), s.beginUpload)
	huma.Register(api, op(http.MethodDelete, "/api/submissions/{submission_id}/files/{file_id}", "删文件",
		"只有提交人、只有草稿和已退回。删的是详情插图时，详情里对它的引用一起去掉。回答提交新的 revision。", submitTok), s.deleteSubmissionFile)
	huma.Register(api, op(http.MethodGet, "/api/uploads/{upload_id}", "上传进度",
		"续传前先问：received 是服务端已经收到的字节数，从这里接着传。不是自己的、不存在 404；过期 410 upload_expired。",
		submitRead), s.getUpload)
	huma.Register(api, op(http.MethodPost, "/api/uploads/{upload_id}/complete", "结束上传",
		"核对大小（没传完 409 upload_incomplete，带 received）、声明了 SHA-256 就核对（422 checksum_mismatch），做进门检查"+
			"（不合格 422 file_rejected，detail 说为什么），按实际大小再挡一次上限，挪到正式位置、替换同位置的旧文件。"+
			"回答文件对象，带 submission_revision（提交新的 revision）。不合格、SHA-256 对不上时会话作废。", submitTok), s.completeUpload)
	huma.Register(api, op(http.MethodDelete, "/api/uploads/{upload_id}", "放弃上传", "删掉会话和临时文件。", submitTok), s.abandonUpload)

	s.rawRoute(huma.Operation{
		Method: http.MethodPut, Path: "/api/uploads/{upload_id}", Summary: "传一片", Tags: []string{groupUploads},
		Description: "请求体是这一片的原始字节（Content-Type: application/octet-stream，不带也行），查询参数 offset 是这一片在文件里的" +
			"偏移。回答 {received, size}。偏移不等于服务端已收到的字节数时 409 upload_offset，带 received（从那里续）；同一片" +
			"重发（偏移 + 长度正好等于已收到的、内容一样）原样回答。一片超过 4 MiB 413 chunk_too_large；收到的会超过声明的大小 " +
			"413 upload_exceeds_size；空的 400 empty_chunk；没传完就断了、或者 10 秒里没收满 320 KiB（低于 32 KiB/s 判死）400 " +
			"upload_interrupted（这一片没收下，名额马上放掉）；同一个用户已有一片在传、全站已有两片在传、有别人在等而他刚传完" +
			"一片（排到后面）、连续传满 10 分钟而有别人在等（之后 1 分钟内不给）429 upload_busy（带 retry_after，过这么久重发" +
			"同一片）；提交已经不能改 409 bad_state；" +
			"过期 410 upload_expired；临时文件丢了 409 upload_lost（重新建会话）。",
		Parameters: []*huma.Param{
			{Name: "upload_id", In: "path", Required: true, Schema: &huma.Schema{Type: "string"}},
			{Name: "offset", In: "query", Required: true, Schema: &huma.Schema{Type: "integer", Minimum: ptrFloat(0)}},
		},
	}, submitTok, s.putUploadChunk)
	s.rawRoute(huma.Operation{
		Method: http.MethodGet, Path: "/api/submissions/{submission_id}/files/{file_id}/content", Summary: "取文件",
		Tags: []string{groupUploads},
		Description: "原样给出文件。支持 Range（视频能拖动）。Content-Type 用检查时认出来的类型；图片、视频默认 inline（预览），" +
			"别的一律 attachment，download=1 时都是 attachment；文件名按 RFC 5987 编码。带 X-Content-Type-Options: nosniff、" +
			"Content-Security-Policy: sandbox; default-src 'none'、Cache-Control: private, no-store。看不到这份提交的、不存在的 404；" +
			"文件已经清掉 410 file_purged。资源包、视频每人同时最多 4 个，多的 429 download_busy（带 retry_after）；图片不限。" +
			"低于 16 KiB/s 持续 30 秒断开。",
		Parameters: []*huma.Param{
			{Name: "submission_id", In: "path", Required: true, Schema: &huma.Schema{Type: "integer"}},
			{Name: "file_id", In: "path", Required: true, Schema: &huma.Schema{Type: "integer"}},
			{Name: "download", In: "query", Schema: &huma.Schema{Type: "string", Enum: []any{"1"}}},
		},
	}, view, s.getSubmissionFile)
	s.routesSubmissionSend(api)
}

func ptrFloat(v float64) *float64 { return &v }

// viewTitle 是列表、详情里的 title：资料里的作品名；更新类的资料里没有 item_name 这个键（"照网易上的"）时用组件名（网易
// 作品列表里的名字），免得列表里一行没有名字。通知那边本来就先用组件名。
func viewTitle(sub submissions.Submission) string {
	if sub.Title == "" && sub.Kind == submissions.KindUpdate {
		if _, has := sub.Form[submissions.FieldItemName]; !has {
			return sub.ComponentName
		}
	}
	return sub.Title
}

// nullableString：空串给 null。
func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ───────────────────────── 当前这个人 ─────────────────────────

// uploadActor 是当前这个人在"上传"上的权限。
func (s *Server) uploadActor(ctx context.Context) submissions.Actor {
	p := principalOf(ctx)
	return submissions.Actor{UserID: p.UserID, Submit: p.Has("uploads.submit"), ViewOwn: p.Has("uploads.view.own"),
		ViewAll: p.Has("uploads.view.all"), Review: p.Has("uploads.review"), ReviewOwn: p.Has("uploads.review.own"),
		Operate: p.Has("works.operate")}
}

// uploadActorWithComponents 另带上 update 能选的组件：有 uploads.review 或者流水看全部的不限；只有
// income.view.own 的是他在流水里能看到的（catalog.VisibleComponentIDs）；在流水上什么都不能看的，一个都不能选。
func (s *Server) uploadActorWithComponents(ctx context.Context) (submissions.Actor, error) {
	a := s.uploadActor(ctx)
	p := principalOf(ctx)
	switch {
	case a.Review || p.Scope("income.view") == perm.ScopeAll: // uploads.view.all 只管看，不放开"能更新哪些"（评审 L6）
		a.AllComponents = true
	case p.Scope("income.view") == perm.ScopeNone:
		a.Components = map[int64]bool{}
	default:
		ids, err := s.visibleComponents(ctx)
		if err != nil {
			return a, err
		}
		a.Components = ids
	}
	return a, nil
}

// ───────────────────────── 回答的形状 ─────────────────────────

// submissionFileView 是提交里的一个文件。
type submissionFileView struct {
	ID          int64           `json:"id"`
	Role        string          `json:"role" enum:"package,image,video,video_cover,proof,detail_image,pc_image" doc:"package 资源包、image 宣传图、pc_image 电脑版宣传图（同步生成电脑版；slot 是电脑版图位编号，图位表是 options.pc.slots）、video 视频、video_cover 视频封面、proof 授权证明、detail_image 详情插图"`
	Slot        *int            `json:"slot" doc:"宣传图的图位编号；别的用途为 null"`
	Name        string          `json:"name" doc:"上传者给的文件名（只用来显示）"`
	Size        int64           `json:"size" doc:"字节"`
	SHA256      string          `json:"sha256,omitempty" doc:"只在详情里有（列表里不带）"`
	ContentType string          `json:"content_type" doc:"检查时认出来的类型"`
	Meta        json.RawMessage `json:"meta,omitempty" doc:"只在详情里有（列表里不带），不超过 64 KiB。图片：{format, width, height}；视频：{duration_ms, codec, width, height}；资源包：{entries（真实的条目数）, unpacked_size, files: [{path, size}]（按路径排的前 100 个，路径截到 256 个字）, manifests: [{path, name, uuid, version, modules}], truncated（截过时为 true）}"`
	UploadedAt  int64           `json:"uploaded_at"`
	PurgedAt    *int64          `json:"purged_at" doc:"文件已经清掉的时刻（撤销满 14 天，或者文件丢了）；null = 还在"`
	// SubmissionRevision 只在结束上传的回答里有：提交新的 revision。
	SubmissionRevision int64 `json:"submission_revision,omitempty" doc:"只在结束上传的回答里出现：提交新的 revision"`
}

func toFileView(f submissions.File) submissionFileView {
	meta := f.Meta
	if len(meta) == 0 {
		meta = json.RawMessage("{}")
	}
	return submissionFileView{ID: f.ID, Role: f.Role, Slot: f.Slot, Name: f.Name, Size: f.Size, SHA256: f.SHA256,
		ContentType: f.ContentType, Meta: meta, UploadedAt: f.UploadedAt, PurgedAt: f.PurgedAt}
}

// limitsView 是详情里给前端排版用的上限。
type limitsView struct {
	Files        map[string]int64 `json:"files" doc:"各用途的单个文件上限（字节），键是用途"`
	Submission   int64            `json:"submission" doc:"一份提交的文件合计上限（字节）"`
	Used         int64            `json:"used" doc:"这份提交现有文件的合计（字节，不含进行中的上传）"`
	DetailImages int              `json:"detail_images" doc:"详情插图最多几个"`
	ChunkSize    int64            `json:"chunk_size" doc:"建议的分片大小（字节）"`
	MaxChunkSize int64            `json:"max_chunk_size" doc:"一片最多多少字节"`
}

// submissionView 是一份提交（列表和详情共用；form、limits、slots 只在详情里有）。
type submissionView struct {
	ID              int64                 `json:"id"`
	Kind            string                `json:"kind" enum:"new,update"`
	State           string                `json:"state" enum:"draft,pending,returned,approved,cancelled,sending,sent,confirm_queue,unknown,failed" doc:"draft 草稿、pending 待审批、returned 已退回、approved 已批准（待发送）、cancelled 已撤销；发往网易之后：sending 发送中（阶段见 send.phase）、sent 已传到网易（结束）、confirm_queue 等确认排队、unknown 结果不明（要核对）、failed 发送失败（能原样再发，或者提交人撤回到草稿改了再走审批）"`
	AccountID       int64                 `json:"account_id"`
	AccountLabel    string                `json:"account_label" doc:"网易账号在平台里的名字"`
	Platform        string                `json:"platform" enum:"pe,pc"`
	ListingID       *int64                `json:"listing_id" doc:"update：上架项；new 为 null"`
	ComponentID     *int64                `json:"component_id" doc:"update：组件；new：传到网易、挂上了上架项之后是那个组件（send.listing_id 那一件的组件），之前 null"`
	ComponentName   string                `json:"component_name" doc:"update：网易侧的作品名（组件名）；new 为空字符串"`
	ItemID          string                `json:"item_id" doc:"update：这个平台上的作品 ID；new 为空字符串"`
	Title           string                `json:"title" doc:"作品名（同 form.item_name）；更新类的资料里没有 item_name（照网易上的）时是组件名"`
	CreatedBy       *int64                `json:"created_by" doc:"提交人（建草稿的人）的账号 id"`
	CreatorName     string                `json:"creator_name" doc:"提交人现在的显示名；提交人的账号已删除时为空字符串（见 creator_deleted）"`
	CreatorDeleted  bool                  `json:"creator_deleted" doc:"提交人的账号已删除（created_by 为 null）：界面显示「已删除的账号」"`
	SubmittedAt     *int64                `json:"submitted_at" doc:"最近一次提交审批的时刻"`
	ReviewDecision  *string               `json:"review_decision" enum:"returned,approved,cancelled" nullable:"true" doc:"最近一次审批动作：returned 退回、approved 批准、cancelled 审批人撤销；没有过时 null。再提交审批、撤回、提交人自己撤销都不清它"`
	ReviewedBy      *int64                `json:"reviewed_by" doc:"最近一次审批动作（review_decision 说的那一次）的人的账号 id"`
	ReviewerName    string                `json:"reviewer_name" doc:"那个人现在的显示名；他的账号已删除时为空字符串（见 reviewer_deleted）"`
	ReviewerDeleted bool                  `json:"reviewer_deleted" doc:"做最近一次审批动作的人的账号已删除（review_decision 不为 null、reviewed_by 为 null）"`
	ReviewedAt      *int64                `json:"reviewed_at" doc:"那一次的时刻"`
	ReviewNote      string                `json:"review_note" doc:"那一次的意见（退回、撤销的原因，批准时可选）"`
	CreatedAt       int64                 `json:"created_at"`
	UpdatedAt       int64                 `json:"updated_at"`
	EndedAt         *int64                `json:"ended_at" doc:"撤销、传到网易的时刻"`
	FilesPurgedAt   *int64                `json:"files_purged_at" doc:"文件清掉的时刻"`
	Revision        int64                 `json:"revision" doc:"改资料、提交审批、撤回、批准、退回、撤销都要带上"`
	ContentDigest   string                `json:"content_digest" doc:"提交审批那一刻资料和全部文件的摘要；没提交过审批时为空字符串"`
	Files           []submissionFileView  `json:"files" doc:"按编号"`
	Can             submissions.Can       `json:"can" doc:"当前这个人能做的操作。凭个人访问令牌来的按令牌算：只读令牌全为假，令牌永远做不了的（批准、退回、以审批人身份撤销）为假"`
	Blockers        []string              `json:"blockers" doc:"提交审批还差的（只在草稿、已退回时有；按此刻的配置和网易现状算）：item_name、info、package、video（视频、视频封面：新建作品钻石定价时都要有；免费、没选定价方式、更新不要求；只传了其中一个总是挡）、proof（授权证明：资料里 is_original 是 false 时要——新建一律要，更新只在从原创改成非原创时要）、required_images（新建作品、图位配置已读到、有必填图位还没有图）、image_slots（图位配置已读到、有宣传图的图位不在配置里或宽高不符；新建、更新都查）、base_unread（更新类的提交还没读到过网易上的现状）、pri_type_locked（更新改了主类别）、sub_type、mod_second_type、mod_version（没选或不在 options 里）、labels（推荐标签不在 options 里、重复、某组没选、超过 label_limit）、tags（模组标签重名）、price（新建：定价方式、价格、档位不对，免费的带了档位）、discount（限时折扣不对：不是钻石、这一档不能打折、超出 [该档 min_discount, 99]、折后价低于该档 min_diamond、vip_discount 和 discount 不同、起止不是北京日期整天、开始晚于结束、已经结束、新加的一段开始早于今天、几段重叠；更新里和网易上一样的那段不查）、price_locked（更新改了定价方式、价格、档位；不含折扣）、dlc_type（设成了主包——主包那一侧这一版不让设；网易上是主包、这次改成了别的）、dlc_master（副包没指明主包、主包是自己、不在 options.dlc_masters 里）、prerequisite_item_ids（超过 options.prerequisite_limit、是自己、不在 options.prerequisites 里）（这三条只对手机版 add-ons；更新只查改过的）、no_change（只比平台认识的键）、file_missing。资料的值只在 options.status 是 ready 且 supported 时查；更新只查资料里有、并且和现状不一样的键；两个 *_locked 只在有现状快照时查"`
	Send            *submissions.SendView `json:"send" doc:"发往网易的状态和进度（没发过时 null）；凭个人访问令牌也能读"`
	BlockerDetails  map[string]string     `json:"blocker_details,omitempty" doc:"blockers 每个代号的一句话（和提交审批失败时 409 的 detail 同一份文字，如 \"未填：作品名\"、\"不符：折扣：最低 60\"）；没有 blockers 时省略"`
	// 只在详情里有。
	Form       *map[string]json.RawMessage `json:"form,omitempty" doc:"只在详情里：资料。平台认识的键：item_name、info、update_summary、review_note、pri_type、sub_type、mod_second_type、mod_version、label_type_list、tags（[{name, source}]）、price_type、price、price_rank、discount（[{begin_at, end_at, discount, vip_discount}]）、is_original、dlc_type、dlc_master、prerequisite_item_ids；别的键原样保留"`
	FormSchema int                         `json:"form_schema,omitempty" doc:"只在详情里：资料格式的版本（2；上一版建的、还没存过的草稿是 1，存一次变成 2）"`
	Limits     *limitsView                 `json:"limits,omitempty" doc:"只在详情里"`
	Slots      *[]submissions.Slot         `json:"slots,omitempty" doc:"只在详情里：这个账号、平台的宣传图图位（按编号；不含只有 VIP 能用的；required 照网易配置里的必填标记；version 是图位规格的版本，发往网易时带上）。slots_status 不是 ready 时是空数组"`
	// SlotsStatus、SlotsFetchedAt 只在详情里（列表项里没有：SlotsStatus 为空时省略）。
	SlotsStatus    string `json:"slots_status,omitempty" enum:"ready,pending,failed" doc:"只在详情里：图位配置的状态。ready 读到了（slots 为空就是这个平台没有图位）；pending 还没读到（后台读到之前传宣传图不按图位查）；failed 读失败过、还没有能用的配置（同 pending，不查）"`
	SlotsFetchedAt *int64 `json:"slots_fetched_at,omitempty" doc:"只在详情里：图位配置是什么时候从网易读到的（Unix 秒）；还没读到时省略"`
	// Options、Base 只在详情里。
	Options *submissions.FormOptions `json:"options,omitempty" doc:"只在详情里：资料表单的选项（来自网易的公开配置，按这份提交的账号；只支持手机版 add-ons，见 supported）"`
	Base    *submissions.BaseView    `json:"base,omitempty" doc:"只在详情里、只有更新类的提交有（新建作品的没有这个键）：网易上的现状，用来对照；地址只给白名单主机上的"`
	Work    *works.Summary           `json:"work,omitempty" doc:"只在详情里、只给已传到网易（sent）的提交、看的人有 works.operate 时（别的没有这个键）：这件作品此刻在平台记的网易状态、能不能提审 / 撤回提审（can，原因同 GET /api/works/{listing_id}/operations）、最近一次作品操作"`
}

func toSubmissionView(v *submissions.View) submissionView {
	sub := v.Submission
	out := submissionView{ID: sub.ID, Kind: sub.Kind, State: sub.State, AccountID: sub.AccountID, AccountLabel: sub.AccountLabel,
		Platform: sub.Platform, ListingID: sub.ListingID, ComponentID: sub.ComponentID, ComponentName: sub.ComponentName,
		ItemID: sub.ItemID, Title: viewTitle(sub), CreatedBy: sub.CreatedBy, CreatorName: sub.CreatorName, SubmittedAt: sub.SubmittedAt,
		ReviewedBy: sub.ReviewedBy, ReviewerName: sub.ReviewerName, ReviewedAt: sub.ReviewedAt, ReviewNote: sub.ReviewNote,
		ReviewDecision: nullableString(sub.ReviewDecision),
		CreatedAt:      sub.CreatedAt, UpdatedAt: sub.UpdatedAt, EndedAt: sub.EndedAt, FilesPurgedAt: sub.FilesPurgedAt,
		Revision: sub.Revision, ContentDigest: sub.ContentDigest, Files: make([]submissionFileView, 0, len(v.Files)), Can: v.Can,
		Blockers: v.Blockers, BlockerDetails: v.BlockerDetails, CreatorDeleted: sub.CreatedBy == nil, Send: v.Send,
		ReviewerDeleted: sub.ReviewDecision != "" && sub.ReviewedBy == nil}
	for _, f := range v.Files {
		out.Files = append(out.Files, toFileView(f))
	}
	return out
}

// tokenCan 是凭个人访问令牌来的人看到的 can：令牌做不了的一律为假（评审 r7 L1），工具照 can 行事不会撞上 token_not_allowed。
// 范围此刻够不着 uploads.write 的（只读令牌，或者本人没了 uploads.submit）什么都做不了；批准、退回、以审批人身份撤销（要写
// 原因的那种）、要身份确认的，令牌永远做不了（令牌借不到 uploads.review，这里再兜一道）。网页的会话原样返回。
func tokenCan(p *iam.Principal, c submissions.Can) submissions.Can {
	if p == nil || p.TokenID == 0 {
		return c
	}
	if !p.TokenEffective(iam.ScopeUploadsWrite) {
		return submissions.Can{}
	}
	c.Approve, c.Return, c.Delete = false, false, false // 永久删除只接网页的会话
	// 发往网易的动作不接令牌（令牌只能读到发送的状态）。
	c.SendPreview, c.Send, c.SendCommit, c.SendCancel, c.SendCheck, c.SendResolve, c.SendConfirmQueue = false, false, false, false, false, false, false
	if c.CancelNeedsNote {
		c.Cancel, c.CancelNeedsNote = false, false
	}
	return c
}

// detailView 是详情：另带资料、上限、图位和选项（后三块同 form-config，见 formConfigOf）、网易现状。
func (s *Server) detailView(ctx context.Context, v *submissions.View) (*body[submissionView], error) {
	out := toSubmissionView(v)
	out.Can = tokenCan(principalOf(ctx), out.Can)
	form := map[string]json.RawMessage(v.Form)
	if form == nil {
		form = map[string]json.RawMessage{}
	}
	out.Form = &form
	out.FormSchema = v.FormSchema
	cfg, err := s.formConfigOf(ctx, &v.Submission, v.Used)
	if err != nil {
		return nil, err
	}
	out.Limits, out.Slots, out.SlotsStatus, out.SlotsFetchedAt, out.Options = cfg.Limits, cfg.Slots, cfg.SlotsStatus, cfg.SlotsFetchedAt,
		cfg.Options
	if out.Base, err = s.deps.Submissions.BaseFor(ctx, &v.Submission); err != nil {
		return nil, err
	}
	listing := v.ListingID
	if v.Send != nil && v.Send.ListingID != nil {
		listing = v.Send.ListingID
	}
	if out.Work, err = s.workSummary(ctx, v, listing); err != nil {
		return nil, err
	}
	return respond(out), nil
}

// formConfigView 是表单配置：详情里的 limits、slots、slots_status、slots_fetched_at、options 那几块，字段、写法逐字相同
// （submissionView 里的同名字段）。
type formConfigView struct {
	Limits         *limitsView              `json:"limits,omitempty" doc:"各类文件的大小上限、一份提交的合计上限和已用（form-config 里恒为 0）、详情插图最多几个、建议的分片大小"`
	Slots          *[]submissions.Slot      `json:"slots,omitempty" doc:"这个账号、平台的宣传图图位（按编号；不含只有 VIP 能用的；required 照网易配置里的必填标记）。slots_status 不是 ready 时是空数组"`
	SlotsStatus    string                   `json:"slots_status,omitempty" enum:"ready,pending,failed" doc:"图位配置的状态：ready 读到了（slots 为空就是这个平台没有图位）；pending 还没读到；failed 读失败过、还没有能用的配置"`
	SlotsFetchedAt *int64                   `json:"slots_fetched_at,omitempty" doc:"图位配置是什么时候从网易读到的（Unix 秒）；还没读到时省略"`
	Options        *submissions.FormOptions `json:"options,omitempty" doc:"资料表单的选项（来自网易的公开配置，按账号；只支持手机版 add-ons，见 supported）"`
}

// formConfigOf 算一份提交（或建草稿前的模板，submissions.DraftTemplate）的表单配置：详情和 form-config 共用这一段，命令行
// 在建草稿之前拿到的和建了之后详情里给的一样。used 是这份提交现有文件的合计（模板是 0）。
func (s *Server) formConfigOf(ctx context.Context, sub *submissions.Submission, used int64) (formConfigView, error) {
	files := map[string]int64{}
	for _, r := range submissions.Roles {
		files[r] = submissions.FileLimit(r)
	}
	out := formConfigView{Limits: &limitsView{Files: files, Submission: submissions.MaxSubmissionBytes, Used: used,
		DetailImages: submissions.MaxDetailImages, ChunkSize: submissions.ChunkSize, MaxChunkSize: submissions.MaxChunkSize}}
	set, err := s.deps.Submissions.SlotsFor(ctx, sub.AccountID, sub.Platform)
	if err != nil {
		return formConfigView{}, err
	}
	out.Slots, out.SlotsStatus, out.SlotsFetchedAt = &set.Slots, set.Status, set.FetchedAt
	opts, err := s.deps.Submissions.OptionsFor(ctx, sub)
	if err != nil {
		return formConfigView{}, err
	}
	out.Options = &opts
	return out, nil
}

type formConfigInput struct {
	AccountID int64  `query:"account_id" required:"true" doc:"网易账号（options 里 accounts 的 id）"`
	Platform  string `query:"platform" required:"true" enum:"pe,pc" doc:"pe 手机版，pc 电脑版"`
	Kind      string `query:"kind" required:"true" enum:"new,update" doc:"new 新建作品、update 更新已有上架项"`
}

func (s *Server) submissionFormConfig(ctx context.Context, in *formConfigInput) (*body[formConfigView], error) {
	tmpl, err := s.deps.Submissions.DraftTemplate(ctx, s.uploadActor(ctx), in.Kind, in.AccountID, in.Platform)
	if err != nil {
		return nil, err
	}
	cfg, err := s.formConfigOf(ctx, tmpl, 0)
	if err != nil {
		return nil, err
	}
	return respond(cfg), nil
}

func (s *Server) refreshSubmissionBase(ctx context.Context, in *submissionIDInput) (*body[submissionView], error) {
	v, err := s.deps.Submissions.RefreshBase(ctx, s.uploadActor(ctx), in.SubmissionID)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

// ───────────────────────── 提交单 ─────────────────────────

type submissionPageView struct {
	Items        []submissionView `json:"items"`
	NextBeforeID *int64           `json:"next_before_id" doc:"还有更早的时，把它作为下一页的 before_id；没有了为 null"`
}

type submissionListInput struct {
	State    string `query:"state" enum:"draft,pending,returned,approved,cancelled,sending,sent,confirm_queue,unknown,failed" doc:"只看这个状态"`
	Mine     bool   `query:"mine" doc:"只看自己建的"`
	BeforeID int64  `query:"before_id" minimum:"0" doc:"翻页位置：只取编号比它小的"`
	Limit    int    `query:"limit" minimum:"1" maximum:"50" default:"50" doc:"每页条数，1–50，默认 50"`
}

func (s *Server) listSubmissions(ctx context.Context, in *submissionListInput) (*body[submissionPageView], error) {
	page, err := s.deps.Submissions.List(ctx, s.uploadActor(ctx), submissions.ListFilter{State: in.State, Mine: in.Mine,
		BeforeID: in.BeforeID, Limit: in.Limit})
	if err != nil {
		return nil, err
	}
	out := submissionPageView{Items: make([]submissionView, 0, len(page.Items)), NextBeforeID: page.NextBeforeID}
	for _, v := range page.Items {
		item := toSubmissionView(v)
		item.Can = tokenCan(principalOf(ctx), item.Can)
		// 列表里的文件不带 meta、sha256（评审 M1：一页的回答要有上限；资源包的 meta 最大 64 KiB，在详情里看）。
		for i := range item.Files {
			item.Files[i].Meta, item.Files[i].SHA256 = nil, ""
		}
		out.Items = append(out.Items, item)
	}
	return respond(out), nil
}

type createSubmissionInput struct {
	Body struct {
		Kind      string `json:"kind" enum:"new,update"`
		AccountID int64  `json:"account_id"`
		Platform  string `json:"platform" enum:"pe,pc" doc:"pe 手机版，pc 电脑版"`
		ListingID *int64 `json:"listing_id,omitempty" nullable:"true" doc:"update 必填：要更新的上架项（options 里的 listing_id）；new 不带"`
	}
}

func (s *Server) createSubmission(ctx context.Context, in *createSubmissionInput) (*body[submissionView], error) {
	a, err := s.uploadActorWithComponents(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.deps.Submissions.Create(ctx, a, submissions.CreateInput{Kind: in.Body.Kind, AccountID: in.Body.AccountID,
		Platform: in.Body.Platform, ListingID: in.Body.ListingID})
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

type submissionOptionsView struct {
	Accounts []optionAccountView `json:"accounts" doc:"启用中的网易账号，按平台里的顺序"`
	Listings []optionListingView `json:"listings" doc:"能更新的上架项，按账号、组件、手机版在前"`
}

type optionAccountView struct {
	ID    int64  `json:"id"`
	Label string `json:"label"`
}

type optionListingView struct {
	ID                int64  `json:"id" doc:"上架项的编号（建草稿时的 listing_id）"`
	AccountID         int64  `json:"account_id"`
	Platform          string `json:"platform" enum:"pe,pc"`
	ComponentID       int64  `json:"component_id"`
	ComponentName     string `json:"component_name" doc:"网易侧的作品名；可能为空，界面退回显示 item_id"`
	ItemID            string `json:"item_id" doc:"这个平台上的作品 ID"`
	Status            string `json:"status" doc:"网易侧的状态原文"`
	HasOpenSubmission bool   `json:"has_open_submission" doc:"这个上架项已有一份没结束的提交（再建会 409 submission_open）"`
	OpenSubmissionID  *int64 `json:"open_submission_id" doc:"那份提交的编号：只在当前这个人看得到它时给，否则（以及没有时）为 null"`
}

func (s *Server) submissionOptions(ctx context.Context, _ *struct{}) (*body[submissionOptionsView], error) {
	a, err := s.uploadActorWithComponents(ctx)
	if err != nil {
		return nil, err
	}
	o, err := s.deps.Submissions.Options(ctx, a)
	if err != nil {
		return nil, err
	}
	out := submissionOptionsView{Accounts: make([]optionAccountView, 0, len(o.Accounts)), Listings: make([]optionListingView, 0, len(o.Listings))}
	for _, acc := range o.Accounts {
		out.Accounts = append(out.Accounts, optionAccountView{ID: acc.ID, Label: acc.Label})
	}
	for _, l := range o.Listings {
		out.Listings = append(out.Listings, optionListingView{ID: l.ListingID, AccountID: l.AccountID, Platform: l.Platform,
			ComponentID: l.ComponentID, ComponentName: l.ComponentName, ItemID: l.ItemID, Status: l.Status,
			HasOpenSubmission: l.HasOpenSubmission, OpenSubmissionID: l.OpenSubmissionID})
	}
	return respond(out), nil
}

type submissionIDInput struct {
	SubmissionID int64 `path:"submission_id"`
}

func (s *Server) getSubmission(ctx context.Context, in *submissionIDInput) (*body[submissionView], error) {
	v, err := s.deps.Submissions.Get(ctx, s.uploadActor(ctx), in.SubmissionID)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

type updateFormInput struct {
	SubmissionID int64 `path:"submission_id"`
	Body         struct {
		Revision int64                      `json:"revision" doc:"看到的那一版"`
		Form     map[string]json.RawMessage `json:"form" doc:"要改的键；值为 null 是删掉这个键"`
	}
}

func (s *Server) updateSubmissionForm(ctx context.Context, in *updateFormInput) (*body[submissionView], error) {
	v, err := s.deps.Submissions.UpdateForm(ctx, s.uploadActor(ctx), in.SubmissionID, in.Body.Revision, in.Body.Form)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

type revisionInput struct {
	SubmissionID int64 `path:"submission_id"`
	Body         struct {
		Revision int64 `json:"revision" doc:"看到的那一版；对不上 409 revision_conflict"`
	}
}

func (s *Server) submitSubmission(ctx context.Context, in *revisionInput) (*body[submissionView], error) {
	v, err := s.deps.Submissions.Submit(ctx, s.uploadActor(ctx), in.SubmissionID, in.Body.Revision)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

func (s *Server) withdrawSubmission(ctx context.Context, in *revisionInput) (*body[submissionView], error) {
	v, err := s.deps.Submissions.Withdraw(ctx, s.uploadActor(ctx), in.SubmissionID, in.Body.Revision)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

type noteInput struct {
	SubmissionID int64 `path:"submission_id"`
	Body         struct {
		Revision int64  `json:"revision" doc:"看到的那一版；对不上 409 revision_conflict"`
		Note     string `json:"note,omitempty" doc:"审批意见，最多 1000 字；退回、撤销已批准的必填"`
	}
}

func (s *Server) approveSubmission(ctx context.Context, in *noteInput) (*body[submissionView], error) {
	a := s.uploadActor(ctx)
	// 先回答不用确认身份就能判定的拒绝（看不到、状态不对、不能批自己的……；联调：别让人先确认身份、确认完才说不能批），
	// 再要身份确认（被要求确认时什么都还没做，确认之后原样重发），最后批准（它照样再查一遍）。
	if err := s.deps.Submissions.CheckApprove(ctx, a, in.SubmissionID, in.Body.Revision, in.Body.Note); err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	v, err := s.deps.Submissions.Approve(ctx, a, in.SubmissionID, in.Body.Revision, in.Body.Note)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

func (s *Server) returnSubmission(ctx context.Context, in *noteInput) (*body[submissionView], error) {
	v, err := s.deps.Submissions.Return(ctx, s.uploadActor(ctx), in.SubmissionID, in.Body.Revision, in.Body.Note)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

func (s *Server) cancelSubmission(ctx context.Context, in *noteInput) (*body[submissionView], error) {
	a := s.uploadActor(ctx)
	if principalOf(ctx).TokenID != 0 {
		// 个人访问令牌只走提交人撤销自己的草稿、待审批、已退回这一支：看不到 404、revision 对不上 409 照常先回答，会以审批人
		// 身份撤销的（要写原因、要身份确认的那几种）一律 403 token_not_allowed。之后按没有审批权的人走：判定之后刚好被批准了的，
		// 也落不到审批人那一支（Cancel 回 409 bad_state）。
		reviewer, err := s.deps.Submissions.CancelsAsReviewer(ctx, a, in.SubmissionID, in.Body.Revision)
		if err != nil {
			return nil, err
		}
		if reviewer {
			return nil, iam.ErrTokenNotAllowed()
		}
		a.Review = false
	}
	// 撤销已批准的要先做身份确认（评审 L1，同批准）。先回答不用确认身份就能判定的（看不到、状态不对、没写原因……；联调），
	// 是以审批人身份撤销已批准的才要求确认，确认之前什么都不写。判定之后、撤销之前刚好被批准了的，业务包按"没确认"回 403
	// reauth_required（confirmed 只在这里确认过时为真）。
	reauth, err := s.deps.Submissions.CheckCancel(ctx, a, in.SubmissionID, in.Body.Revision, in.Body.Note)
	if err != nil {
		return nil, err
	}
	if reauth {
		if err := s.requireStepUp(ctx); err != nil {
			return nil, err
		}
	}
	v, err := s.deps.Submissions.Cancel(ctx, a, in.SubmissionID, in.Body.Revision, in.Body.Note, reauth)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

func (s *Server) deleteSubmission(ctx context.Context, in *submissionIDInput) (*body[okBody], error) {
	if err := s.deps.Submissions.Delete(ctx, s.uploadActor(ctx), in.SubmissionID); err != nil {
		return nil, err
	}
	return okResponse(), nil
}

type deleteCancelledInput struct {
	Mine bool `query:"mine" default:"true" doc:"不带或 true：只删自己建的；false：有 uploads.review 的人删全部人的（没有审批权的照样只删自己的）"`
}

// deletedSubmissionsView 是批量删除的回答。
type deletedSubmissionsView struct {
	Deleted   int     `json:"deleted" doc:"删掉了几份"`
	IDs       []int64 `json:"ids" doc:"删掉的提交编号，从小到大"`
	Remaining int     `json:"remaining" doc:"还剩几份能删的（一次最多 500 份）；不为 0 时再调一次"`
}

func (s *Server) deleteCancelledSubmissions(ctx context.Context, in *deleteCancelledInput) (*body[deletedSubmissionsView], error) {
	res, err := s.deps.Submissions.DeleteCancelled(ctx, s.uploadActor(ctx), !in.Mine)
	if err != nil {
		return nil, err
	}
	return respond(deletedSubmissionsView{Deleted: len(res.IDs), IDs: res.IDs, Remaining: res.Remaining}), nil
}

// ───────────────────────── 文件 ─────────────────────────

// uploadView 是一个上传会话。
type uploadView struct {
	UploadID     string `json:"upload_id" doc:"会话编号（随机、不可猜）：后面的请求都用它"`
	SubmissionID int64  `json:"submission_id"`
	Role         string `json:"role" enum:"package,image,video,video_cover,proof,detail_image,pc_image"`
	Slot         *int   `json:"slot"`
	Name         string `json:"name"`
	Size         int64  `json:"size" doc:"声明的大小（字节）"`
	Received     int64  `json:"received" doc:"服务端已经收到的字节数：下一片的 offset"`
	ExpiresAt    int64  `json:"expires_at" doc:"这个时刻之前没有进度就作废：建会话、每收到一片都续到一小时之后（从建会话算起最长 24 小时），所以会随着传而变"`
	ChunkSize    int64  `json:"chunk_size" doc:"建议的分片大小（字节）"`
	MaxChunkSize int64  `json:"max_chunk_size" doc:"一片最多多少字节"`
}

func toUploadView(u *submissions.Upload) uploadView {
	return uploadView{UploadID: u.ID, SubmissionID: u.SubmissionID, Role: u.Role, Slot: u.Slot, Name: u.Name, Size: u.Size,
		Received: u.Received, ExpiresAt: u.ExpiresAt, ChunkSize: submissions.ChunkSize, MaxChunkSize: submissions.MaxChunkSize}
}

type beginUploadInput struct {
	SubmissionID int64 `path:"submission_id"`
	Body         struct {
		Role   string `json:"role" enum:"package,image,video,video_cover,proof,detail_image,pc_image"`
		Slot   *int   `json:"slot,omitempty" nullable:"true" doc:"宣传图的图位编号（0–99999；图位配置读到了时要是详情 slots 里的一个，不是 400 bad_slot）；别的用途不带"`
		Name   string `json:"name" doc:"原文件名（只用来显示；扩展名要和用途对得上）"`
		Size   int64  `json:"size" doc:"文件大小（字节）"`
		SHA256 string `json:"sha256,omitempty" doc:"可选：整个文件的 SHA-256（64 位十六进制），结束时核对"`
	}
}

func (s *Server) beginUpload(ctx context.Context, in *beginUploadInput) (*body[uploadView], error) {
	u, err := s.deps.Submissions.Begin(ctx, s.uploadActor(ctx), in.SubmissionID, submissions.BeginInput{Role: in.Body.Role,
		Slot: in.Body.Slot, Name: in.Body.Name, Size: in.Body.Size, SHA256: in.Body.SHA256})
	if err != nil {
		return nil, err
	}
	return respond(toUploadView(u)), nil
}

type uploadIDInput struct {
	UploadID string `path:"upload_id" maxLength:"64"`
}

func (s *Server) getUpload(ctx context.Context, in *uploadIDInput) (*body[uploadView], error) {
	u, err := s.deps.Submissions.Status(ctx, s.uploadActor(ctx), in.UploadID)
	if err != nil {
		return nil, err
	}
	return respond(toUploadView(u)), nil
}

func (s *Server) completeUpload(ctx context.Context, in *uploadIDInput) (*body[submissionFileView], error) {
	f, revision, err := s.deps.Submissions.Complete(ctx, s.uploadActor(ctx), in.UploadID)
	if err != nil {
		return nil, err
	}
	v := toFileView(*f)
	v.SubmissionRevision = revision
	return respond(v), nil
}

func (s *Server) abandonUpload(ctx context.Context, in *uploadIDInput) (*body[okBody], error) {
	if err := s.deps.Submissions.Abandon(ctx, s.uploadActor(ctx), in.UploadID); err != nil {
		return nil, err
	}
	return okResponse(), nil
}

type submissionFileInput struct {
	SubmissionID int64 `path:"submission_id"`
	FileID       int64 `path:"file_id"`
}

type revisionView struct {
	Revision int64 `json:"revision" doc:"提交新的 revision"`
}

func (s *Server) deleteSubmissionFile(ctx context.Context, in *submissionFileInput) (*body[revisionView], error) {
	rev, err := s.deps.Submissions.DeleteFile(ctx, s.uploadActor(ctx), in.SubmissionID, in.FileID)
	if err != nil {
		return nil, err
	}
	return respond(revisionView{Revision: rev}), nil
}

// chunkView 是传完一片的回答。
type chunkView struct {
	Received int64 `json:"received"`
	Size     int64 `json:"size"`
}

// putUploadChunk 传一片（不经过 Huma：边读请求体边写盘、边算 SHA-256）。先占并发的名额，再读请求体。
func (s *Server) putUploadChunk(w http.ResponseWriter, r *http.Request) error {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != "application/octet-stream" {
			return newHTTPError(http.StatusUnsupportedMediaType, "unsupported_media_type", "分片要用 application/octet-stream")
		}
	}
	raw := r.URL.Query().Get("offset")
	offset, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || offset < 0 {
		return errInvalidInput("请求参数不正确：偏移（query.offset）") // paramLabels 里的 offset 是列表的"跳过条数"
	}
	ctx := r.Context()
	release, err := s.deps.Submissions.Gate.Acquire(principalOf(ctx).UserID)
	if err != nil {
		return err
	}
	defer release()
	// 读请求体按最低速率判死（评审 L3）：服务的读超时（30 秒）从读请求头算起，两片同时传时每片约 175 KB/s，4 MiB 要二十多秒；
	// 拿到名额之后改成每收到 ChunkIdleBytes 把读期限续到"现在 + chunkIdle"。慢慢挤的、断了的连接在 chunkIdle 里没满一块就断，
	// 名额马上放掉（设不了期限的——测试里的 ResponseRecorder——照旧）。
	body := newMinRateReader(r.Body, http.NewResponseController(w).SetReadDeadline, s.chunkIdle, submissions.ChunkIdleBytes)
	res, err := s.deps.Submissions.WriteChunk(ctx, s.uploadActor(ctx), r.PathValue("upload_id"), offset, body)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	return writeJSON(w, chunkView{Received: res.Received, Size: res.Size})
}

// getSubmissionFile 取文件（不经过 Huma：http.ServeContent 处理 Range）。
func (s *Server) getSubmissionFile(w http.ResponseWriter, r *http.Request) error {
	sid, err1 := strconv.ParseInt(r.PathValue("submission_id"), 10, 64)
	fid, err2 := strconv.ParseInt(r.PathValue("file_id"), 10, 64)
	if err1 != nil || err2 != nil || sid <= 0 || fid <= 0 {
		return newHTTPError(http.StatusNotFound, "not_found", "文件不存在")
	}
	ctx := r.Context()
	f, fh, err := s.deps.Submissions.OpenFile(ctx, s.uploadActor(ctx), sid, fid)
	if err != nil {
		return err
	}
	defer fh.Close()
	// 资源包、视频每人同时最多 MaxDownloadsPerUser 个（评审 L4），多的 429 download_busy。图片不占名额（复查 N2：审批页
	// 一次要显示几十张图，浏览器对 <img> 的 429 不会重试），每个 ≤ 10 MB，只靠下面的写期限兜底。
	if submissions.BigDownload(f.Role) {
		release, err := s.deps.Submissions.Downloads.Acquire(principalOf(ctx).UserID)
		if err != nil {
			return err
		}
		defer release()
	}
	inline := r.URL.Query().Get("download") != "1" &&
		(strings.HasPrefix(f.ContentType, "image/") || strings.HasPrefix(f.ContentType, "video/"))
	h := w.Header()
	h.Set("Content-Type", f.ContentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Disposition", contentDisposition(inline, f.Name))
	// 写期限按最低速率续（评审 L4）：服务的写超时是 2 分钟，经中转下一个 200 MiB 的资源包要十分钟；每写出
	// DownloadIdleBytes 把写期限续到"现在 + downloadIdle"，低于 16 KiB/s 持续 30 秒就断。Range 请求照常。
	out := newMinRateWriter(w, http.NewResponseController(w).SetWriteDeadline, s.downloadIdle, submissions.DownloadIdleBytes)
	http.ServeContent(out, r, "", time.Time{}, fh)
	return nil
}

// contentDisposition 是 inline / attachment 加文件名：filename 是只含安全 ASCII 的退路（别的字符换成 _），filename* 按
// RFC 5987 写 UTF-8 原名。
func contentDisposition(inline bool, name string) string {
	kind := "attachment"
	if inline {
		kind = "inline"
	}
	var ascii strings.Builder
	for _, r := range name {
		if r >= 0x20 && r < 0x7f && r != '"' && r != '\\' && r != '%' && r != ';' {
			ascii.WriteRune(r)
		} else {
			ascii.WriteByte('_')
		}
	}
	return kind + `; filename="` + ascii.String() + `"; filename*=UTF-8''` + rfc5987(name)
}

// rfc5987 按 RFC 5987 的 attr-char 编码：字母、数字和 !#$&+-.^_`|~ 原样，别的字节写成 %XX。
func rfc5987(s string) string {
	const ok = "!#$&+-.^_`|~"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(ok, c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(strconv.FormatInt(int64(c)>>4, 16)) + strings.ToUpper(strconv.FormatInt(int64(c)&15, 16)))
		}
	}
	return b.String()
}
