package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/submissions"
	"arris/internal/works"
)

// 接口组「作品操作」（二期 2.5，规则在 internal/works）：对网易上的一件作品提审、撤回提审、挂到主包（b85）。都要 works.operate（特权），不接个人
// 访问令牌。发起、确认排队、定结论要身份确认：先回答不用确认身份就能判定的拒绝（403 / 404 / 400 / 409），再要身份确认（403
// reauth_required，什么都没改）。真的往网易发在后台做（发之前先读一次作品列表、按最新状态再判断），GET 看进度。

const groupWorks = "作品操作"

func (s *Server) routesWorks(api huma.API) {
	// 都要 works.operate：有它就是全部作品、全部网易账号，不看账号 / 组件范围（r11 L3）。
	operate := need("works.operate")
	op := func(method, path, summary, desc string) huma.Operation {
		return s.op(huma.Operation{Method: method, Path: path, Summary: summary, Description: desc, Tags: []string{groupWorks}}, operate)
	}
	huma.Register(api, op(http.MethodGet, "/api/works/{listing_id}/operations", "作品此刻能做的操作和最近的操作",
		"给出平台记的这件作品（上架项）在网易上的状态、apply_review_time（最近一次读到的作品列表）；can：能不能提审、撤回提审，"+
			"挂到主包（按平台记的算，主包选哪件另查），不能时 can.blockers 里按种类给出原因（代号见 blockers 的说明）；master_candidates："+
			"挂到主包能选的主包；dlc：平台确认过的主包 / 副包（最近一次做成了的挂到主包，不为 null 就是主包已挂）；operations：最近的操作，"+
			"新的在前（limit 默认 20、最多 100；before 给上一页最后一条的 id 往前翻，has_more 说还有没有）。作品不存在 404。不发任何请求。"), s.listWorkOperations)
	huma.Register(api, op(http.MethodGet, "/api/works/{listing_id}/operations/{operation_id}", "一次作品操作",
		"后台在发时轮询它看状态。不是这件作品的操作 404。error_code：没发就停下的（failed）是 sender_unavailable、list_failed、"+
			"list_incomplete、listing_missing、status_not_allowed、account_busy、submission_open、operation_open、stale_pending（排了超过 "+
			"10 分钟还没开始发：要做就重新发起；确认排队之后的回到 queue_confirm），挂到主包另有预览的那些代号；发了的："+
			"netease_rejected（rejected）、netease_no_login / netease_unavailable（failed，没到网易）、write_unknown、interrupted、"+
			"not_reflected、queue_again、changed_before_confirm、slaves_missing（挂到主包：主包名下原有的副包少了，missing 列出；"+
			"unknown）、need_check_apply（queue_confirm）、already_attached（挂到主包：读到已经挂在这个主包下了，没发，done）。"), s.getWorkOperation)
	huma.Register(api, op(http.MethodPost, "/api/works/{listing_id}/operations/preview", "作品操作预览",
		"提审、撤回提审：不发任何请求——方法、路径、要发的正文、此刻挡住的原因（按平台记的状态；后台真的发之前按刚读到的再判断一次）、"+
			"这种操作能在哪些状态下做、没有实证的写法（unverified）。挂到主包（kind attach_master，带 master_item_id 或 submission_id）："+
			"**会发读请求、不发写请求**——走账号的队列读作品列表（要完整：主包在架、这件 init）、这件作品的详情（dlc_type 是 off）、"+
			"最后读主包的详情（dlc_type 是 master、名单是不空的对象数组、dlc_info.master 指向它自己、名字取得到——dlc_info.master.item_name，"+
			"空时用顶层 item_name——否则 master_shape_unknown），读不下去的后面就不读（reads 列出读了哪几样）；给出 POST …/update、"+
			"要发的 dlc_info（名单每一项原文、先后不变，末尾自己；body 为 null，other_keys 说别的键怎么来）、主包和它此刻的名单"+
			"（master：每项在不在本账号的作品列表里、状态）、list_digest（名单的摘要，发起时原样带回）、lost（以前挂过、在作品列表里、"+
			"此刻不在名单里的副包；有的时候 blockers 里有 master_lost_slaves，带 lost_acknowledged 预览时不列）、挡住的原因。kind 不对 400 bad_kind，审核备注不合规 400 bad_note（最多 500 字、不能有 HTML "+
			"标签和控制字符；撤回提审、挂到主包不带备注），主包不对 400 bad_master。删除、上架、预约上架、取消预约（kind delete、online、"+
			"appoint_online、cancel_appoint）：**会发读请求**——读作品列表（要完整）、这件作品的详情，给出 work（作品名、平台、列表里的"+
			"状态、详情的 item_real_status、online_time / first_online_time、预约时刻、定价 price_type / price / price_rank、主包 / 副包、"+
			"前置）、要发的正文（删除不带：body 为 null）、挡住的原因；预约带了 appoint_time 时给出发给网易的写法（appoint_time）。"+
			"自测（self_test，可带 pass_check）、取消自测（cancel_self_test）：同提审，不发请求；自测另给 self_test_modes（机审自测 / 免机审自测的"+
			"叫法和出处）。改价（change_price，可带 price_rank、confirm_price）：**会发读请求**——读作品列表、这件作品的详情，work 里是现价"+
			"（price_type、price、price_rank）、是不是副包、sync_pc；price_ranks 是这个账号钻石定价的全部档位（表单配置），price_choices 是此刻"+
			"能改成的（下标、价格两种口径都和现在相邻的档），price_rules 是网易的改价规矩（改后 24 小时才能再改、30 天最多 3 次）和平台记得的"+
			"上一次改价、近 30 天的次数、最早可以再改的时刻，带了 price_rank 时 price_new 是要改成的、body 是要发的正文（POST …/change_price）；"+
			"挡住的原因另有 price_type_fixed、price_unchanged、price_step_too_large、has_discount、has_channel_price、price_shape_unknown、"+
			"price_options_unavailable、price_table_mismatch、price_cooldown、price_quota；档位不存在 400 bad_price，confirm_price 和档位的钻石数"+
			"不等 400 bad_confirm_price。"), s.previewWorkOperation)
	huma.Register(api, op(http.MethodPost, "/api/works/{listing_id}/operations", "发起作品操作",
		"要身份确认。kind：apply_review（提审，带可选的 note 审核备注）、cancel_review（撤回提审）、attach_master（挂到主包：带 "+
			"master_item_id；不带时取 submission_id 那份提交资料里的 dlc_master；主包要在 master_candidates 里）；submission_id 可选："+
			"从哪份已传到网易的提交上点的（要是这件作品的、state sent 的，否则 400 bad_submission）。主包没给、不是 19 位编号、是自己，"+
			"或者别的种类带了 master_item_id：400 bad_master。不能做 409 work_blocked（reasons 是代号：sender_unavailable、"+
			"not_supported、listing_missing、account_inactive、status_unknown、status_not_allowed、account_busy、submission_open、"+
			"operation_open、master_not_candidate、already_attached）。落库成 pending 就回答；后台读作品列表（走账号的队列），按读到的最新状态再判断，"+
			"能做才发（只发一次），结果见 state、error_code。挂到主包：发起时要带预览给的 list_digest（缺了或不是 64 位小写十六进制 400 "+
			"bad_list_digest），可带 lost_acknowledged；主包的名字先从候选里填上（master_name），读到详情后换成详情里的。后台按预览的"+
			"先后再读一遍，任何一条不满足就不发（同预览的代号，记成 failed）；读到的名单和 list_digest 对不上 → failed list_changed"+
			"（重新预览）；以前挂过的副包此刻不在名单里、没放行 → failed master_lost_slaves。写之前记下主包和名单每一项的状态"+
			"（list_before 每项的 in_list、status）。网易接受后读作品列表、主包和这件：原有的、写之前在作品列表里的副包少了 → unknown"+
			"（slaves_missing，发通知 dlc_slaves_missing）；主包或原有副包的状态、提审时刻、主包的 item_version 变了 → unknown"+
			"（related_changed，related_changed[] 是变了的，发通知 dlc_related_changed）；只有写之前就不在作品列表里的残留不见了 → "+
			"照样 done（residue_dropped[] 给人看，不发通知）；被拒之后再读失败 → unknown rejected_unverified（可以核对）。"+
			"删除（delete，DELETE items/categories/pe/{作品}，不带正文）：要带 confirm_name（预览里 work.name 的作品名；发起时只看不空、不超过 "+
			"200 个字，否则 400 bad_confirm_name）；"+
			"后台读完整的列表和详情：状态 init、item_real_status 99、没有上架时刻（否则 failed status_not_allowed）、不是主包（has_slaves）、"+
			"不是副包（is_slave）、紧挨着写之前读的详情里的名字逐字等于 confirm_name（不等 failed name_changed，没发）才发；删完读列表看它不在了 → done（上架项走\"从列表里消失\""+
			"那条路；流水、组件、提交都不删；之后这件作品不能再做任何作品操作：deleted_on_netease），还在 → unknown not_reflected。"+
			"上架（online，PUT …/online，正文 {\"op_platform\":\"all\"}）、预约上架（appoint_online，带 appoint_time，PUT …/appoint_online，"+
			"正文 {\"appoint_online_time\": \"YYYY-MM-DD HH:MM:00\", \"op_platform\":\"all\"}）：只对 accept；取消预约（cancel_appoint，同一条"+
			"路径，appoint_online_time 为 null）：对已经预约的（状态 appoint_online，或 accept 且有预约时刻；accept 而没有预约 → no_appointment）。"+
			"后台读到的状态不对 → failed status_not_allowed；预约的时刻已经过了 → failed "+
			"appoint_time_passed；写完读列表：上架看状态变成 online、预约看 appoint_online_time 是发出去的那一刻（或状态 appoint_online）、"+
			"取消看预约时刻没了、状态回到 accept → done，否则 unknown not_reflected；预约后列表给的时刻不是发出去的那一刻 → unknown "+
			"appoint_time_mismatch（读到的在 appoint_online_time_after）；取消预约之后状态变成 online → unknown unexpected_online。删除另挡："+
			"dlc_info 缺了或认不出（self_shape_unknown）、是主包而名单读不出（has_slaves）、同步过电脑版（has_pc_twin；预览的 work.sync_pc）。"+
			"这三种都没有实证（见 unverified）。"+
			"自测（self_test，可带 pass_check：false 机审自测、true 免机审自测）：只对 init，PUT …/self-test-apply，正文 "+
			"{\"is_check_apply\": false, \"self_test_pass_check\": pass_check}；网易要排队确认时 queue_confirm（同提审：离第一次请求 3 分钟之后"+
			"确认排队、带 is_check_apply: true 再发）；写完读列表状态变成 self_test / self_test_prepare → done，否则 unknown not_reflected。"+
			"取消自测（cancel_self_test）：对 self_test、self_test_prepare，PUT …/cancel_self_test，正文 {}；写完读列表回到 init → done。"+
			"改价（change_price）：要带 price_rank、confirm_price（新价的钻石数，要等于那一档的钻石数：400 bad_price / bad_confirm_price）；"+
			"只对已上架、定价方式是钻石的作品（price_type_fixed），表单配置没读到 price_options_unavailable，平台记的现价同档 price_unchanged、"+
			"两种口径不都相邻 price_step_too_large（一次只能调一档）、平台 24 小时内做成过改价 price_cooldown、近 30 天做成了 3 次 price_quota。"+
			"后台写之前档位表太旧就现读一次（读不成 price_options_unavailable），读列表和详情再判断一次（另有 has_discount、has_channel_price、"+
			"price_shape_unknown、price_table_mismatch），记下写之前的定价（price_before），POST …/change_price，正文 {\"price\", \"price_rank\", \"price_type\": \"diamond\"}；"+
			"写完读详情：三个价格字段都等于发出去的 → done，都还是写之前的 → unknown not_reflected，变成了别的值 → unknown price_mismatch"+
			"（读到的在 price_after）；读到的状态和写之前不一样时 status_changed 为真。"), s.startWorkOperation)
	huma.Register(api, op(http.MethodPost, "/api/works/{listing_id}/operations/{operation_id}/confirm-queue", "确认排队、再发一次",
		"只对等确认排队（queue_confirm）的提审、自测。要身份确认。离第一次请求不到 3 分钟 409 confirm_too_soon（带 Retry-After；最早的时刻"+
			"是操作的 confirm_after）——第一次遇到先别确认：先在网易的网页上看这件是不是已经在排队 / 审核。同样的审核备注带 "+
			"is_check_apply: true 再发一次（后台，结果同发起）；再发之前先读作品列表，状态或 apply_review_time 和第一次发之前不一样了"+
			"就不发、转成结果不明（error_code changed_before_confirm）。"+
			"确认框里的排队长度是这次操作的 queue_length。这一步的语义没有在真机上核实（见 unverified）。状态不对 409 bad_state，"+
			"账号在写等 409 work_blocked。"), s.confirmWorkQueue)
	huma.Register(api, op(http.MethodPost, "/api/works/{listing_id}/operations/{operation_id}/check", "核对作品操作",
		"结果不明（unknown）、等确认排队（queue_confirm）时。只读网易（读作品列表，走账号的队列）：这件作品此刻的状态、"+
			"apply_review_time 和第一次发之前的比——提审：apply_review_time 变了、或者状态进了审核中 / 待上架 → effective；都没变 → "+
			"not_effective；撤回：状态不再是审核中 → effective；都没变 → not_effective；别的 unclear（看不出来：由人在网易的网页上看过"+
			"之后定结论，见 resolve）；作品列表不完整、没看到这件 → "+
			"409 list_incomplete（这次不记，过一会儿再核对）。挂到主包读作品列表、主包和这件作品的详情：这件 dlc_type 是 slave、"+
			"master 指向主包、主包名单里有它 → effective；这件 dlc_type 是 off、主包名单里没有它 → not_effective；别的 unclear；"+
			"list_before 里不在主包此刻名单里的，写之前在作品列表里的放进 check.missing、不在的（残留）放进 check.residue_dropped；"+
			"主包和原有副包和写之前比变了的放进 check.related_changed。三样每次都照这次读到的改操作上的同名字段（少了的回来了就清掉）；"+
			"还没定结论的，error_code 跟着改（slaves_missing、related_changed），第一次看到时发通知。已经定成生效、missing 不空的挂到"+
			"主包也能核对（can.check 为真：看少了的回来了没有，回来了作品的 dlc.has_missing 变假）。结果在 check 里。状态不对 409 bad_state；网易读不了时同读接口的错误（409 netease_unavailable、502 "+
			"netease_error）。"), s.checkWorkOperation)
	huma.Register(api, op(http.MethodPost, "/api/works/{listing_id}/operations/{operation_id}/resolve", "作品操作定结论",
		"结果不明、等确认排队、核对过之后。要身份确认（先回答不用确认就能判定的拒绝）。decision：done（生效了：最近一次核对是 "+
			"effective，否则 409 check_not_effective）；not_done（没生效：最近一次核对是 not_effective，否则 409 check_not_conclusive；"+
			"离那一次写不到 10 分钟 409 resolve_too_soon，带 Retry-After；核对是在那之前做的 409 check_too_early）。没核对 409 "+
			"check_required，decision 不对 400 bad_decision，状态不对 409 bad_state。最近一次核对看不出来（unclear）时 done、not_done 都能"+
			"定（can.resolve_needs_web 为真）：要带 confirmed_on_netease_web: true（先在网易的网页上看过这件作品；没带 400 "+
			"confirmation_required），离那一次写不到 10 分钟 409 resolve_too_soon（带 Retry-After），审计记下当时核对读到的状态、"+
			"apply_review_time 和原因。挂到主包、操作的 missing 不空时，done、not_done 都要带 missing_acknowledged: true（没带 409 "+
			"missing_unacknowledged，reasons 是少了的作品编号），审计记下当时的 missing，作品的 dlc.has_missing 为真。定结论之后 "+
			"error_code 清空（原来的在 resolved_from）、reason 换成\"人工定结论：生效了 / 没生效\"。定成没生效之后才能对这件作品再发起操作。"+
			"挂到主包定成 done 之后作品的 dlc 记着那个主包（can.attach_master 从此为假，already_attached）。"), s.resolveWorkOperation)
}

// worksActor 是当前这个人在"作品操作"上的权限。
func (s *Server) worksActor(ctx context.Context) works.Actor {
	p := principalOf(ctx)
	return works.Actor{UserID: p.UserID, Operate: p.Has("works.operate")}
}

type listWorkOperationsInput struct {
	ListingID int64 `path:"listing_id"`
	Before    int64 `query:"before" minimum:"0" doc:"只要编号比它小的（往前翻页）"`
	Limit     int   `query:"limit" minimum:"0" maximum:"100" doc:"一页几条，默认 20"`
}

type workOperationInput struct {
	ListingID   int64 `path:"listing_id"`
	OperationID int64 `path:"operation_id"`
}

type workOperationBody struct {
	Kind         string `json:"kind" enum:"apply_review,cancel_review,self_test,cancel_self_test,attach_master,online,appoint_online,cancel_appoint,change_price,delete" doc:"apply_review 提审、cancel_review 撤回提审、self_test 自测、cancel_self_test 取消自测、attach_master 挂到主包、online 上架、appoint_online 预约上架、cancel_appoint 取消预约、change_price 改价、delete 删除作品"`
	Note         string `json:"note,omitempty" maxLength:"2000" doc:"提审的审核备注（可空，最多 500 字，不能有 HTML 标签）；撤回提审、挂到主包不带"`
	SubmissionID *int64 `json:"submission_id,omitempty" doc:"从哪份已传到网易的提交上点的（可空）"`
	MasterItemID string `json:"master_item_id,omitempty" maxLength:"32" doc:"挂到主包：主包的作品编号（不给时取 submission_id 那份提交资料里的 dlc_master）"`
	// ListDigest、LostAcknowledged：挂到主包（r12 M4、M1）。
	ListDigest string `json:"list_digest,omitempty" maxLength:"64" doc:"挂到主包发起时必填：预览给的 list_digest 原样带回（后台真发之前读到的名单和它对不上就不发：failed list_changed）"`
	// ConfirmName、AppointTime：删除、预约上架（b92）。
	ConfirmName      string `json:"confirm_name,omitempty" maxLength:"200" doc:"删除时必填：预览里 work.name 的作品名（发起时只看不空；后台紧挨着写之前和刚读的详情里的名字逐字比，不等 failed name_changed、没发）；别的种类不带（带了 400 bad_confirm_name）"`
	AppointTime      string `json:"appoint_time,omitempty" maxLength:"32" doc:"预约上架时必填：北京时间 YYYY-MM-DD HH:MM，至少 10 分钟之后、不超过 90 天（不对 400 bad_appoint_time）；别的种类不带"`
	LostAcknowledged bool   `json:"lost_acknowledged,omitempty" doc:"挂到主包：放行\"以前挂过的副包现在不在主包的名单里\"（master_lost_slaves）；预览带它时不列这一条 blocker"`
	// PassCheck、PriceRank、ConfirmPrice：自测、改价（b102）。
	PassCheck    bool   `json:"pass_check,omitempty" doc:"自测：true 免机审自测、false（默认）机审自测（正文的 self_test_pass_check）；别的种类不带（带了 400 bad_pass_check）"`
	PriceRank    *int64 `json:"price_rank,omitempty" minimum:"0" maximum:"1000" doc:"改价发起时必填：新的钻石档位（预览的 price_ranks 里的 rank；不存在 400 bad_price）；别的种类不带（带了 400 bad_price）"`
	ConfirmPrice *int64 `json:"confirm_price,omitempty" minimum:"0" maximum:"100000000" doc:"改价发起时必填：新价的钻石数，要等于那一档的 price（不等 400 bad_confirm_price，防止档位看错）"`
}

type previewWorkOperationInput struct {
	ListingID int64 `path:"listing_id"`
	Body      workOperationBody
}

type startWorkOperationInput struct {
	ListingID int64 `path:"listing_id"`
	Body      workOperationBody
}

type resolveWorkOperationInput struct {
	ListingID   int64 `path:"listing_id"`
	OperationID int64 `path:"operation_id"`
	Body        struct {
		Decision string `json:"decision" enum:"done,not_done" doc:"done 生效了；not_done 没生效"`
		// ConfirmedOnNeteaseWeb：核对看不出来时要带 true（r11 W1）。
		ConfirmedOnNeteaseWeb bool `json:"confirmed_on_netease_web,omitempty" doc:"最近一次核对看不出来（unclear）时必须为 true：已经在网易的网页上看过这件作品"`
		// MissingAcknowledged：挂到主包少了原有的副包时要带 true（r12 M1）。
		MissingAcknowledged bool `json:"missing_acknowledged,omitempty" doc:"挂到主包、操作的 missing 不空时必须为 true：知道主包名下原有的副包少了（审计记下当时的 missing）"`
	}
}

func (s *Server) listWorkOperations(ctx context.Context, in *listWorkOperationsInput) (*body[works.WorkView], error) {
	v, err := s.deps.Works.List(ctx, s.worksActor(ctx), in.ListingID, in.Before, in.Limit)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

func (s *Server) getWorkOperation(ctx context.Context, in *workOperationInput) (*body[works.OperationView], error) {
	v, err := s.deps.Works.Get(ctx, s.worksActor(ctx), in.ListingID, in.OperationID)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

func (s *Server) previewWorkOperation(ctx context.Context, in *previewWorkOperationInput) (*body[works.Preview], error) {
	p, err := s.deps.Works.Preview(ctx, s.worksActor(ctx), in.ListingID, works.StartInput{Kind: in.Body.Kind, Note: in.Body.Note,
		SubmissionID: in.Body.SubmissionID, MasterItemID: in.Body.MasterItemID, LostAcknowledged: in.Body.LostAcknowledged,
		ConfirmName: in.Body.ConfirmName, AppointTime: in.Body.AppointTime, PassCheck: in.Body.PassCheck, PriceRank: in.Body.PriceRank,
		ConfirmPrice: in.Body.ConfirmPrice})
	if err != nil {
		return nil, err
	}
	return respond(*p), nil
}

func (s *Server) startWorkOperation(ctx context.Context, in *startWorkOperationInput) (*body[works.OperationView], error) {
	a := s.worksActor(ctx)
	input := works.StartInput{Kind: in.Body.Kind, Note: in.Body.Note, SubmissionID: in.Body.SubmissionID, MasterItemID: in.Body.MasterItemID,
		ListDigest: in.Body.ListDigest, LostAcknowledged: in.Body.LostAcknowledged, ConfirmName: in.Body.ConfirmName, AppointTime: in.Body.AppointTime,
		PassCheck: in.Body.PassCheck, PriceRank: in.Body.PriceRank, ConfirmPrice: in.Body.ConfirmPrice}
	if err := s.deps.Works.CheckStart(ctx, a, in.ListingID, input); err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	v, err := s.deps.Works.Start(ctx, a, in.ListingID, input)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

func (s *Server) confirmWorkQueue(ctx context.Context, in *workOperationInput) (*body[works.OperationView], error) {
	a := s.worksActor(ctx)
	if err := s.deps.Works.CheckConfirmQueue(ctx, a, in.ListingID, in.OperationID); err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	v, err := s.deps.Works.ConfirmQueue(ctx, a, in.ListingID, in.OperationID)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

func (s *Server) checkWorkOperation(ctx context.Context, in *workOperationInput) (*body[works.OperationView], error) {
	v, err := s.deps.Works.Check(ctx, s.worksActor(ctx), in.ListingID, in.OperationID)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

func (s *Server) resolveWorkOperation(ctx context.Context, in *resolveWorkOperationInput) (*body[works.OperationView], error) {
	a := s.worksActor(ctx)
	ri := works.ResolveInput{Decision: in.Body.Decision, ConfirmedOnNeteaseWeb: in.Body.ConfirmedOnNeteaseWeb, MissingAcknowledged: in.Body.MissingAcknowledged}
	if err := s.deps.Works.CheckResolve(ctx, a, in.ListingID, in.OperationID, ri); err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	v, err := s.deps.Works.Resolve(ctx, a, in.ListingID, in.OperationID, ri)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

// workSummary 是提交详情里的 work：已传到网易的提交、看的人有 works.operate 时给（作品此刻的状态、能不能提审 / 撤回 / 挂到主包、
// 最近一次操作、平台确认过的主包 / 副包）；别的为 nil。主包 / 副包没随发送写出（send.dlc_not_sent）时另给资料里要挂的主包
// （suggested_master）。
func (s *Server) workSummary(ctx context.Context, v *submissions.View, listingID *int64) (*works.Summary, error) {
	a := s.worksActor(ctx)
	if !a.Operate || v.State != submissions.StateSent || listingID == nil {
		return nil, nil
	}
	sum, err := s.deps.Works.Summary(ctx, a, *listingID)
	if err != nil || sum == nil {
		return sum, err
	}
	if v.Send != nil && v.Send.DLCNotSent {
		if sum.SuggestedMaster, err = s.deps.Works.SuggestedMaster(ctx, v.ID); err != nil {
			return nil, err
		}
	}
	return sum, nil
}
