package promotions

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/netease"
)

func (s *Sender) begin() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.Err() != nil {
		return apperr.New(http.StatusServiceUnavailable, "shutting_down", "服务正在退出")
	}
	s.wg.Add(1)
	return nil
}

// 任务只因人工点击而创建，取消浏览器请求不会重复发起。服务退出时中断，明确区分发送前和发送后。
func (s *Sender) background(parent context.Context, op operation, work func(context.Context, *operation) error) {
	defer s.wg.Done()
	base := context.WithoutCancel(parent)
	ctx, cancel := context.WithTimeout(base, 6*time.Minute)
	stop := context.AfterFunc(s.life, cancel)
	defer cancel()
	defer stop()
	var err error
	ok := s.guard.Run(s.log, "推广位单件申请", func() { err = work(ctx, &op) })
	if !ok || err != nil {
		// 错误可能包含外部地址，日志中只记录随机操作号和阶段。
		s.log.Warn("推广位操作中断", "operation", op.ID, "state", op.State)
	}
	save, done := context.WithTimeout(base, 10*time.Second)
	defer done()
	if err := s.interrupt(save, &op); err != nil {
		s.log.Error("推广位进度未能保存", "operation", op.ID)
	}
}

func (s *Sender) Start(ctx context.Context, a Operator, account int64, in Approval) (Operation, error) {
	t, err := s.approved(a, account, in)
	if err != nil {
		return Operation{}, err
	}
	if err = s.begin(); err != nil {
		return Operation{}, err
	}
	op, launch, err := s.claim(ctx, a, t)
	if !launch {
		s.wg.Done()
		return op.Operation, err
	}
	go s.background(ctx, op, func(ctx context.Context, op *operation) error { return s.execute(ctx, a, op) })
	return op.Operation, nil
}

func (s *Sender) verify(ctx context.Context, q db.Querier, a Operator, op *operation, e evidence) (*proposal, error) {
	if err := a.Authorize(ctx, q); err != nil {
		return nil, err
	}
	if op.Expires <= s.store.Now().Unix() {
		return nil, expired()
	}
	if op.ScheduledAt != 0 {
		if err := s.checkLinkedSlot(ctx, q, a, *op); err != nil {
			return nil, err
		}
	}
	p, err := s.assess(ctx, q, op.AccountID, op.Target, e, op.ID, op.Automatic || op.ScheduledAt != 0)
	if err != nil {
		return nil, err
	}
	if p.op.Fingerprint != op.Fingerprint || p.op.Developer != op.Developer {
		return nil, expired()
	}
	return p, nil
}

func (s *Sender) refresh(ctx context.Context, a Operator, op *operation) (*proposal, evidence, error) {
	e, err := s.read(ctx, a.Remote, op.AccountID, op.Start)
	if err != nil {
		return nil, e, err
	}
	var p *proposal
	err = db.ReadTx(ctx, s.store.DB, func(tx *sql.Tx) error {
		p, err = s.verify(ctx, tx, a, op, e)
		return err
	})
	return p, e, err
}

// 只有本地检查产生的固定错误可以出现在持久化原因里，网易原文、文件凭证等不能带出。
func stopReason(err error) string {
	if e, ok := apperr.As(err); ok {
		switch e.Code {
		case "promotion_review_changed":
			return "核对单或申请条件已变化"
		case "promotion_not_ready":
			return "目标周、资格或名额已变化"
		case "not_authenticated", "reauth_required", "forbidden", "totp_setup_required", "password_change_required":
			return "身份确认或申请权限已失效"
		case "netease_identity_mismatch", "netease_identity_unverified":
			return "网易账号身份待核实"
		case "netease_unavailable":
			return "网易账号或上传服务不可用"
		case "promotions_incomplete":
			return "网易申请记录未读全"
		}
	}
	return "未能核实申请条件"
}

func (s *Sender) execute(ctx context.Context, a Operator, op *operation) error {
	fail := func(reason string) error {
		return s.change(ctx, op, "failed", reason, nil)
	}
	p, e, err := s.refresh(ctx, a, op)
	if err != nil {
		return fail(stopReason(err) + "，未提交")
	}
	imageURL := op.ImageURL
	if op.Attempt == 0 {
		data, err := s.uploadImage(ctx, p.image)
		if err != nil {
			return fail("宣传图校验失败，未提交")
		}
		file := netease.UploadFile{Name: "promotion." + p.image.Format, ContentType: "image/" + p.image.Format, Body: bytes.NewReader(data), Size: int64(len(data))}
		imageURL, err = a.Remote.UploadPromotion(ctx, op.AccountID, file, func() error {
			return s.change(ctx, op, "uploading", "", func(tx *sql.Tx, v *operation) error {
				_, err := s.verify(ctx, tx, a, v, e)
				return err
			})
		})
		if err != nil || imageURL == "" || op.State != "uploading" {
			// 只使用受控的分类信息。底层错误和原始回执可能包含签名或临时凭证。
			var uploadErr *netease.PromotionUploadError
			switch {
			case errors.As(err, &uploadErr):
				return fail(uploadErr.Error() + "，未提交申请")
			case op.State != "uploading":
				return fail("宣传图上传前检查失败，" + stopReason(err) + "，未提交申请")
			default:
				return fail("未能确认宣传图上传成功，未提交申请")
			}
		}
		// 图片处理和上传期间，官网可能多了一笔人工申请。
		p, e, err = s.refresh(ctx, a, op)
		if err != nil {
			return fail("宣传图已上传，" + stopReason(err) + "，未提交申请")
		}
	}
	input := netease.PromotionApply{ItemID: op.ItemID, Start: op.Start, Feature: p.review.Feature,
		Activity: p.review.Activity, Update: p.review.Update, Extra: p.review.Extra, ImageURL: imageURL}
	// 以第一次 is_check=false 的正文为准，二次确认只允许切换这个布尔值。
	body, err := input.Body()
	if err != nil || (op.Attempt == 1 && digest(body) != op.RequestDigest) {
		return fail("申请图文与上次核对不一致，未提交")
	}
	input.Confirmed = op.Attempt == 1
	reply, err := a.Remote.ApplyPromotion(ctx, op.AccountID, input, func() error {
		return s.change(ctx, op, "submitting", "", func(tx *sql.Tx, v *operation) error {
			if _, err := s.verify(ctx, tx, a, v, e); err != nil {
				return err
			}
			v.ImageURL, v.RequestDigest = imageURL, digest(body)
			v.Sent = s.store.Now().Unix()
			v.Attempt++
			return nil
		})
	})
	if op.State != "submitting" {
		return fail(stopReason(err) + "，未提交申请")
	}
	// 从这里开始，任何无法确定结果的情况都保留占位。明确未发出或被拒绝才释放。
	switch reply.Outcome {
	case netease.WriteNotSent:
		return fail("申请请求未发出")
	case netease.WriteNotLoggedIn:
		return fail("网易登录已失效，申请未受理")
	case netease.WriteRejected:
		return fail("网易拒绝了申请，请在官网核对申请条件")
	}
	err = s.change(ctx, op, "verifying", "", func(_ *sql.Tx, v *operation) error {
		if reply.Outcome == netease.WriteOK {
			v.RemoteID = reply.ID
			v.RepeatPending = reply.Repeat && v.Attempt == 1
			// 手动领取的排期沿用原核对期限，防止二次确认延至该时段结束之后。
			if v.RepeatPending && v.ScheduledAt == 0 {
				v.Expires = s.store.Now().Add(reviewTTL).Unix()
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	auto := op.Attempt == 1 && op.RepeatPending && a.job != nil && reply.KnownRepeat && a.job.cfg.repeatHash == digest([]byte(repeatWarning))
	if err = s.readBack(ctx, a, op, Resolution{autoContinue: auto}); err != nil {
		return err
	}
	// 只对已授权的固定同周期提示继续一次。每一次均先确认没有回执，重新查询资格，复核相同的正文摘要。
	if auto && op.State == "checking" {
		return s.execute(ctx, a, op)
	}
	return nil
}

type Resolution struct {
	Absent       bool
	Receipt      string
	autoContinue bool
}

// Check 仅重新读取网易，不上传、不提交。人工解除无回执的占位还须重新确认身份、等待回读窗口并再次查空。
func (s *Sender) Check(ctx context.Context, a Operator, account int64, id string, decision Resolution) (Operation, error) {
	op, err := operationIn(ctx, s.store.DB, account, id)
	if err != nil {
		return Operation{}, err
	}
	if op.State != "unknown" {
		return Operation{}, stopped("只有结果不明的申请可以回查")
	}
	if decision.Receipt != "" && (!op.Conflict || decision.Absent) {
		return Operation{}, stopped("只有回执冲突的申请可以核对受理编号")
	}
	if decision.Absent && !s.canRelease(op) {
		return Operation{}, stopped("提交满 10 分钟且没有受理回执后，才能核实未受理")
	}
	if err = s.begin(); err != nil {
		return Operation{}, err
	}
	err = s.change(ctx, &op, "verifying", "", func(tx *sql.Tx, _ *operation) error {
		if decision.Absent || decision.Receipt != "" {
			return a.Authorize(ctx, tx)
		}
		return nil
	})
	if err != nil {
		s.wg.Done()
		return Operation{}, err
	}
	go s.background(ctx, op, func(ctx context.Context, op *operation) error { return s.readBack(ctx, a, op, decision) })
	return op.Operation, nil
}

func (s *Sender) canRelease(op operation) bool {
	return op.Sent != 0 && op.RemoteID == "" && !op.RepeatPending && !op.Conflict && s.store.Now().Unix() >= op.Sent+int64(resolveDelay/time.Second)
}

func (s *Sender) readBack(ctx context.Context, a Operator, op *operation, decision Resolution) error {
	unknown := func(reason string) error { return s.change(ctx, op, "unknown", reason, nil) }
	records, err := a.Remote.ReadPromotionRecords(ctx, op.AccountID)
	if err != nil {
		return unknown("未读全网易记录，请稍后核对")
	}
	d, err := developerOf(ctx, s.store.DB, op.AccountID)
	if err != nil || d.key != op.Developer || d.block != "" {
		return unknown("开发者身份待核实")
	}
	var before []string
	if json.Unmarshal([]byte(op.Baseline), &before) != nil {
		return unknown("申请前记录无法核实")
	}
	var matches []string
	for _, r := range records {
		if r.Start != op.Start || r.Platform != netease.PlatformPE {
			continue
		}
		// 同周可能属于本件的残缺记录不能当作查无申请，尤其不能据此允许二次提交或释放占位。
		if (r.ItemID == "" && (r.PositionID == "6" || r.PositionID == "")) || (r.ItemID == op.ItemID && r.PositionID == "") {
			return unknown("同一展示周的申请记录缺少作品号或位置，请稍后核对")
		}
		if r.ItemID != op.ItemID || r.PositionID != "6" {
			continue
		}
		if slices.Contains(before, r.ID) {
			return unknown("申请编号与原记录冲突")
		}
		matches = append(matches, r.ID)
	}
	if decision.Receipt != "" {
		if !slices.Contains(matches, decision.Receipt) {
			return unknown("所填申请号与该组件、位置或展示周不符")
		}
		return s.change(ctx, op, "done", "已人工核实网易受理编号", func(tx *sql.Tx, v *operation) error {
			v.RemoteID = decision.Receipt
			v.matchedManually = true
			return a.Authorize(ctx, tx)
		})
	}
	if len(matches) == 1 && (op.RemoteID == "" || op.RemoteID == matches[0]) {
		return s.change(ctx, op, "done", "已在网易申请记录中核实", func(_ *sql.Tx, v *operation) error { v.RemoteID = matches[0]; return nil })
	}
	if len(matches) > 0 {
		reason := "回执与网易记录的申请号不一致，请在官网核对"
		if len(matches) > 1 {
			reason = fmt.Sprintf("查到 %d 条匹配记录，请在官网核对", len(matches))
		}
		return s.change(ctx, op, "unknown", reason, func(_ *sql.Tx, v *operation) error { v.Conflict = true; return nil })
	}
	if op.RemoteID != "" {
		return unknown("回执与网易记录尚未对应，请稍后核对")
	}
	if op.RepeatPending {
		if op.Expires <= s.store.Now().Unix() {
			return s.change(ctx, op, "cancelled", "二次确认已过期，未继续申请", nil)
		}
		if decision.autoContinue {
			// 一次事务内从回查转为重检，不向人工确认按钮暴露中间态。
			return s.change(ctx, op, "checking", "核对已授权的同周期提示", func(tx *sql.Tx, v *operation) error {
				if err := a.Authorize(ctx, tx); err != nil {
					return err
				}
				if err := s.checkTarget(ctx, tx, *v); err != nil {
					return err
				}
				v.RepeatPending = false
				_, err := tx.ExecContext(ctx, `UPDATE promotion_applications SET confirmed_by=? WHERE id=?`, a.UserID, v.ID)
				return err
			})
		}
		return s.change(ctx, op, "confirm", repeatWarning, nil)
	}
	if decision.Absent && s.canRelease(*op) {
		return s.change(ctx, op, "failed", "已人工核实网易未受理", func(tx *sql.Tx, _ *operation) error {
			return a.Authorize(ctx, tx)
		})
	}
	return unknown("尚未查到对应申请，禁止重复提交")
}
