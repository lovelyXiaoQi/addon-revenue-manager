package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/submissions"
)

// 接口组「上传」里发往网易的那几个（二期 2.4，规则在 internal/submissions 的 send.go）：预览、发送、确认写作品、取消、核对、
// 核对后定结论、确认排队。都要 works.operate（特权），不接个人访问令牌（令牌能读到发送的状态：它本来就能读提交详情，详情里有
// send）。发送、确认写作品、定结论、确认排队还要身份确认：先回答不用确认身份就能判定的拒绝（没权限 403、看不到 404、revision
// 对不上 409、状态不对 409、发送前检查没过 409 send_blocked），再要身份确认（403 reauth_required，什么都没改）。
// 往网易传文件、写作品都在后台做（不在这些请求里等网易），详情的 send 里看进度。

func (s *Server) routesSubmissionSend(api huma.API) {
	operate := need("works.operate")
	op := func(method, path, summary, desc string) huma.Operation {
		return s.op(huma.Operation{Method: method, Path: path, Summary: summary, Description: desc, Tags: []string{groupUploads}}, operate)
	}
	huma.Register(api, op(http.MethodGet, "/api/submissions/{submission_id}/send/preview", "发送预览",
		"不发任何请求，给出发往网易时要做什么：files（要传的文件，按正文里的先后：用途、图位、大小、file_type、secure——true 传到私有主机 "+
			"pfp.ps.netease.com、false 公开主机 fp.ps.netease.com——已经传过的 uploaded 为真、不再传）；method、path（写作品的接口）；"+
			"body（写作品的正文：回执的位置是占位的文字，传过的写「已传」，别的值照实；拼不出时 null、body_error 说为什么）；更新类另有 "+
			"base_from（正文合在哪份详情上：latest 发送时读到的最新详情；snapshot 还没开始发送，用审批时的快照，真的发之前会重读最新的）、"+
			"removed_keys（从详情里去掉的键）、changed_keys（改了的键）、drifted（审批之后网易那边又变了的键，overwritten 为真的会被这次"+
			"盖掉）；unverified（没有实证的写法：怎么拼的、依据、真机上怎么看对不对）；blockers / blocker_details（发送前检查挡住的）、"+
			"warnings / warning_details（提示）；receipts_oldest_at、receipts_valid_until（最早的一份回执的时刻、在这之前确认有效）。只在已批准之后的状态（approved、sending、failed、confirm_queue、unknown、sent）；别的 "+
			"409 bad_state。"), s.sendPreview)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/send", "发往网易",
		"已批准、发送失败的 → 发送中（传文件中）。要身份确认。pause_before_commit（默认 true）：传完文件停在待确认（send.phase "+
			"awaiting_commit），再调 POST …/send/commit 才写作品；false 时传完直接写。发送前检查（409 send_blocked，reasons 是代号）："+
			"not_supported（不是手机版 add-ons）、sync_pc_unverified（开着同步生成电脑版、这次要新开或改电脑版资料 / 图：写法没核实，"+
			"这一版不发）、is_original（新建作品资料里没写是否原创）、slots_unready（有宣传图、图位配置没读到）、account_inactive、"+
			"sender_unavailable、item_created（新建、作品编号已经落库：网易上已经建成了）、uncertain_write_recent（上次写作品的结果"+
			"不明或要排队确认，离那次写不到 30 分钟，更新 10 分钟）、dlc_roundtrip_unverified（更新、网易上这件是副包 / 主包：带着主副包"+
			"信息的更新写法还没在真机核实）、tags（模组标签超过上限，见 options.tag_limit）、package_already_created（新建：这个资源包已经由"+
			"同账号另一份已传到网易的提交建成了作品，按入库时的 SHA-256 比；带 confirmed_same_package: true 才放行，写之前还按资源包回执的 md5"+
			"再比一次，没放行的 failed package_already_created）。提示（照样发）：new_discount_not_sent（新建的"+
			"正文不带折扣，建成之后再用更新加）、dlc_not_sent。文件丢了、变了 409 file_missing / file_changed；这个网易账号已经有一份在发"+
			" 409 send_busy。之后后台一个一个传（传之前再核一次 SHA-256；每传完一个记下回执；进程重启后接着传，传过的不重传；超时、断线、"+
			"5xx 换个凭证重传，最多 3 次；4xx 不重传。回执：资源包要有 md5、和传出去的一样；别的文件——图片会被文件服务器重新处理，"+
			"不比 md5——要有 https 地址、fsize 为正数，图片回执的 picSize 要和入库时的宽高一样，详情插图、授权证明的地址还要在白名单里；"+
			"不满足的同样换凭证重传，地址不在白名单不重传。发送开始时已经传了超过 2 小时的回执不沿用、重传），"+
			"失败时状态变成 failed（send.error_code upload_rejected / upload_failed / file_changed / file_missing）。"), s.startSend)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/send/commit", "确认写作品",
		"待确认（文件传完）→ 写作品中。要身份确认。最早的一份回执传了超过 2 小时（send.receipts_valid_until 已过）→ 409 receipts_stale"+
			"（在身份确认之前回答；回执作废、状态收成 failed，error_code receipts_stale，重新发往网易会重传全部）。后台：更新先读网易上的最新详情（整份往返的底）；新建先读作品列表——之前没有"+
			"写过结果不明的，记下全部作品的编号当基线；有过的，列表里有不在基线里的作品就不写（unknown，error_code new_items_found，"+
			"send.check 里列出它们）；设成副包的先读主包的最新详情（读不到 failed master_read_failed、形状没见过 failed "+
			"master_shape_unknown，都没写、可原样再发）；再往网易发一次写作品的请求（只发一次，不自动重发；最多等 2 分钟）。结果："+
			"成功 → sent（新建的作品编号先落库，再挂上组件 / 上架项；回复里带了 19 位作品编号的，有 need_check_apply 也按成功）；"+
			"新建写之前还查账号名下未了结的新建（GET /api/netease/accounts/{account_id}/uncertain-creates）：有认不出的新作品 → failed"+
			"（uncertain_create_unresolved，send.uncertain_create_id 是哪一条）；认出了那次建成的作品（文件的地址和回执一样；只凭资源包 md5 认出来的是\"可能是\"，match_by md5）→ unknown（uncertain_create_found，"+
			"send.check.uncertain_create、found；只能算成功并选中它，或者定成另一件作品 different_work）。更新写之前读到网易上这件此刻是"+
			"副包 / 主包 → failed dlc_roundtrip_unverified（没写）。"+
			"网易明确拒绝 → failed（send.netease_status、netease_msg、netease_errors 是网易的原文；这份提交的回执作废，再发时重传）；网易说没登录 → failed"+
			"（error_code netease_no_login：没处理，重新登录之后再发）；超时、断线、3xx、5xx、回复不是 JSON → unknown（结果不明，"+
			"先核对）；要排队确认又没带作品编号 → confirm_queue（send.queue_length；当结果不明处理）。读详情、读列表失败 → failed（没写）。"), s.commitSend)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/send/cancel", "取消发送",
		"传文件中、待确认 → 已批准。不要身份确认。写作品中、结果不明、等确认排队都不能取消（409 bad_state；等确认排队的出路是核对后"+
			"定结论：算成功、满足条件后再发、放弃）。已经传上去的文件留在网易的文件服务器上（没人引用，无害），回执留着，下次发送不重传；"+
			"正在传的那个当场停下。"), s.cancelSend)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/send/check", "核对结果不明的写",
		"结果不明、等确认排队时。只读网易（不写）：新建——作品编号已经落库的直接给出它（outcome created，只能算成功，不读网易）；"+
			"否则读作品列表，列出写之后新出现的全部作品（send.check.found：不在第一次写之前的作品列表里的、建立时刻晚于第一次写的；"+
			"同名的排前面，same_name、after_write、create_time）；等够 30 分钟之后做的、没发现任何新作品的核对算一次有效核对"+
			"（send.retry.clean_checks）。更新——重读详情，和发出去的值逐项比（send.check.diffs、compared），看 item_version 变没变，"+
			"outcome applied / not_applied / partial。结果记在 send.check（revision 加 1），然后用 POST …/send/resolve 定结论。"+
			"网易读不了时同读接口的错误（409 netease_unavailable、502 netease_error）。"), s.checkSend)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/send/resolve", "核对后定结论（算成功、再发、放弃）",
		"只在结果不明、等确认排队、核对过之后（没核对 409 check_required）。要身份确认（先回答不用确认就能判定的拒绝）。decision："+
			"sent 算成功（新建：作品编号已落库的就是它，item_id 不给或给它；没落库的 item_id 必须是 send.check.found 里的一件，400 "+
			"bad_item_id；然后挂上上架项、状态 sent）；retry 再发一次（回到待确认，文件不重传，再调 commit 才写），条件不够 409，代号"+
			"同 send.retry.blocked：item_created、found_on_netease、baseline_missing、retry_too_soon（带 Retry-After）、checks_required、"+
			"update_applied、update_partial、list_incomplete；还要带 confirmed_not_on_netease: true（已经在网易的网页上确认没有建成 / 没有"+
			"生效），没带 400 confirmation_required。算成功时平台认出来的（send.check.found[].match 是 same）：凭文件地址认出来的（match_by url）"+
			"只能选它（item_id 不给就是它，不要确认；同一次里只凭 md5 的不能选，400 bad_item_id）；没有 url、只凭资源包 md5 的（可能是有人用同一个"+
			"资源包另建的）一件时 item_id 不给就是它，几件时要用 item_id 指明是其中哪一件（不给 400 item_id_required，detail 里列出这几件；给了别的 "+
			"400 bad_item_id），都要带 confirmed_platform_created: true（没带 400 confirmation_required）；认出来不是的（different）不能选。abandon 放弃：平台不再往网易写；之前那次写有没有生效不确定，提交结束（state cancelled，send.abandoned 为真）；要带 "+
			"confirmed_abandon: true（没带 400 confirmation_required）；新建的那次结果不明之后仍记在账号名下，同账号之后的新建写之前"+
			"照样再查。写之前被账号名下那条未了结的新建挡住（error_code uncertain_create_found，send.check.uncertain_create 不为 null）"+
			"的新建：retry 在最近一次核对还认得出时 409 uncertain_create_found（这一份没写过，不用等时间、不用有效核对）；sent 选中"+
			"认出来的那件，同时了结那一条（那一条的提交还在发、结果不明或等确认排队 409 uncertain_create_open：先在那份上定结论；那一条"+
			"已经了结 409 check_outdated：再核对）；different_work 定成\"这是另一件作品\"：要带 confirmed_different_work: true（没带 400 "+
			"confirmation_required），item_id 不给或给认出来的那件（别的 400 bad_item_id），这一份的资源包和那次的一样 409 same_work，"+
			"最近一次核对没认出 409 check_not_matched，那一条已经了结 409 check_outdated，不是这种情形 409 not_applicable；之后那一条了结"+
			"（matched，编号是认出来的那件，审计记下），这一份回到待确认（再调 commit 才写，写之前还会再查）。认出来的那件和这一份同名 409 "+
			"same_name_as_found（要另建先改名）。那一条已经了结、认领了作品，而这一份的资源包和它一样（send.check.uncertain_create.claimed）："+
			"sent、retry、different_work 都 409 same_work_claimed，只能放弃。"), s.resolveSend)
	huma.Register(api, op(http.MethodPost, "/api/submissions/{submission_id}/send/confirm-queue", "确认排队",
		"这一版不提供（need_check_apply / is_check_apply 的语义没在真机上核实）：等确认排队时一律 409 queue_confirm_unverified，"+
			"can.send_confirm_queue 恒为假；能做的是核对、定结论（同结果不明）或取消。别的状态照旧 403 / 404 / 409 revision_conflict / "+
			"bad_state。"), s.confirmQueue)
	huma.Register(api, s.op(huma.Operation{Method: http.MethodGet, Path: "/api/netease/uncertain-creates/summary",
		Summary: "未了结的新建的个数", Tags: []string{groupUploads},
		Description: "要 works.operate（不接个人访问令牌）。只查库、不读网易：全部网易账号名下没了结的新建一共几条（total），和有的账号各几条" +
			"（accounts，只列 open > 0 的）。页面据此决定显不显示\"未了结的新建\"的入口；详情用 GET /api/netease/accounts/{account_id}/uncertain-creates（会读网易）。"},
		need("works.operate")), s.uncertainSummary)
	huma.Register(api, s.op(huma.Operation{Method: http.MethodGet, Path: "/api/netease/accounts/{account_id}/uncertain-creates",
		Summary: "账号名下未了结的新建", Tags: []string{groupUploads},
		Description: "要 works.operate（有它就能看、能了结任何网易账号的；不接个人访问令牌）。一份新建写作品结果不明（或要排队确认）时，" +
			"平台记下\"账号名下未了结的新建\"：之后这个账号任何一份新建写之前都拿它再查作品列表。这里列出没了结的（items），有的时候" +
			"读一次作品列表（走账号的队列）、对每条列出基线之后新出现的全部作品（found：same 平台认出来的（match_by url：文件的地址和回执一样，就是那次建成的；md5：只有资源包的 md5 一样，可能是另建的，选它要带 confirmed_platform_created）、unknown 认不出、different " +
			"只出现在平台自己发过的作品上；同名的排前面）并认一遍（一共最多读 10 件详情）。每条：作品名、哪份提交（submission_id、" +
			"submission_state）、第一次写的时刻、离现在多久、最早能了结成没建成的时刻（resolvable_at，第一次写加 24 小时）、same_name" +
			"（同名的编号）、can（not_created、matched）与 blockers（按方式：already_resolved、submission_open、resolve_too_soon、" +
			"list_incomplete、same_name_found、nothing_found）。list_complete、list_problem 说这次读的列表完不完整。账号不存在 404；" +
			"网易读不了时同读接口的错误。"}, need("works.operate")), s.listUncertainCreates)
	huma.Register(api, s.op(huma.Operation{Method: http.MethodPost, Path: "/api/netease/accounts/{account_id}/uncertain-creates/{create_id}/resolve",
		Summary: "手动了结账号名下的一条未了结的新建", Tags: []string{groupUploads},
		Description: "要 works.operate、身份确认（先回答不用确认就能判定的拒绝），不接个人访问令牌。decision：not_created（那次没建成）——" +
			"要带 confirmed_not_on_netease: true（没带 400 confirmation_required），离第一次写不到 24 小时 409 resolve_too_soon（带 " +
			"Retry-After，从那份提交最后一次写算），再读一次作品列表：不完整 409 list_incomplete，基线之后新出现的作品里有同名的 409 " +
			"same_name_found、有认出了那次建成的作品的 409 same_found（都只能选中它）；matched（那次建成的就是 item_id）——item_id 要是基线之后" +
			"新出现的、不是平台自己发过的作品（400 bad_item_id）；基线之后凭文件地址认出了那次建成的作品（found[].match_by 是 url）时只能选它（选别的 400 " +
			"bad_item_id）；只凭资源包 md5 认出来的（found[].match_by 是 md5）另要 confirmed_platform_created: " +
			"true（400 confirmation_required）；不是认出来的（same）、也不同名的，另要 confirmed_same_work: true（400 " +
			"confirmation_required）、离最后一次写满 24 小时（409 resolve_too_soon）、列表完整（409 list_incomplete）。都有的拒绝：" +
			"不存在或不是这个账号的 404，已经了结 409 already_resolved，那份提交还在发、结果不明或等确认排队 409 submission_open（在那份" +
			"提交上定结论，算成功时一并了结），decision 不对 400 bad_decision。了结之后审计 uploads.uncertain_create_resolved（目标是这一条" +
			"的编号；详情有当时列出的全部作品编号），回了结之后的这一条（resolution、matched_item_id、resolved_at）。"}, need("works.operate")),
		s.resolveUncertainCreate)
}

type uncertainCreatesInput struct {
	AccountID int64 `path:"account_id"`
}

type resolveUncertainInput struct {
	AccountID int64 `path:"account_id"`
	CreateID  int64 `path:"create_id"`
	Body      struct {
		Decision string `json:"decision" enum:"not_created,matched" doc:"not_created 那次没建成；matched 那次建成的就是 item_id"`
		ItemID   string `json:"item_id,omitempty" maxLength:"32" doc:"matched 时：基线之后新出现的一件作品的编号"`
		// ConfirmedSameWork：r13 N2。
		ConfirmedSameWork     bool `json:"confirmed_same_work,omitempty" doc:"matched 选的不是认出来的（same）、也不同名的作品时必须为 true（另要离最后一次写满 24 小时、列表完整）"`
		ConfirmedNotOnNetease bool `json:"confirmed_not_on_netease,omitempty" doc:"not_created 时必须为 true：已经在网易的网页上确认那次没有建成"`
		// ConfirmedPlatformCreated：b117。
		ConfirmedPlatformCreated bool `json:"confirmed_platform_created,omitempty" doc:"matched 选的是只凭资源包 md5 认出来的（found[].match_by 是 md5）作品时必须为 true：在网易的网页上看过，确实是那次建的（没带 400 confirmation_required）"`
	}
}

func (s *Server) uncertainSummary(ctx context.Context, _ *struct{}) (*body[submissions.UncertainSummary], error) {
	v, err := s.deps.Submissions.UncertainCreatesSummary(ctx, s.uploadActor(ctx))
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

func (s *Server) listUncertainCreates(ctx context.Context, in *uncertainCreatesInput) (*body[submissions.UncertainList], error) {
	l, err := s.deps.Submissions.UncertainCreates(ctx, s.uploadActor(ctx), in.AccountID)
	if err != nil {
		return nil, err
	}
	return respond(*l), nil
}

func (s *Server) resolveUncertainCreate(ctx context.Context, in *resolveUncertainInput) (*body[submissions.UncertainCreate], error) {
	a := s.uploadActor(ctx)
	ri := submissions.UncertainResolveInput{Decision: in.Body.Decision, ItemID: in.Body.ItemID, ConfirmedNotOnNetease: in.Body.ConfirmedNotOnNetease,
		ConfirmedSameWork: in.Body.ConfirmedSameWork, ConfirmedPlatformCreated: in.Body.ConfirmedPlatformCreated}
	if err := s.deps.Submissions.CheckResolveUncertain(ctx, a, in.AccountID, in.CreateID, ri); err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	v, err := s.deps.Submissions.ResolveUncertain(ctx, a, in.AccountID, in.CreateID, ri)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

type startSendInput struct {
	SubmissionID int64 `path:"submission_id"`
	Body         struct {
		Revision          int64 `json:"revision" doc:"看到的那一版；对不上 409 revision_conflict"`
		PauseBeforeCommit *bool `json:"pause_before_commit,omitempty" doc:"传完文件停下等确认（默认 true）"`
		// ConfirmedSamePackage：r13 N1。
		ConfirmedSamePackage bool `json:"confirmed_same_package,omitempty" doc:"放行 package_already_created（这个资源包已经由同账号另一份提交建成了作品，确实要用同一个包再建一件）；审计记下"`
	}
}

type resolveSendInput struct {
	SubmissionID int64 `path:"submission_id"`
	Body         struct {
		Revision int64  `json:"revision" doc:"看到的那一版；对不上 409 revision_conflict"`
		Decision string `json:"decision" enum:"sent,retry,abandon,different_work" doc:"sent 算成功；retry 再发一次；abandon 放弃（平台不再往网易写；之前那次写有没有生效不确定，提交结束）；different_work 写之前认出来的那件（账号名下那条未了结的新建建成的）是另一件作品，这一份照常发"`
		ItemID   string `json:"item_id,omitempty" doc:"新建算成功时：send.check.found 里的一件（编号已落库的可以不给）"`
		// ConfirmedNotOnNetease：再发要带 true。
		ConfirmedNotOnNetease bool `json:"confirmed_not_on_netease,omitempty" doc:"再发（retry）时必须为 true：已经在网易的网页上确认没有建成（更新：没有生效）"`
		// ConfirmedAbandon：放弃要带 true。
		ConfirmedAbandon bool `json:"confirmed_abandon,omitempty" doc:"放弃（abandon）时必须为 true"`
		// ConfirmedDifferentWork：定成另一件作品要带 true。
		ConfirmedDifferentWork bool `json:"confirmed_different_work,omitempty" doc:"定成另一件作品（different_work）时必须为 true"`
		// ConfirmedPlatformCreated：b117。
		ConfirmedPlatformCreated bool `json:"confirmed_platform_created,omitempty" doc:"算成功（sent）选中的是只凭资源包 md5 认出来的作品（send.check.found[].match_by 是 md5）时必须为 true：在网易的网页上看过，确实是这次建的（没带 400 confirmation_required）"`
	}
}

func (s *Server) sendPreview(ctx context.Context, in *submissionIDInput) (*body[submissions.SendPreview], error) {
	p, err := s.deps.Submissions.Preview(ctx, s.uploadActor(ctx), in.SubmissionID)
	if err != nil {
		return nil, err
	}
	return respond(*p), nil
}

// stepUpThen：先回答不用确认身份就能判定的拒绝，再要身份确认，最后做。
func (s *Server) stepUpThen(ctx context.Context, id, revision int64, action string, do func(a submissions.Actor) (*submissions.View, error)) (*body[submissionView], error) {
	a := s.uploadActor(ctx)
	if err := s.deps.Submissions.CheckSendAction(ctx, a, id, revision, action); err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	v, err := do(a)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

func (s *Server) startSend(ctx context.Context, in *startSendInput) (*body[submissionView], error) {
	o := submissions.SendOptions{Pause: in.Body.PauseBeforeCommit == nil || *in.Body.PauseBeforeCommit,
		ConfirmedSamePackage: in.Body.ConfirmedSamePackage}
	a := s.uploadActor(ctx)
	if err := s.deps.Submissions.CheckSend(ctx, a, in.SubmissionID, in.Body.Revision, o); err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	v, err := s.deps.Submissions.SendWith(ctx, a, in.SubmissionID, in.Body.Revision, o)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

func (s *Server) commitSend(ctx context.Context, in *revisionInput) (*body[submissionView], error) {
	return s.stepUpThen(ctx, in.SubmissionID, in.Body.Revision, submissions.SendActionCommit, func(a submissions.Actor) (*submissions.View, error) {
		return s.deps.Submissions.Commit(ctx, a, in.SubmissionID, in.Body.Revision)
	})
}

func (s *Server) confirmQueue(ctx context.Context, in *revisionInput) (*body[submissionView], error) {
	return s.stepUpThen(ctx, in.SubmissionID, in.Body.Revision, submissions.SendActionConfirmQueue, func(a submissions.Actor) (*submissions.View, error) {
		return s.deps.Submissions.ConfirmQueue(ctx, a, in.SubmissionID, in.Body.Revision)
	})
}

func (s *Server) resolveSend(ctx context.Context, in *resolveSendInput) (*body[submissionView], error) {
	a := s.uploadActor(ctx)
	confirmed := in.Body.ConfirmedNotOnNetease
	switch in.Body.Decision {
	case submissions.ResolveSent:
		confirmed = in.Body.ConfirmedPlatformCreated
	case submissions.ResolveAbandon:
		confirmed = in.Body.ConfirmedAbandon
	case submissions.ResolveDifferentWork:
		confirmed = in.Body.ConfirmedDifferentWork
	}
	if err := s.deps.Submissions.CheckResolve(ctx, a, in.SubmissionID, in.Body.Revision, in.Body.Decision, in.Body.ItemID, confirmed); err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	v, err := s.deps.Submissions.Resolve(ctx, a, in.SubmissionID, in.Body.Revision, in.Body.Decision, in.Body.ItemID, confirmed)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

func (s *Server) cancelSend(ctx context.Context, in *revisionInput) (*body[submissionView], error) {
	v, err := s.deps.Submissions.CancelSend(ctx, s.uploadActor(ctx), in.SubmissionID, in.Body.Revision)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}

func (s *Server) checkSend(ctx context.Context, in *revisionInput) (*body[submissionView], error) {
	v, err := s.deps.Submissions.Check(ctx, s.uploadActor(ctx), in.SubmissionID, in.Body.Revision)
	if err != nil {
		return nil, err
	}
	return s.detailView(ctx, v)
}
