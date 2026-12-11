package submissions

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/iam"
)

// 审计动作（对象都是提交编号）。
const (
	ActionCreated     = "uploads.submission_created"
	ActionFormUpdated = "uploads.form_updated"
	ActionSubmitted   = "uploads.submitted"
	ActionWithdrawn   = "uploads.withdrawn"
	ActionApproved    = "uploads.approved"
	ActionReturned    = "uploads.returned"
	ActionCancelled   = "uploads.cancelled"
	ActionFileAdded   = "uploads.file_added"
	ActionFileDeleted = "uploads.file_deleted"
	ActionFilesPurged = "uploads.files_purged"
	ActionFileMissing = "uploads.file_missing"
	// ActionFormPrefilled：更新类的提交第一次读到网易上的现状时，系统把没动过的键预填进资料（见 base.go）。
	ActionFormPrefilled = "uploads.form_prefilled"
)

// SelfApprovalAllowed 是"提交人能不能批准自己的提交"的规则（负责人 2026-12-09 定）：有 uploads.review.own（reviewOwn）就能；
// 没有的，只有在有审批权的有效账号只剩他一个时才能。reviewers 是此刻有审批权（uploads.review）的有效账号（启用中、改过初始
// 密码、设置了双因素身份认证：iam.Viewer.Usable）。can.approve 和 Approve 的 403 self_approval 都只看它。
func SelfApprovalAllowed(reviewOwn bool, reviewers []int64, submitter int64) bool {
	return reviewOwn || len(reviewers) == 1 && reviewers[0] == submitter
}

// reviewers 是此刻有审批权的有效账号（按编号）。
func reviewers(ctx context.Context, q db.Querier) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM users WHERE is_active = 1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []int64
	for _, id := range ids {
		v, err := iam.LoadViewer(ctx, q, id)
		if err != nil {
			return nil, err
		}
		if v != nil && v.Usable() && v.Has("uploads.review") {
			out = append(out, id)
		}
	}
	return out, nil
}

// can 是 a 对 sub 能做的操作。
func can(a Actor, sub *Submission, revs []int64) Can {
	mine := owns(a, sub.CreatedBy)
	c := Can{}
	if a.Submit && mine {
		c.Edit = editable(sub.State)
		c.Submit = editable(sub.State)
		c.Withdraw = sub.State == StatePending || sub.State == StateFailed
		c.Cancel = sub.State == StateDraft || sub.State == StatePending || sub.State == StateReturned
		c.RefreshBase = sub.Kind == KindUpdate && editable(sub.State)
	}
	if a.Review {
		c.Return = sub.State == StatePending
		c.Approve = sub.State == StatePending && (!mine || SelfApprovalAllowed(a.ReviewOwn, revs, a.UserID))
		if (open(sub.State) || reviewerCancellable(sub.State)) && !c.Cancel {
			// 以审批人的身份撤销（别人的，或者自己已批准的）：都要写原因。
			c.Cancel = true
			c.CancelNeedsNote = true
		}
	}
	c.Delete = mayDelete(a, sub) == nil
	return c
}

// contentDigest 是提交审批那一刻的内容摘要：资料（存进库的那段文字）、目标（种类、账号、平台、上架项）、每个文件的编号、
// 位置、大小、SHA-256（按编号排）。批准时再算一遍：不一样就是被改过了。
func contentDigest(sub *Submission, files []File) string {
	h := sha256.New()
	listing := int64(0)
	if sub.ListingID != nil {
		listing = *sub.ListingID
	}
	fmt.Fprintf(h, "arris-submission-v1\nkind=%s\naccount=%d\nplatform=%s\nlisting=%d\nschema=%d\nform=%d:%s\n",
		sub.Kind, sub.AccountID, sub.Platform, listing, sub.FormSchema, len(sub.FormText), sub.FormText)
	sorted := append([]File(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	for _, f := range sorted {
		slot := -1
		if f.Slot != nil {
			slot = *f.Slot
		}
		fmt.Fprintf(h, "file=%d role=%s slot=%d size=%d sha256=%s live=%t\n", f.ID, f.Role, slot, f.Size, f.SHA256, f.Live())
	}
	return hex.EncodeToString(h.Sum(nil))
}

// cleanNote 整理审批意见：去掉首尾空白，≤ MaxNoteRunes 个字，不能有控制字符（换行可以）。
func cleanNote(raw string) (string, error) {
	note := strings.TrimSpace(raw)
	if utf8.RuneCountInString(note) > MaxNoteRunes {
		return "", apperr.BadRequest("bad_note", fmt.Sprintf("意见不能超过 %d 个字", MaxNoteRunes))
	}
	for _, r := range note {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f || r == utf8.RuneError {
			return "", apperr.BadRequest("bad_note", "意见里不能有控制字符")
		}
	}
	return note, nil
}

// ───────────────────────── 建草稿 ─────────────────────────

// CreateInput 是建草稿的参数。
type CreateInput struct {
	Kind      string
	AccountID int64
	Platform  string
	ListingID *int64
}

// Create 建一份草稿。new 可以选任一启用中的网易账号；update 要选这个账号、这个平台下他能更新的上架项（Actor 的
// AllComponents / Components），已经从网易作品列表里消失的上架项 400 bad_listing，同一个上架项已经有没结束的提交时
// 409 submission_open；每人没结束的提交到了上限 409 quota_exceeded。update 的资料先填上组件名作为作品名。
// 审计 uploads.submission_created。
func (s *Store) Create(ctx context.Context, a Actor, in CreateInput) (*View, error) {
	if err := checkDraftTarget(a, in.Kind, in.Platform); err != nil {
		return nil, err
	}
	var id int64
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if err := checkAccountActive(ctx, tx, in.AccountID); err != nil {
			return err
		}
		// 按人的上限（评审 M2、复查 N1）：草稿、已退回、待审批的提交每人最多 MaxOpenSubmissionsPerUser 份，已批准的不算。
		var opened int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM submissions WHERE created_by = ? AND state IN `+personalStatesSQL,
			a.UserID).Scan(&opened); err != nil {
			return err
		}
		if opened >= MaxOpenSubmissionsPerUser {
			return errQuota("草稿、待审批、已退回的提交已有 %d 份（每人最多 %d 份），先撤销用不着的", opened, MaxOpenSubmissionsPerUser)
		}
		form := initialForm(in.Kind, in.Platform)
		switch {
		case in.Kind == KindNew && in.ListingID != nil:
			return apperr.BadRequest("bad_listing", "新建作品不选上架项")
		case in.Kind == KindUpdate && in.ListingID == nil:
			return apperr.BadRequest("bad_listing", "更新要选上架项")
		case in.Kind == KindUpdate:
			var componentID, accountID int64
			var platform, name string
			var missing bool
			err := tx.QueryRowContext(ctx, `SELECT l.component_id, l.account_id, l.platform, c.name, l.missing_since IS NOT NULL
				FROM listings l JOIN components c ON c.id = l.component_id WHERE l.id = ?`, *in.ListingID).
				Scan(&componentID, &accountID, &platform, &name, &missing)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && !a.mayUpdate(componentID)) {
				return apperr.NotFound("上架项") // 看不到的和不存在的一样
			}
			if err != nil {
				return err
			}
			if accountID != in.AccountID || platform != in.Platform {
				return apperr.BadRequest("bad_listing", "上架项不属于这个账号和平台")
			}
			if missing {
				return apperr.BadRequest("bad_listing", "这个上架项已经从网易的作品列表里消失了")
			}
			if name = strings.TrimSpace(name); name != "" && utf8.RuneCountInString(name) <= MaxTitleRunes && !hasControl(name) && !hasBidi(name) {
				form.setStr(FieldItemName, name)
			}
		}
		text, err := form.encode()
		if err != nil {
			return err
		}
		now := s.now()
		res, err := tx.ExecContext(ctx, `INSERT INTO submissions (kind, account_id, platform, listing_id, title, form, form_schema,
			initial_form_digest, state, revision, created_by, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'draft', 1, ?, ?, ?)`,
			in.Kind, in.AccountID, in.Platform, in.ListingID, form.str(FieldItemName), text, FormSchema, changeDigest(form, in.Platform), a.UserID, now, now)
		if isUniqueViolation(err) {
			return apperr.New(http.StatusConflict, "submission_open", "这个上架项已有一份没结束的提交")
		}
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if in.Kind == KindUpdate {
			// 网易上的现状由后台去读（见 base.go）；建草稿时的资料留作预填时"没动过"的基准。
			if _, err := tx.ExecContext(ctx, `INSERT INTO submission_bases (submission_id, status, seed, requested_at) VALUES (?, 'pending', ?, ?)`,
				id, text, now); err != nil {
				return err
			}
		}
		detail := map[string]any{"kind": in.Kind, "account_id": in.AccountID, "platform": in.Platform}
		if in.ListingID != nil {
			detail["listing_id"] = *in.ListingID
		}
		return s.audit(ctx, tx, ActionCreated, id, detail)
	})
	if err != nil {
		return nil, err
	}
	if in.Kind == KindUpdate {
		s.kickBases()
	}
	return s.Get(ctx, a, id)
}

// checkDraftTarget 是建草稿（和看建草稿的表单配置）先查的：要 uploads.submit（403），种类、平台对（400 invalid_input）。
func checkDraftTarget(a Actor, kind, platform string) error {
	if !a.Submit {
		return apperr.Forbidden()
	}
	if kind != KindNew && kind != KindUpdate {
		return apperr.BadRequest("invalid_input", "种类只能是 new 或 update")
	}
	if platform != "pe" && platform != "pc" {
		return apperr.BadRequest("invalid_input", "平台只能是 pe 或 pc")
	}
	return nil
}

// checkAccountActive：网易账号存在（404）、启用着（409 account_inactive）。
func checkAccountActive(ctx context.Context, q db.Querier, accountID int64) error {
	var active bool
	err := q.QueryRowContext(ctx, `SELECT is_active FROM netease_accounts WHERE id = ?`, accountID).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return apperr.NotFound("网易账号")
	}
	if err != nil {
		return err
	}
	if !active {
		return apperr.New(http.StatusConflict, "account_inactive", "这个网易账号已停用")
	}
	return nil
}

// initialForm 是刚建好的草稿的资料（更新类的另由 Create 填上组件名）。
func initialForm(kind, platform string) Form {
	form := Form{}
	if kind == KindNew && platform == "pe" {
		form[FieldPriType] = json.RawMessage(strconv.Itoa(AddonsPriType)) // 新建手机版作品默认 add-ons
	}
	return form
}

// DraftTemplate 是在网易账号 accountID 的平台 platform 上建一份 kind 种类的草稿时、草稿刚建好的样子（只有种类、账号、平台、
// 状态和初始的资料；不写库、不占名额、不选上架项）。给"不建草稿就读表单配置"用：拿它调 SlotsFor、OptionsFor，和建了草稿之后
// 详情里的图位、选项是同一段代码算的（更新类的 options.supported 按刚建好、还没读到网易现状时算）。
// 规则同建草稿：要 uploads.submit（403 forbidden），种类、平台不对 400 invalid_input，账号不存在 404、停用 409 account_inactive。
func (s *Store) DraftTemplate(ctx context.Context, a Actor, kind string, accountID int64, platform string) (*Submission, error) {
	if err := checkDraftTarget(a, kind, platform); err != nil {
		return nil, err
	}
	if err := checkAccountActive(ctx, s.DB, accountID); err != nil {
		return nil, err
	}
	return &Submission{Kind: kind, AccountID: accountID, Platform: platform, Form: initialForm(kind, platform), FormSchema: FormSchema,
		State: StateDraft}, nil
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// ───────────────────────── 改资料 ─────────────────────────

// mutable 在事务里读出一份草稿 / 已退回的提交，确认 a 是提交人、revision 对得上：给改资料、传文件、删文件用。
func mutable(ctx context.Context, q db.Querier, a Actor, id int64, revision *int64) (*Submission, error) {
	sub, err := load(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if !a.sees(sub.CreatedBy) {
		return nil, errNotFound()
	}
	if !a.Submit || !owns(a, sub.CreatedBy) {
		return nil, errNotOwner()
	}
	if revision != nil && *revision != sub.Revision {
		return nil, errRevision()
	}
	if !editable(sub.State) {
		return nil, errBadState(sub.State)
	}
	return sub, nil
}

// UpdateForm 按键合并改资料（值为 null 的键删掉，见 form.go）。只有提交人能改，只有 draft、returned 能改。和现在一样时
// 什么都不改（revision 不变、不记审计）。存一次资料的格式就记成 FormSchema。审计 uploads.form_updated（详情只列改了哪些键，
// 不记内容）。
//
// 规整时用到的：详情插图（info 里的 arris-file:）、网易现状正文里的图片地址和原有标签（更新类的提交，见 base.go）、默认标签表
// （新加的标签的 source，配置在事务之外先读好）。
func (s *Store) UpdateForm(ctx context.Context, a Actor, id, revision int64, patch map[string]json.RawMessage) (*View, error) {
	var table map[string]bool
	if pre, err := load(ctx, s.DB, id); err == nil {
		if table, err = s.tagTable(ctx, pre.AccountID); err != nil {
			return nil, err
		}
	}
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		sub, err := mutable(ctx, tx, a, id, &revision)
		if err != nil {
			return err
		}
		files, err := filesOf(ctx, tx, id)
		if err != nil {
			return err
		}
		base, err := loadBase(ctx, tx, id)
		if err != nil {
			return err
		}
		env := base.env()
		env.images, env.tagTable, env.platform = detailImages(files[id]), table, sub.Platform
		merged := mergeForm(sub.Form, patch)
		form, title, text, err := normalizeForm(merged, env)
		if err != nil {
			return err
		}
		if text == sub.FormText {
			return nil
		}
		var changed []string
		for k, v := range form {
			if old, ok := sub.Form[k]; !ok || string(old) != string(v) {
				changed = append(changed, k)
			}
		}
		for k := range sub.Form {
			if _, ok := form[k]; !ok {
				changed = append(changed, k)
			}
		}
		sort.Strings(changed)
		if _, err := tx.ExecContext(ctx, `UPDATE submissions SET form = ?, title = ?, form_schema = ?, revision = revision + 1, updated_at = ?
			WHERE id = ? AND revision = ?`, text, title, FormSchema, s.now(), id, revision); err != nil {
			return err
		}
		return s.audit(ctx, tx, ActionFormUpdated, id, map[string]any{"fields": changed, "revision": revision + 1})
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, a, id)
}

// ───────────────────────── 状态 ─────────────────────────

// transition 在事务里读出提交、按 check 判断能不能做、写新状态、记审计和通知。check 返回要写的 SET 子句和参数
// （revision、updated_at 由这里加）以及通知；revision 对不上 409 revision_conflict（先于状态判断：别人改过、撤回过的
// 都是这个）。
type change struct {
	set    string
	args   []any
	to     string
	note   string
	event  string
	detail map[string]any
	// dropSessions：作废这份提交上进行中的上传会话（批准、退回、撤销；评审 L2）。会话的行在同一个事务里删，临时文件在
	// 提交之后持锁删（删不掉的启动时收拾）。
	dropSessions bool
	// purgeFiles：当场清掉这份提交的文件（提交人撤销自己的；复查 N1）。和定期清理一样：行和 SHA-256 留着（purged_at、
	// files_purged_at），记审计 uploads.files_purged；先记库、提交之后再删文件（删不掉的没有"还在的行"了，启动时当孤儿删掉）。
	purgeFiles bool
}

func (s *Store) transition(ctx context.Context, a Actor, id, revision int64, action string,
	check func(tx *sql.Tx, sub *Submission) (*change, error)) (*View, error) {
	var dropped, purged []string
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		dropped, purged = nil, nil
		sub, err := load(ctx, tx, id)
		if err != nil {
			return err
		}
		if !a.sees(sub.CreatedBy) {
			return errNotFound()
		}
		if revision != sub.Revision {
			return errRevision()
		}
		ch, err := check(tx, sub)
		if err != nil {
			return err
		}
		now := s.now()
		set := "state = ?, revision = revision + 1, updated_at = ?"
		args := []any{ch.to, now}
		if ch.set != "" {
			set += ", " + ch.set
			args = append(args, ch.args...)
		}
		res, err := tx.ExecContext(ctx, `UPDATE submissions SET `+set+` WHERE id = ? AND revision = ?`, append(args, id, revision)...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errRevision()
		}
		if ch.dropSessions {
			if dropped, err = queryStrings(ctx, tx, `SELECT id FROM upload_sessions WHERE submission_id = ?`, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM upload_sessions WHERE submission_id = ?`, id); err != nil {
				return err
			}
		}
		detail := map[string]any{"from": sub.State, "to": ch.to, "revision": revision + 1}
		if ch.note != "" {
			detail["note"] = ch.note
		}
		for k, v := range ch.detail {
			detail[k] = v
		}
		if err := s.audit(ctx, tx, action, id, detail); err != nil {
			return err
		}
		if ch.purgeFiles {
			if purged, _, err = s.purgeFilesTx(ctx, tx, id, now); err != nil {
				return err
			}
		}
		if editable(ch.to) && sub.Kind == KindUpdate {
			// 回到能改的状态（撤回、被退回）：现状读到时提交已经提交审批了、还没预填过的，这时补上（评审 L2）。
			if err := s.prefillDueTx(ctx, tx, id); err != nil {
				return err
			}
		}
		if ch.event == "" {
			return nil
		}
		return s.notify(ctx, tx, Event{Kind: ch.event, SubmissionID: id, SubmissionKind: sub.Kind, Title: sub.Title,
			ComponentName: sub.ComponentName, AccountID: sub.AccountID, AccountLabel: sub.AccountLabel, Platform: sub.Platform,
			Submitter: sub.CreatorName, Note: ch.note})
	})
	if err != nil {
		return nil, err
	}
	s.removeTemps(dropped)
	s.removePurged(id, purged)
	return s.Get(ctx, a, id)
}

// removeTemps 持锁删掉已经作废的会话的临时文件（行已经删了）。删不掉的启动时收拾。
func (s *Store) removeTemps(ids []string) {
	if len(ids) == 0 {
		return
	}
	root, err := s.files()
	if err != nil {
		return
	}
	for _, k := range ids {
		unlock := s.locks.lock(k)
		_ = root.Remove(tmpPath(k))
		unlock()
	}
}

// Submit 提交审批（draft / returned → pending）：只有提交人能做；还差的（Blockers）409 submission_incomplete；算
// content_digest。通知"有新的待审批"。审计 uploads.submitted。
//
// 宣传图、资料的值按这一刻的配置和网易现状查（见 Blockers）：配置、现状在事务之外先读好（账号、平台、种类建草稿后不变）。
func (s *Store) Submit(ctx context.Context, a Actor, id, revision int64) (*View, error) {
	var rules checkRules
	if pre, err := load(ctx, s.DB, id); err == nil {
		if rules, err = s.rulesFor(ctx, pre); err != nil {
			return nil, err
		}
	}
	return s.transition(ctx, a, id, revision, ActionSubmitted, func(tx *sql.Tx, sub *Submission) (*change, error) {
		if !a.Submit || !owns(a, sub.CreatedBy) {
			return nil, errNotOwner()
		}
		if !editable(sub.State) {
			return nil, errBadState(sub.State)
		}
		files, err := filesOf(ctx, tx, sub.ID)
		if err != nil {
			return nil, err
		}
		if ps := problems(sub, files[sub.ID], rules); len(ps) > 0 {
			return nil, errIncompleteSubmission(ps)
		}
		digest := contentDigest(sub, files[sub.ID])
		return &change{to: StatePending, set: "content_digest = ?, submitted_at = ?", args: []any{digest, s.now()},
			event: EventSubmitted, detail: map[string]any{"content_digest": digest}}, nil
	})
}

// Withdraw 撤回（pending → draft；发送失败的 failed → draft：改资料、换文件之后要重新提交审批）：只有提交人能做。还没发出去的
// "待审批"通知不再发。审计 uploads.withdrawn。
func (s *Store) Withdraw(ctx context.Context, a Actor, id, revision int64) (*View, error) {
	return s.transition(ctx, a, id, revision, ActionWithdrawn, func(tx *sql.Tx, sub *Submission) (*change, error) {
		if !a.Submit || !owns(a, sub.CreatedBy) {
			return nil, errNotOwner()
		}
		if sub.State != StatePending && sub.State != StateFailed {
			return nil, errBadState(sub.State)
		}
		return &change{to: StateDraft, event: EventClosed}, nil
	})
}

// Return 退回（pending → returned）：有审批权的人，要写意见（自己的也能退回）。通知提交人那边（群里）。审计 uploads.returned。
func (s *Store) Return(ctx context.Context, a Actor, id, revision int64, note string) (*View, error) {
	note, err := cleanNote(note)
	if err != nil {
		return nil, err
	}
	if note == "" {
		return nil, apperr.BadRequest("note_required", "退回要写意见")
	}
	return s.transition(ctx, a, id, revision, ActionReturned, func(tx *sql.Tx, sub *Submission) (*change, error) {
		if !a.Review {
			return nil, apperr.Forbidden()
		}
		if sub.State != StatePending {
			return nil, errBadState(sub.State)
		}
		return &change{to: StateReturned, set: "reviewed_by = ?, reviewed_at = ?, review_note = ?, review_decision = 'returned'",
			args: []any{a.UserID, s.now(), note}, note: note, event: EventReturned, dropSessions: true}, nil
	})
}

// Cancel 撤销：提交人能撤销自己的 draft / pending / returned（不用写原因）；有审批权的人能撤销任何没结束的，以审批人的身份
// 撤销（别人的，或者自己已批准的）都要写原因（400 note_required），原因记在 review_note。撤销已批准的还要先做身份确认：
// confirmed 是接口层确认过身份（requireStepUp 通过）；没确认时 403 reauth_required，什么都没改（接口层先读一次状态，是
// 已批准的就先要求确认；这里是兜底：读完之后、撤销之前刚好被批准了的）。作废这份提交上进行中的上传会话。
// 审计 uploads.cancelled。
//
// 提交人撤销自己的（草稿、待审批、已退回）：文件当场清掉（复查 N1：这些不再算个人的额度，不清的话"传满、撤销、再传"能让
// 盘上的文件超过个人额度；没有要留给谁看的东西），审计另记 uploads.files_purged。审批人撤销的照旧留 PurgeAfter 再清。
func (s *Store) Cancel(ctx context.Context, a Actor, id, revision int64, note string, confirmed bool) (*View, error) {
	note, err := cleanNote(note)
	if err != nil {
		return nil, err
	}
	return s.transition(ctx, a, id, revision, ActionCancelled, func(tx *sql.Tx, sub *Submission) (*change, error) {
		mine := a.Submit && owns(a, sub.CreatedBy)
		switch {
		case mine && (sub.State == StateDraft || sub.State == StatePending || sub.State == StateReturned):
			return &change{to: StateCancelled, set: "ended_at = ?", args: []any{s.now()}, note: note, event: EventClosed,
				dropSessions: true, purgeFiles: true}, nil
		case a.Review && (open(sub.State) || reviewerCancellable(sub.State)):
			if (sub.State == StateApproved || reviewerCancellable(sub.State)) && !confirmed {
				return nil, ErrReauthRequired()
			}
			if note == "" {
				return nil, apperr.BadRequest("note_required", "撤销别人的提交、已批准的提交要写原因")
			}
			return &change{to: StateCancelled, set: "ended_at = ?, reviewed_by = ?, reviewed_at = ?, review_note = ?, " +
				"review_decision = 'cancelled'", args: []any{s.now(), a.UserID, s.now(), note}, note: note, event: EventClosed,
				dropSessions: true}, nil
		case !open(sub.State), mine:
			return nil, errBadState(sub.State) // 已经结束的、发送中、结果不明的；提交人想撤销已批准的（要审批人来）
		}
		return nil, apperr.Forbidden()
	})
}

// reviewerCancellable：发往网易之后、审批人还能撤销的状态（发送失败）。等确认排队（r10 复查：网易那边可能已经生效，按结果不明
// 处理，出路是核对后定结论，含"放弃"）、发送中、结果不明、
// 已传到网易的不能撤销（写作品的请求可能已经生效了）。
func reviewerCancellable(state string) bool {
	return state == StateFailed
}

// Approve 批准（pending → approved）：有审批权的人；提交人批准自己的要过 SelfApprovalAllowed（审计的详情里 self 为真）。身份确认由接口层在调用
// 之前做。批准前再核对一遍：资料和文件的摘要还是提交审批时的（409 content_changed），每个文件都还在（409 file_missing）、
// 重读一遍 SHA-256 没变（409 file_changed）。重读文件在事务外面；事务里再确认 revision 没变——pending 期间内容是冻结的，
// revision 没变就说明核对过的就是要批的这一版。审计 uploads.approved。
func (s *Store) Approve(ctx context.Context, a Actor, id, revision int64, note string) (*View, error) {
	sub, note, err := s.approvePrecheck(ctx, a, id, revision, note)
	if err != nil {
		return nil, err
	}
	files, err := filesOf(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	if contentDigest(sub, files[id]) != sub.ContentDigest {
		return nil, apperr.New(http.StatusConflict, "content_changed", "提交的内容和提交审批时不一样了")
	}
	if err := s.verifyFiles(ctx, files[id]); err != nil {
		return nil, err
	}
	return s.transition(ctx, a, id, revision, ActionApproved, func(tx *sql.Tx, cur *Submission) (*change, error) {
		if cur.State != StatePending || cur.ContentDigest != sub.ContentDigest {
			return nil, errRevision()
		}
		return &change{to: StateApproved, set: "reviewed_by = ?, reviewed_at = ?, review_note = ?, review_decision = 'approved'",
			args: []any{a.UserID, s.now(), nullString(note)}, note: note, event: EventApproved,
			detail: approveDetail(a, sub), dropSessions: true}, nil
	})
}

// approveDetail 是批准的审计详情：内容摘要；提交人批准自己的另带 self: true（便于筛）。
func approveDetail(a Actor, sub *Submission) map[string]any {
	d := map[string]any{"content_digest": sub.ContentDigest}
	if owns(a, sub.CreatedBy) {
		d["self"] = true
	}
	return d
}

// CheckApprove 是批准之前、不用身份确认就能判定的拒绝（联调：先说"不能批自己的"，别先要人确认身份）：意见不合规 400、没有
// 审批权 403、看不到或不存在 404、revision 对不上 409 revision_conflict、不是待审批 409 bad_state、提交人批自己的又过不了
// SelfApprovalAllowed 403 self_approval。都没有时返回 nil，接口层再做身份确认、调 Approve（它照样再查一遍）。
func (s *Store) CheckApprove(ctx context.Context, a Actor, id, revision int64, note string) error {
	_, _, err := s.approvePrecheck(ctx, a, id, revision, note)
	return err
}

func (s *Store) approvePrecheck(ctx context.Context, a Actor, id, revision int64, note string) (*Submission, string, error) {
	note, err := cleanNote(note)
	if err != nil {
		return nil, "", err
	}
	if !a.Review {
		return nil, "", apperr.Forbidden()
	}
	sub, err := load(ctx, s.DB, id)
	if err != nil {
		return nil, "", err
	}
	if !a.sees(sub.CreatedBy) {
		return nil, "", errNotFound()
	}
	if revision != sub.Revision {
		return nil, "", errRevision()
	}
	if sub.State != StatePending {
		return nil, "", errBadState(sub.State)
	}
	if owns(a, sub.CreatedBy) && !a.ReviewOwn {
		revs, err := reviewers(ctx, s.DB)
		if err != nil {
			return nil, "", err
		}
		if !SelfApprovalAllowed(a.ReviewOwn, revs, a.UserID) {
			return nil, "", apperr.New(http.StatusForbidden, "self_approval", "不能批准自己的提交（要有「批准自己的提交」权限，或者有审批权的有效账号只有你一个）")
		}
	}
	return sub, note, nil
}

// CheckCancel 是撤销之前、不用身份确认就能判定的（同 CheckApprove）：意见不合规 400、看不到 404、revision 对不上 409、
// 状态不对 409 bad_state、要写原因却没写 400 note_required、没有权限 403。都没有时 reauth 说要不要先做身份确认（以审批人的
// 身份撤销已批准的）。规则同 Cancel。
func (s *Store) CheckCancel(ctx context.Context, a Actor, id, revision int64, note string) (reauth bool, err error) {
	note, err = cleanNote(note)
	if err != nil {
		return false, err
	}
	sub, err := load(ctx, s.DB, id)
	if err != nil {
		return false, err
	}
	if !a.sees(sub.CreatedBy) {
		return false, errNotFound()
	}
	if revision != sub.Revision {
		return false, errRevision()
	}
	mine := a.Submit && owns(a, sub.CreatedBy)
	switch {
	case mine && (sub.State == StateDraft || sub.State == StatePending || sub.State == StateReturned):
		return false, nil
	case a.Review && (open(sub.State) || reviewerCancellable(sub.State)):
		if note == "" {
			return false, apperr.BadRequest("note_required", "撤销别人的提交、已批准的提交要写原因")
		}
		return sub.State == StateApproved || reviewerCancellable(sub.State), nil
	case !open(sub.State), mine:
		return false, errBadState(sub.State)
	}
	return false, apperr.Forbidden()
}

// CancelsAsReviewer 判断 a 撤销提交 id 会不会走"以审批人的身份撤销"那一支（要写原因；已批准的还要身份确认），只读，不看
// 原因。先回答看不到、不存在 404，revision 对不上 409 revision_conflict（同 CheckCancel 的先后）。提交人撤销自己的草稿、
// 待审批、已退回时为假；别的情况（状态不对、没权限）也为假，由 CheckCancel 照常回答。访问令牌只能走提交人那一支：接口层
// 据此在别的检查之前拒掉审批人那一支。
func (s *Store) CancelsAsReviewer(ctx context.Context, a Actor, id, revision int64) (bool, error) {
	sub, err := load(ctx, s.DB, id)
	if err != nil {
		return false, err
	}
	if !a.sees(sub.CreatedBy) {
		return false, errNotFound()
	}
	if revision != sub.Revision {
		return false, errRevision()
	}
	if a.Submit && owns(a, sub.CreatedBy) && (sub.State == StateDraft || sub.State == StatePending || sub.State == StateReturned) {
		return false, nil
	}
	return a.Review && (open(sub.State) || reviewerCancellable(sub.State)), nil
}

func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// ErrReauthRequired 是"要先做身份确认"（403 reauth_required，代号同 iam 的身份确认）：撤销已批准的提交时接口层没确认过身份。
func ErrReauthRequired() error {
	return apperr.New(http.StatusForbidden, "reauth_required", "撤销已批准的提交要先完成身份确认")
}

// verifyFiles 把每个文件重读一遍，核对 SHA-256。
func (s *Store) verifyFiles(ctx context.Context, files []File) error {
	root, err := s.files()
	if err != nil {
		return err
	}
	for _, f := range files {
		if !f.Live() {
			return apperr.New(http.StatusConflict, "file_missing", fmt.Sprintf("文件「%s」已经不在了", f.Name))
		}
		fh, err := root.Open(f.Path)
		if err != nil {
			if errors.Is(err, errNotExist) {
				return apperr.New(http.StatusConflict, "file_missing", fmt.Sprintf("文件「%s」已经不在了", f.Name))
			}
			return err
		}
		h := sha256.New()
		n, err := io.Copy(h, &ctxReader{ctx: ctx, r: fh})
		fh.Close()
		if err != nil {
			return err
		}
		if n != f.Size || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
			return apperr.New(http.StatusConflict, "file_changed", fmt.Sprintf("文件「%s」和上传时不一样了", f.Name))
		}
	}
	return nil
}

// ctxReader 在 ctx 结束后停止读（批准时重读大文件，客户端断开就不再读下去）。
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
