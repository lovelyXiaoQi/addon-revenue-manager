package submissions

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/db"
)

// r11 评审的 P2、P3：账号名下"未了结的新建"（表 uncertain_creates，见 send_recheck.go）认出来之后、认不出的时候怎么办。
//
//   - P2：一份新建写之前，账号名下另一份提交那次结果不明的新建在作品列表里认出来了（same）——不自动了结、不放行：这一份记成结果
//     不明（error_code uncertain_create_found，send.check 里是那一条的基线之后新出现的作品和那一条，见 stopFoundCreate），只能
//     算成功并选中认出来的那件（同时了结那一条），或者由人确认"这是另一件作品"（resolve different_work，身份确认，审计记下认出来
//     的那件）才了结那一条（matched）、这一份回到待确认照常发；这一份的资源包和那一次的一样（same_work）就是同一件作品，只能选中它。
//   - P3：认不出的（unknown）一直挡着这个账号的新建时，由人手动了结：列出某个账号名下没了结的新建（UncertainCreates，会读网易），
//     手动了结（ResolveUncertain）——"没建成"（not_created）要离那次写至少 24 小时、刚读的作品列表完整、基线之后新出现的作品里
//     没有同名的、带 confirmed_not_on_netease、身份确认，审计记下当时列出的全部作品编号；同名的只能"选中它"（matched）。

// 审计动作：手动了结账号名下的一条未了结的新建（目标是那一条的编号）。
const ActionUncertainResolved = "uploads.uncertain_create_resolved"

// UncertainWait：手动了结成"没建成"之前，离那次写至少要过这么久。
const UncertainWait = 24 * time.Hour

// detailDLCType 是一件作品详情里 dlc_info.dlc_type（没有、认不出时空串）。
func detailDLCType(raw json.RawMessage) string {
	var d struct {
		DLC struct {
			Type string `json:"dlc_type"`
		} `json:"dlc_info"`
	}
	_ = json.Unmarshal(raw, &d)
	return d.DLC.Type
}

// foundBeforeWrite：这份新建还没写过、写之前被账号名下那条未了结的新建挡住、记成了结果不明（r11 P2）。
func foundBeforeWrite(r *sendRow) bool {
	return r != nil && r.writes == 0 && r.uncertainCreateID.Valid
}

// markCreate 记下挡住这一次写的是账号名下哪一条（页面好引过去；重新发送时清空）。
func (s *Store) markCreate(ctx context.Context, id, createID int64) {
	_, _ = s.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE submission_sends SET uncertain_create_id = ? WHERE submission_id = ?`, createID, id)
}

// stopFoundCreate：写之前认出了账号名下那条未了结的新建建成的作品（r11 P2）。没写；阶段 committing → 结果不明，核对结果里是那一条
// 的基线之后新出现的作品（认过的）和那一条。locked（这一份自己之前有过结果不明的写）时照旧是"结果不明"，别的是"没发出去"。
func (s *Store) stopFoundCreate(ctx context.Context, sub *Submission, hit *recheckHit, locked bool) {
	wctx := context.WithoutCancel(ctx)
	now := s.now()
	ref := hit.create.ref()
	ref.SameWork = hit.sameWork
	chk := SendCheck{Kind: sub.Kind, CheckedAt: now, Outcome: CheckMatched, Found: hit.found, Diffs: []CheckDiff{}, CanMarkSent: true, UncertainCreate: ref}
	text, _ := json.Marshal(chk)
	_, _ = s.DB.ExecContext(wctx, `UPDATE submission_sends SET check_result = ?, checked_at = ?, clean_checks = '[]', uncertain_create_id = ?
		WHERE submission_id = ? AND phase = 'committing'`, string(text), now, hit.create.id, sub.ID)
	result := ResultNotSent
	if locked {
		result = ResultUnknown
	}
	s.logSend("没有写作品", sub.ID, "code", hit.code, "uncertain_create", hit.create.id)
	_ = s.settle(wctx, sub.ID, PhaseCommitting, StateUnknown, result, hit.code, hit.reason, nil, nil)
}

// checkFoundCreate 是这份新建（还没写过、被账号名下那一条挡住）的核对：读作品列表，拿那一条再认一遍。那一条已经了结时 found
// 为空、outcome none（可以再发，写之前还会再查）。
func (s *Store) checkFoundCreate(ctx context.Context, sub *Submission, createID int64, chk *SendCheck) error {
	e, err := loadCreate(ctx, s.DB, createID)
	if err != nil {
		return err
	}
	if e == nil {
		chk.Outcome = CheckNone
		return nil
	}
	chk.UncertainCreate = e.ref()
	if e.resolvedAt.Valid {
		// 那一条已经了结、认领了作品，而这一份的资源包和那次的一样（r13 N1）：同一个包已经建成了作品——不给 none，给 matched，
		// found 是认领的那件；不能算成功（那件已经是别的提交的）、不能再发，只能放弃。
		own, err := marksOf(ctx, s.DB, sub.ID)
		if err != nil {
			return err
		}
		if e.matchedItem.Valid && sameWork(own, e, nil) {
			chk.Outcome, chk.CanMarkSent = CheckMatched, false
			chk.UncertainCreate.SameWork, chk.UncertainCreate.Claimed = true, true
			chk.Found = []CheckItem{{ItemID: e.matchedItem.String, Name: e.name, Match: MatchSame,
				MatchReason: "这个资源包已经由" + e.whoShort() + "建成了作品 …" + tail(e.matchedItem.String)}}
			return nil
		}
		chk.Outcome = CheckNone
		return nil
	}
	list, err := s.Sender.ListItems(ctx, sub.AccountID, sub.Platform)
	if err != nil {
		return err
	}
	known, err := knownItems(ctx, s.DB, sub.ID)
	if err != nil {
		return err
	}
	own, err := marksOf(ctx, s.DB, sub.ID)
	if err != nil {
		return err
	}
	budget := maxDetailReads
	found, sameMD5s, err := s.recheckCreate(ctx, sub, e, list.Items, known, &budget)
	if err != nil {
		return err
	}
	chk.Found = found
	chk.UncertainCreate.SameWork = sameWork(own, e, sameMD5s)
	chk.ListIncomplete, chk.ListProblem = !list.Complete, listProblem(list)
	switch {
	case slices.ContainsFunc(found, func(c CheckItem) bool { return c.Match == MatchSame }):
		chk.Outcome = CheckMatched
	case len(blockingItems(found)) > 0:
		chk.Outcome = CheckFound
	default:
		chk.Outcome = CheckNone
	}
	chk.CanMarkSent = len(blockingItems(found)) > 0
	return nil
}

func tail(id string) string {
	if len(id) <= 4 {
		return id
	}
	return id[len(id)-4:]
}

// samePackageCreated 是同一个网易账号里已经传到网易（sent）的新建提交，资源包和这一份一样的（r13 N1）：byReceipt 为真时比资源包
// 回执里的 md5（写之前，只查库），为假时比资源包文件入库时的 SHA-256（发送前检查、预览：那时可能还没传）。返回那份提交和作品
// 编号；没有时 0。那份提交建成的作品后来被平台在网易上删掉了的（作品操作里 done 的删除）不算（r16 S2）：删掉测试作品之后用
// 同一个包再建，不用带确认。
func samePackageCreated(ctx context.Context, q db.Querier, sub *Submission, byReceipt bool) (int64, string, error) {
	if sub.Kind != KindNew {
		return 0, "", nil
	}
	if !byReceipt {
		var other int64
		var item sql.NullString
		err := q.QueryRowContext(ctx, `SELECT s.id, x.item_id FROM submissions s JOIN submission_sends x ON x.submission_id = s.id
			JOIN submission_files f ON f.submission_id = s.id AND f.role = 'package'
			WHERE s.account_id = ? AND s.kind = 'new' AND s.state = 'sent' AND s.id <> ? AND NOT `+deletedByPlatform+`
			AND f.sha256 IN (SELECT sha256 FROM submission_files WHERE submission_id = ? AND role = 'package' AND purged_at IS NULL)
			ORDER BY s.id DESC LIMIT 1`, sub.AccountID, sub.ID, sub.ID).Scan(&other, &item)
		if err == sql.ErrNoRows {
			return 0, "", nil
		}
		return other, item.String, err
	}
	own, err := marksOf(ctx, q, sub.ID)
	if err != nil || len(own.MD5s) == 0 {
		return 0, "", err
	}
	rows, err := q.QueryContext(ctx, `SELECT s.id, COALESCE(x.item_id, ''), r.body FROM submissions s JOIN submission_sends x ON x.submission_id = s.id
		JOIN submission_receipts r ON r.submission_id = s.id JOIN submission_files f ON f.id = r.file_id AND f.role = 'package'
		WHERE s.account_id = ? AND s.kind = 'new' AND s.state = 'sent' AND s.id <> ? AND NOT `+deletedByPlatform+` ORDER BY s.id DESC`, sub.AccountID, sub.ID)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var other int64
		var item, body string
		if err := rows.Scan(&other, &item, &body); err != nil {
			return 0, "", err
		}
		if sum := strings.ToLower(receiptMD5(body)); sum != "" && slices.Contains(own.MD5s, sum) {
			return other, item, nil
		}
	}
	return 0, "", rows.Err()
}

// deletedByPlatform 是"提交 s（发送任务 x）建成的作品已被平台在网易上删掉"（作品操作里 done 的删除；上架项因此记了消失）。
const deletedByPlatform = `EXISTS (SELECT 1 FROM work_operations o WHERE o.account_id = s.account_id AND o.item_id = x.item_id
	AND o.kind = 'delete' AND o.state = 'done')`

// samePackageText 是 package_already_created 的说明。
func samePackageText(other int64, item string) string {
	t := fmt.Sprintf("这个资源包已经由提交 #%d 传到网易建成了作品", other)
	if item != "" {
		t += " …" + tail(item)
	}
	return t + "：再建就是第二件。确实要用同一个资源包再建一件时，在发送的确认框里勾选"
}

// ───────────────────────── 手动了结（P3） ─────────────────────────

// Blocker 是不能做某件事的一条原因。
type Blocker struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// UncertainCreate 是账号名下一条没了结的新建（给人看的）。
type UncertainCreate struct {
	ID              int64        `json:"id"`
	AccountID       int64        `json:"account_id"`
	ItemName        string       `json:"item_name" doc:"那次新建的作品名"`
	SubmissionID    *int64       `json:"submission_id" doc:"哪份提交的新建；提交被永久删除后 null"`
	SubmissionState string       `json:"submission_state" doc:"那份提交此刻的状态；删了为空串"`
	FirstWriteAt    int64        `json:"first_write_at" doc:"那次新建第一次写的时刻（没记下时是结果不明的那次写）"`
	UncertainAt     int64        `json:"uncertain_at" doc:"结果不明的那次写的时刻"`
	LastWriteAt     int64        `json:"last_write_at" doc:"那份提交最后一次写作品的时刻（r13 N4：24 小时从它算）；没有时同 uncertain_at"`
	AgeSeconds      int64        `json:"age_seconds" doc:"离 last_write_at 多久"`
	ResolvableAt    int64        `json:"resolvable_at" doc:"最早能了结成没建成、选中认不出的作品的时刻：last_write_at 加 24 小时"`
	CreatedAt       int64        `json:"created_at"`
	Found           []CheckItem  `json:"found" doc:"此刻作品列表里那份基线之后新出现的全部作品（认过的：same 认出了就是那次建成的（资源包的 md5 或文件的地址和回执一样），unknown 认不出，different 只出现在平台自己发过的作品上；同名的排前面）"`
	Can             UncertainCan `json:"can"`
	Blockers        UncertainWhy `json:"blockers" doc:"不能了结的原因（按了结的方式）"`
	SameName        []string     `json:"same_name" doc:"found 里和那次新建同名的作品编号（有同名的不能了结成没建成，只能选中它）"`
	Resolution      string       `json:"resolution" enum:"sent,matched,not_created," doc:"了结之后：怎么了结的（列表里只有没了结的，这里为空串；了结的接口回的是了结之后的这一条）"`
	MatchedItemID   string       `json:"matched_item_id" doc:"了结成 matched 时选中的作品"`
	ResolvedAt      *int64       `json:"resolved_at"`
}

// UncertainCan 是这一条此刻能怎么了结（都还要身份确认）。
type UncertainCan struct {
	NotCreated bool `json:"not_created" doc:"能了结成\"没建成\"（还要带 confirmed_not_on_netease: true）"`
	Matched    bool `json:"matched" doc:"能选中 found 里的一件了结（不是平台自己发过的那几件）"`
}

// UncertainWhy 是不能了结的原因（代号见接口说明）。
type UncertainWhy struct {
	NotCreated []Blocker `json:"not_created"`
	Matched    []Blocker `json:"matched"`
}

// UncertainList 是一个网易账号名下没了结的新建。
type UncertainList struct {
	AccountID    int64             `json:"account_id"`
	ReadAt       int64             `json:"read_at" doc:"读作品列表的时刻（没有没了结的新建时不读，为 0）"`
	ListComplete bool              `json:"list_complete" doc:"这次读到的作品列表完整（不完整时不能了结成没建成）"`
	ListProblem  string            `json:"list_problem" doc:"不完整的说明；完整时空串"`
	Items        []UncertainCreate `json:"items"`
}

// UncertainResolveInput 是手动了结的请求。
type UncertainResolveInput struct {
	Decision              string // DecisionNotCreated 或 DecisionMatched
	ItemID                string // matched 时选中的作品
	ConfirmedNotOnNetease bool   // not_created 时必须为真
	// ConfirmedSameWork：matched 选的不是认出来的（same）、也不同名的作品时必须为真（r13 N2）。
	ConfirmedSameWork bool
	// ConfirmedPlatformCreated：matched 选的是只凭资源包 md5 认出来的（match_by md5）作品时必须为真（b117）：在网易的网页上看过，
	// 确实是那次建的。
	ConfirmedPlatformCreated bool
}

// 手动了结的方式。
const (
	DecisionNotCreated = "not_created" // 没建成（在网易的网页上确认过）
	DecisionMatched    = "matched"     // 选中基线之后新出现的一件：那次建成的就是它
)

// uncertainView 是一条给人看的样子：found 是刚读的作品列表里基线之后新出现的（认过的），complete 是那份列表完不完整；listed 为假
// 时没读列表（不判和列表有关的那几条，can 都为假）。
func (s *Store) uncertainView(ctx context.Context, e *uncertainCreate, found []CheckItem, complete bool, listed bool) (*UncertainCreate, error) {
	now := s.now()
	v := &UncertainCreate{ID: e.id, AccountID: e.accountID, ItemName: e.name, SubmissionID: ptr(e.submissionID), FirstWriteAt: e.first(),
		LastWriteAt: e.since(),
		UncertainAt: e.uncertainAt, AgeSeconds: max(0, now-e.since()), ResolvableAt: e.since() + int64(UncertainWait/time.Second),
		CreatedAt: e.createdAt, Found: found, SameName: []string{}, Resolution: nullText(e.resolution), MatchedItemID: nullText(e.matchedItem),
		ResolvedAt: ptr(e.resolvedAt), Blockers: UncertainWhy{NotCreated: []Blocker{}, Matched: []Blocker{}}}
	if v.Found == nil {
		v.Found = []CheckItem{}
	}
	if e.submissionID.Valid {
		if err := s.DB.QueryRowContext(ctx, `SELECT state FROM submissions WHERE id = ?`, e.submissionID.Int64).Scan(&v.SubmissionState); err != nil &&
			err != sql.ErrNoRows {
			return nil, err
		}
	}
	for _, it := range v.Found {
		if it.SameName {
			v.SameName = append(v.SameName, it.ItemID)
		}
	}
	both := func(code, detail string) {
		v.Blockers.NotCreated = append(v.Blockers.NotCreated, Blocker{code, detail})
		v.Blockers.Matched = append(v.Blockers.Matched, Blocker{code, detail})
	}
	if e.resolvedAt.Valid {
		both("already_resolved", "这一条已经了结了")
	}
	switch v.SubmissionState {
	case StateSending, StateUnknown, StateConfirmQueue:
		both("submission_open", fmt.Sprintf("那份提交（%d）还没定结论：在那份提交上核对、定结论（算成功时一并了结）", e.submissionID.Int64))
	}
	if wait := v.ResolvableAt - now; wait > 0 {
		v.Blockers.NotCreated = append(v.Blockers.NotCreated, Blocker{"resolve_too_soon",
			fmt.Sprintf("离那份提交最后一次写不到 %d 小时（还要 %d 分钟）", int(UncertainWait/time.Hour), (wait+59)/60)})
	}
	if listed && !complete {
		v.Blockers.NotCreated = append(v.Blockers.NotCreated, Blocker{"list_incomplete", "这次读到的作品列表不完整：过一会儿再看"})
	}
	if ids := sameMatched(v.Found); len(ids) > 0 {
		v.Blockers.NotCreated = append(v.Blockers.NotCreated, Blocker{"same_found", sameFoundText(v.Found)})
	}
	if len(v.SameName) > 0 {
		v.Blockers.NotCreated = append(v.Blockers.NotCreated, Blocker{"same_name_found",
			"基线之后新出现的作品里有同名的（" + joinIDs(v.SameName) + "），可能是那次建成的：只能选中它（matched）"})
	}
	if listed && !slices.ContainsFunc(v.Found, selectable) {
		v.Blockers.Matched = append(v.Blockers.Matched, Blocker{"nothing_found", "基线之后没有新出现的、能选的作品"})
	}
	v.Can.NotCreated = listed && len(v.Blockers.NotCreated) == 0
	v.Can.Matched = listed && len(v.Blockers.Matched) == 0
	return v, nil
}

// selectable：能被选中当"那次建成的"（不是平台自己发过的、认出来不是的）。
func selectable(it CheckItem) bool { return it.Match != MatchDifferent }

// directMatch：选中它不用额外的门槛（r13 N2）——平台认出来就是它（same），或者和那次新建同名（规范化之后）。
func directMatch(it CheckItem) bool { return it.Match == MatchSame || it.SameName }

// sameFoundText 是"基线之后认出了 same"时不能了结成没建成的说明（b117、b119）：有凭地址认出来的只说它（只能选它，只凭 md5 的
// 不能选）；没有的说只凭资源包 md5 认出来的那几件。
func sameFoundText(found []CheckItem) string {
	rc := recognizedOf(found)
	if rc.url >= 0 {
		return "基线之后新出现的作品里认出了那次建成的作品（" + found[rc.url].ItemID + "：文件的地址和回执一样）：只能选中它（matched）"
	}
	ids := rc.md5IDs(found)
	what := "选中它"
	if len(ids) > 1 {
		what = "选中确实是那次建的那一件"
	}
	return "基线之后新出现的作品里有只凭资源包的 md5 认出来的作品（" + joinIDs(ids) + "）：可能是那次建成的，也可能是有人用同一个资源包另建的——" +
		"在网易的网页上看过之后，带 confirmed_platform_created " + what + "（matched）"
}

// sameMatched 是 found 里认出来就是它的（match same）。
func sameMatched(found []CheckItem) []string {
	out := []string{}
	for _, it := range found {
		if it.Match == MatchSame {
			out = append(out, it.ItemID)
		}
	}
	return out
}

func joinIDs(ids []string) string {
	out := ""
	for i, id := range ids {
		if i > 0 {
			out += "、"
		}
		out += id
	}
	return out
}

// UncertainCreates 列出一个网易账号名下没了结的新建（要 works.operate）。有没了结的时读一次作品列表（走账号的队列，前台），对每条
// 列出基线之后新出现的全部作品并认一遍（一共最多读 maxDetailReads 件详情）。账号不存在 404；网易读不了时同读接口的错误。
func (s *Store) UncertainCreates(ctx context.Context, a Actor, accountID int64) (*UncertainList, error) {
	if !a.Operate {
		return nil, apperr.Forbidden()
	}
	if err := accountExists(ctx, s.DB, accountID); err != nil {
		return nil, err
	}
	entries, err := openCreates(ctx, s.DB, accountID, 0)
	if err != nil {
		return nil, err
	}
	out := &UncertainList{AccountID: accountID, ListComplete: true, Items: []UncertainCreate{}}
	if len(entries) == 0 {
		return out, nil
	}
	ctx = accounts.Foreground(ctx)
	views, list, err := s.readCreates(ctx, accountID, entries)
	if err != nil {
		return nil, err
	}
	out.ReadAt, out.ListComplete, out.ListProblem = s.now(), list.complete, list.problem
	for _, v := range views {
		out.Items = append(out.Items, *v)
	}
	return out, nil
}

type createList struct {
	complete bool
	problem  string
}

// readCreates 读一次作品列表，给每条列出基线之后新出现的全部作品、认一遍。
func (s *Store) readCreates(ctx context.Context, accountID int64, entries []*uncertainCreate) ([]*UncertainCreate, createList, error) {
	if s.Sender == nil {
		return nil, createList{}, apperr.New(http.StatusConflict, "sender_unavailable", "服务没有接上网易")
	}
	l, err := s.Sender.ListItems(ctx, accountID, "pe")
	if err != nil {
		return nil, createList{}, err
	}
	known, err := knownItems(ctx, s.DB, 0)
	if err != nil {
		return nil, createList{}, err
	}
	budget := maxDetailReads
	var out []*UncertainCreate
	for _, e := range entries {
		found := e.candidates(l.Items, 0)
		s.recognize(ctx, accountID, "pe", found, e.marks, map[string]matchResult{}, known, &budget, nil)
		v, err := s.uncertainView(ctx, e, found, l.Complete, true)
		if err != nil {
			return nil, createList{}, err
		}
		out = append(out, v)
	}
	return out, createList{complete: l.Complete, problem: listProblem(l)}, nil
}

func accountExists(ctx context.Context, q db.Querier, accountID int64) error {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM netease_accounts WHERE id = ?`, accountID).Scan(&one)
	if err == sql.ErrNoRows {
		return apperr.NotFound("网易账号不存在")
	}
	return err
}

// resolvePre 是手动了结之前不用读网易、不用确认身份就能判定的：权限 403、不存在（或不是这个账号的）404、已经了结 409
// already_resolved、decision 不对 400 bad_decision、那份提交还没定结论 409 submission_open；not_created 另有没带确认字段 400
// confirmation_required、离那次写不到 24 小时 409 resolve_too_soon（带 Retry-After）；matched 的 item_id 不是 19 位数字 400
// bad_item_id。
func (s *Store) resolvePre(ctx context.Context, q db.Querier, a Actor, accountID, id int64, in UncertainResolveInput) (*uncertainCreate, error) {
	if !a.Operate {
		return nil, apperr.Forbidden()
	}
	e, err := loadCreate(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if e == nil || e.accountID != accountID {
		return nil, apperr.NotFound("这个网易账号名下没有这一条未了结的新建")
	}
	if e.resolvedAt.Valid {
		return nil, apperr.New(http.StatusConflict, "already_resolved", "这一条已经了结了")
	}
	if in.Decision != DecisionNotCreated && in.Decision != DecisionMatched {
		return nil, apperr.BadRequest("bad_decision", "decision 是 not_created（没建成）或 matched（选中一件）")
	}
	if e.submissionID.Valid {
		var state string
		if err := q.QueryRowContext(ctx, `SELECT state FROM submissions WHERE id = ?`, e.submissionID.Int64).Scan(&state); err != nil &&
			err != sql.ErrNoRows {
			return nil, err
		}
		if state == StateSending || state == StateUnknown || state == StateConfirmQueue {
			return nil, apperr.New(http.StatusConflict, "submission_open",
				fmt.Sprintf("那份提交（%d）还没定结论：在那份提交上核对、定结论（算成功时一并了结）", e.submissionID.Int64))
		}
	}
	switch in.Decision {
	case DecisionNotCreated:
		if !in.ConfirmedNotOnNetease {
			return nil, apperr.BadRequest("confirmation_required", "要带 confirmed_not_on_netease: true：先在网易的网页上确认那次没有建成")
		}
		if wait := e.since() + int64(UncertainWait/time.Second) - s.now(); wait > 0 {
			return nil, &RetryError{After: time.Duration(wait) * time.Second, app: apperr.New(http.StatusConflict, "resolve_too_soon",
				fmt.Sprintf("离那次写不到 %d 小时（还要 %d 分钟）", int(UncertainWait/time.Hour), (wait+59)/60))}
		}
	case DecisionMatched:
		if len(in.ItemID) != 19 || !allDigits(in.ItemID) {
			return nil, apperr.BadRequest("bad_item_id", "item_id 是基线之后新出现的一件作品的编号（19 位数字）")
		}
	}
	return e, nil
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// CheckResolveUncertain 是手动了结之前、不用确认身份就能判定的拒绝（见 resolvePre）。
func (s *Store) CheckResolveUncertain(ctx context.Context, a Actor, accountID, id int64, in UncertainResolveInput) error {
	_, err := s.resolvePre(ctx, s.DB, a, accountID, id, in)
	return err
}

// ResolveUncertain 手动了结一条（身份确认由接口层做）：先照 resolvePre 再查，再读一次作品列表（前台），列出基线之后新出现的全部
// 作品：
//   - not_created：列表要完整（409 list_incomplete），没有同名的（409 same_name_found，detail 列出编号：只能选中它）；
//   - matched：item_id 要是其中一件、不是平台自己发过的（400 bad_item_id）。
//
// 了结（resolved_by 是这个人），审计 uploads.uncertain_create_resolved（目标是这一条的编号；详情：账号、提交、方式、选中的作品、
// 当时列出的全部作品编号、列表完不完整）。返回了结之后的这一条。
func (s *Store) ResolveUncertain(ctx context.Context, a Actor, accountID, id int64, in UncertainResolveInput) (*UncertainCreate, error) {
	e, err := s.resolvePre(ctx, s.DB, a, accountID, id, in)
	if err != nil {
		return nil, err
	}
	ctx = accounts.Foreground(ctx)
	views, list, err := s.readCreates(ctx, accountID, []*uncertainCreate{e})
	if err != nil {
		return nil, err
	}
	v := views[0]
	listed := make([]string, 0, len(v.Found))
	for _, it := range v.Found {
		listed = append(listed, it.ItemID)
	}
	matched := ""
	switch in.Decision {
	case DecisionNotCreated:
		if !list.complete {
			return nil, apperr.New(http.StatusConflict, "list_incomplete", list.problem+"：过一会儿再了结")
		}
		if len(v.SameName) > 0 {
			return nil, apperr.New(http.StatusConflict, "same_name_found",
				"基线之后新出现的作品里有同名的（"+joinIDs(v.SameName)+"）：在网易的网页上看是不是它；是的话选中它（matched）")
		}
		if ids := sameMatched(v.Found); len(ids) > 0 {
			return nil, apperr.New(http.StatusConflict, "same_found", sameFoundText(v.Found))
		}
	case DecisionMatched:
		i := slices.IndexFunc(v.Found, func(it CheckItem) bool { return it.ItemID == in.ItemID })
		if i < 0 || !selectable(v.Found[i]) {
			return nil, apperr.BadRequest("bad_item_id", "item_id 要是基线之后新出现的、不是平台自己发过的作品之一")
		}
		// 凭文件地址认出了那次建成的作品：只能选它，只凭 md5 的、别的都不能选（b119）。
		if rc := recognizedOf(v.Found); rc.url >= 0 && in.ItemID != v.Found[rc.url].ItemID {
			return nil, apperr.BadRequest("bad_item_id", "凭文件的地址认出了那次建成的作品 "+v.Found[rc.url].ItemID+"：只能选它")
		}
		// 只凭资源包 md5 认出来的（b117）：可能是另建的，要人确认在网易的网页上看过。
		if v.Found[i].Match == MatchSame && v.Found[i].MatchBy == MatchByMD5 && !in.ConfirmedPlatformCreated {
			return nil, apperr.BadRequest("confirmation_required", "作品 "+in.ItemID+" 只有资源包的 md5 和那次的一样（文件的地址一个都不同）："+
				"可能是那次建成的，也可能是有人用同一个资源包另建的。在网易的网页上看过、确实是那次建的，带 confirmed_platform_created: true")
		}
		// 不是认出来的、也不同名的：门槛同"没建成"（r13 N2）——离最后一次写满 24 小时、列表完整、带 confirmed_same_work。
		if !directMatch(v.Found[i]) {
			switch {
			case !in.ConfirmedSameWork:
				return nil, apperr.BadRequest("confirmation_required", "选中的不是认出来的、也不同名：要带 confirmed_same_work: true（在网易的网页上确认那次建成的就是它）")
			case !list.complete:
				return nil, apperr.New(http.StatusConflict, "list_incomplete", list.problem+"：过一会儿再了结")
			}
			if wait := e.since() + int64(UncertainWait/time.Second) - s.now(); wait > 0 {
				return nil, &RetryError{After: time.Duration(wait) * time.Second, app: apperr.New(http.StatusConflict, "resolve_too_soon",
					fmt.Sprintf("选中认不出的作品要离那份提交最后一次写满 %d 小时（还要 %d 分钟）", int(UncertainWait/time.Hour), (wait+59)/60))}
			}
		}
		matched = in.ItemID
	}
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if _, err := s.resolvePre(ctx, tx, a, accountID, id, in); err != nil {
			return err
		}
		now := s.now()
		res, err := tx.ExecContext(ctx, `UPDATE uncertain_creates SET resolved_at = ?, resolution = ?, matched_item_id = NULLIF(?, ''), resolved_by = ?
			WHERE id = ? AND resolved_at IS NULL`, now, in.Decision, matched, a.UserID, id)
		if err != nil {
			return err
		}
		if !rowsOne(res) {
			return apperr.New(http.StatusConflict, "already_resolved", "这一条已经了结了")
		}
		detail := map[string]any{"account_id": accountID, "decision": in.Decision, "listed": listed, "list_complete": list.complete,
			"item_name": e.name}
		if e.submissionID.Valid {
			detail["submission_id"] = e.submissionID.Int64
		}
		if matched != "" {
			detail["item_id"] = matched
		}
		if in.Decision == DecisionNotCreated {
			detail["confirmed_not_on_netease"] = true
		}
		if in.ConfirmedSameWork {
			detail["confirmed_same_work"] = true
		}
		if in.ConfirmedPlatformCreated {
			detail["confirmed_platform_created"] = true
		}
		if s.Audit == nil {
			return nil
		}
		return s.Audit(ctx, tx, ActionUncertainResolved, strconv.FormatInt(id, 10), detail)
	})
	if err != nil {
		return nil, err
	}
	e, err = loadCreate(ctx, s.DB, id)
	if err != nil || e == nil {
		return nil, err
	}
	return s.uncertainView(ctx, e, v.Found, list.complete, true)
}

// OpenCreateCounts 是每个网易账号名下没了结的新建的条数（只查库）。
func (s *Store) OpenCreateCounts(ctx context.Context) (map[int64]int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT account_id, COUNT(*) FROM uncertain_creates WHERE resolved_at IS NULL GROUP BY account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// UncertainSummary 是全部网易账号名下没了结的新建的个数（只查库，不读网易；要 works.operate）：只列有的账号。
type UncertainSummary struct {
	Total    int                   `json:"total"`
	Accounts []UncertainAccountSum `json:"accounts" doc:"有没了结的新建的账号（open > 0），按账号的排序"`
}

// UncertainAccountSum 是一个账号的个数。
type UncertainAccountSum struct {
	AccountID    int64  `json:"account_id"`
	AccountLabel string `json:"account_label"`
	Open         int    `json:"open"`
}

// UncertainCreatesSummary 见 UncertainSummary。
func (s *Store) UncertainCreatesSummary(ctx context.Context, a Actor) (*UncertainSummary, error) {
	if !a.Operate {
		return nil, apperr.Forbidden()
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT u.account_id, COALESCE(n.label, ''), COUNT(*) FROM uncertain_creates u
		LEFT JOIN netease_accounts n ON n.id = u.account_id WHERE u.resolved_at IS NULL
		GROUP BY u.account_id ORDER BY COALESCE(n.sort_order, 0), u.account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &UncertainSummary{Accounts: []UncertainAccountSum{}}
	for rows.Next() {
		var a UncertainAccountSum
		if err := rows.Scan(&a.AccountID, &a.AccountLabel, &a.Open); err != nil {
			return nil, err
		}
		out.Total += a.Open
		out.Accounts = append(out.Accounts, a)
	}
	return out, rows.Err()
}
