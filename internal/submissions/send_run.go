package submissions

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/netease"
)

// 发送的后台（send.go 的状态机里 sending/uploading 和 sending/committing 两个阶段由它做）：cmd/arris 的 sendLoop 在启动时、
// 被叫醒时（SendKick：发送、确认、确认排队之后）、每隔一阵调 RunSends，它为每份要做的提交起一个 goroutine（同一份同一时间
// 只有一个）。第一次调用时先收拾上次退出留下的：阶段是 writing 的（写作品的请求可能已经发出去了）一律记成结果不明。

const (
	// maxUploadAttempts：一个文件最多传几次（超时、断线、5xx 换个凭证重传；重传只是在文件服务器上多一个没人引用的文件）。
	maxUploadAttempts = 3
	// writeTimeout：写作品的请求最多等多久（不跟着服务退出取消：发出去了就等它回来，免得无谓的"结果不明"）。netease 的写请求
	// 不受 Client.HTTP 的 30 秒总超时限制（r10 M2），只看这个。
	writeTimeout = netease.WriteTimeout
	// maxReplyBytes：存下的网易回复最多这么多字节。
	maxReplyBytes = 64 << 10
)

// sendRunner 是进程里正在跑的发送任务。
type sendRunner struct {
	mu        sync.Mutex
	active    map[int64]context.CancelFunc
	progress  map[int64]*SendProgress
	wg        sync.WaitGroup
	recovered bool
	kickOnce  sync.Once
	kick      chan struct{}
}

func (s *Store) sendKickChan() chan struct{} {
	s.sendRun.kickOnce.Do(func() { s.sendRun.kick = make(chan struct{}, 1) })
	return s.sendRun.kick
}

func (s *Store) kickSends() {
	select {
	case s.sendKickChan() <- struct{}{}:
	default:
	}
}

// SendKick 是叫醒发送后台的通道（cmd/arris 的 sendLoop 等它）。
func (s *Store) SendKick() <-chan struct{} { return s.sendKickChan() }

// WaitSends 等进程里正在跑的发送任务都结束（服务退出时、测试里）。
func (s *Store) WaitSends() { s.sendRun.wg.Wait() }

// stopRun 叫停提交 id 正在跑的发送任务（取消发送时：正在传的文件当场停下）。
func (s *Store) stopRun(id int64) {
	s.sendRun.mu.Lock()
	cancel := s.sendRun.active[id]
	s.sendRun.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Store) setProgress(id int64, p *SendProgress) {
	s.sendRun.mu.Lock()
	defer s.sendRun.mu.Unlock()
	if s.sendRun.progress == nil {
		s.sendRun.progress = map[int64]*SendProgress{}
	}
	if p == nil {
		delete(s.sendRun.progress, id)
		return
	}
	s.sendRun.progress[id] = p
}

func (s *Store) setSent(id, sent int64) {
	s.sendRun.mu.Lock()
	defer s.sendRun.mu.Unlock()
	if p := s.sendRun.progress[id]; p != nil {
		p.Sent = sent
	}
}

// progressOf 是提交 id 正在传的文件（副本）；没在传时 nil。
func (s *Store) progressOf(id int64) *SendProgress {
	s.sendRun.mu.Lock()
	defer s.sendRun.mu.Unlock()
	if p := s.sendRun.progress[id]; p != nil {
		cp := *p
		return &cp
	}
	return nil
}

func (s *Store) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// RunSends 为每份要做的提交（sending/uploading、sending/committing，进程里还没在跑的）起一个后台任务，返回起了几个；不等
// 它们做完（WaitSends 等）。第一次调用时先把上次退出时停在 writing 的记成结果不明。
func (s *Store) RunSends(ctx context.Context) (int, error) {
	ctx = accounts.Foreground(ctx) // b88：发往网易是人发起的，这里起的任务调网易都排在后台前面
	if err := s.recoverSends(ctx); err != nil {
		return 0, err
	}
	ids, err := queryInts(ctx, s.DB, `SELECT s.id FROM submissions s JOIN submission_sends x ON x.submission_id = s.id
		WHERE s.state = 'sending' AND x.phase IN ('uploading', 'committing') ORDER BY s.id`)
	if err != nil {
		return 0, err
	}
	started := 0
	for _, id := range ids {
		s.sendRun.mu.Lock()
		if s.sendRun.active == nil {
			s.sendRun.active = map[int64]context.CancelFunc{}
		}
		if _, running := s.sendRun.active[id]; running {
			s.sendRun.mu.Unlock()
			continue
		}
		rctx, cancel := context.WithCancel(ctx)
		s.sendRun.active[id] = cancel
		s.sendRun.wg.Add(1)
		s.sendRun.mu.Unlock()
		started++
		go func() {
			defer s.sendRun.wg.Done()
			defer func() {
				s.sendRun.mu.Lock()
				delete(s.sendRun.active, id)
				s.sendRun.mu.Unlock()
				cancel()
				s.setProgress(id, nil)
			}()
			defer func() {
				if v := recover(); v != nil {
					s.logger().Error("发往网易的后台任务出了程序错误", "submission", id, "panic", fmt.Sprint(v))
				}
			}()
			s.runSend(rctx, id)
		}()
	}
	return started, nil
}

// recoverSends：上次退出时停在 writing 的（写作品的请求可能已经发出去了）记成结果不明。只在这个进程第一次跑时做。
func (s *Store) recoverSends(ctx context.Context) error {
	s.sendRun.mu.Lock()
	done := s.sendRun.recovered
	s.sendRun.recovered = true
	s.sendRun.mu.Unlock()
	if done {
		return nil
	}
	ids, err := queryInts(ctx, s.DB, `SELECT s.id FROM submissions s JOIN submission_sends x ON x.submission_id = s.id
		WHERE s.state = 'sending' AND x.phase = 'writing'`)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.settle(ctx, id, PhaseWriting, StateUnknown, ResultUnknown, "interrupted",
			"服务在写作品时停了：不知道网易收到没有，先核对", nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// runSend 做一份提交的发送：传文件，再（不用停下等确认时）写作品。
func (s *Store) runSend(ctx context.Context, id int64) {
	for ctx.Err() == nil {
		sub, err := load(ctx, s.DB, id)
		if err != nil || sub.State != StateSending {
			return
		}
		r, err := loadSend(ctx, s.DB, id)
		if err != nil || r == nil {
			return
		}
		switch nullText(r.phase) {
		case PhaseUploading:
			if !s.uploadAll(ctx, sub, r) {
				return
			}
		case PhaseCommitting:
			s.commitSend(ctx, sub, r)
			return
		default:
			return
		}
	}
}

// settle 把一份停在 from 阶段的发送收成 to（failed、unknown、confirm_queue、approved……）：revision 加 1、记审计
// uploads.send_result。res 是网易的回复（准备步骤失败时 nil）。阶段已经不是 from（被取消了）时什么都不做。
func (s *Store) settle(ctx context.Context, id int64, from, to, result, code, reason string, res *netease.WriteResult, queue *int64) error {
	wctx := context.WithoutCancel(ctx)
	return db.Tx(wctx, s.DB, func(tx *sql.Tx) error {
		var state, phase string
		err := tx.QueryRowContext(wctx, `SELECT s.state, COALESCE(x.phase, '') FROM submissions s JOIN submission_sends x ON x.submission_id = s.id
			WHERE s.id = ?`, id).Scan(&state, &phase)
		if errors.Is(err, sql.ErrNoRows) || err == nil && (state != StateSending || phase != from) {
			return nil
		}
		if err != nil {
			return err
		}
		now := s.now()
		if _, err := tx.ExecContext(wctx, `UPDATE submissions SET state = ?, revision = revision + 1, updated_at = ? WHERE id = ?`, to, now, id); err != nil {
			return err
		}
		var httpStatus any
		var status, msg, errs, reply string
		if res != nil {
			if res.HTTPStatus != 0 {
				httpStatus = res.HTTPStatus
			}
			status, msg, reply = res.Status, res.Msg, string(res.Body)
			if len(res.Errors) > 0 && json.Valid(res.Errors) {
				errs = string(res.Errors)
			}
			reply = truncUTF8(reply, maxReplyBytes)
		}
		// 写作品的结果不明（含要排队确认、被打断）：记下那一次写的时刻，基线从此锁定，再发要等够时间、核对够次数（send_guard.go）。
		uncertain := from == PhaseWriting && (to == StateUnknown || to == StateConfirmQueue)
		if _, err := tx.ExecContext(wctx, `UPDATE submission_sends SET phase = NULL, result = ?, error_code = NULLIF(?, ''), reason = NULLIF(?, ''),
			http_status = ?, netease_status = NULLIF(?, ''), netease_msg = NULLIF(?, ''), netease_errors = NULLIF(?, ''), reply = NULLIF(?, ''),
			queue_length = ?, updated_at = ?, uncertain_at = CASE WHEN ? THEN COALESCE(last_write_at, ?) ELSE uncertain_at END
			WHERE submission_id = ?`,
			result, code, reason, httpStatus, status, msg, errs, reply, queue, now, uncertain, now, id); err != nil {
			return err
		}
		if uncertain {
			// 新建的结果不明：记成账号名下未了结的新建（r10 复查 N4；同账号之后任何一次新建写之前都拿它再查）。
			if err := recordUncertainCreate(wctx, tx, id, now); err != nil {
				return err
			}
		}
		if result == ResultRejected {
			// 回执有没有有效期不知道：先按不过期处理，写作品被拒时作废这份提交的回执，再发时重传（多几个没人引用的文件，无害）。
			if _, err := tx.ExecContext(wctx, `DELETE FROM submission_receipts WHERE submission_id = ?`, id); err != nil {
				return err
			}
		}
		detail := map[string]any{"from": StateSending, "to": to, "phase": from, "result": result}
		if code != "" {
			detail["error_code"] = code
		}
		if httpStatus != nil {
			detail["http_status"] = httpStatus
		}
		if status != "" {
			detail["netease_status"] = status
		}
		return s.audit(wctx, tx, ActionSendResult, id, detail)
	})
}

func (s *Store) logSend(msg string, id int64, args ...any) {
	s.logger().Warn(msg, append([]any{"submission", id}, args...)...)
}

// uploadAll 传这一次要用、还没传过的文件（每传完一个记下回执）；都传完了按 pause_before_commit 停在待确认，或者接着写。返回
// 要不要接着做（阶段变成 committing）。
func (s *Store) uploadAll(ctx context.Context, sub *Submission, r *sendRow) bool {
	files, err := filesOf(ctx, s.DB, sub.ID)
	if err != nil {
		return false
	}
	receipts, err := loadReceipts(ctx, s.DB, sub.ID)
	if err != nil {
		return false
	}
	for _, f := range sendFiles(sub, files[sub.ID]) {
		if ctx.Err() != nil {
			return false
		}
		if rc, ok := receipts[sub.ID][f.ID]; ok && rc.SHA256 == f.SHA256 {
			continue
		}
		if !s.uploadOne(ctx, sub, f) {
			return false
		}
	}
	// 更新：读一次最新详情给预览用（读不到不要紧：预览照旧用快照，写之前还会再读）。
	var base any
	if sub.Kind == KindUpdate && s.Bases != nil {
		if raw, err := s.Bases.ReadItemDetail(ctx, sub.AccountID, sub.Platform, sub.ItemID); err == nil && json.Valid(raw) {
			base = string(raw)
		} else if ctx.Err() != nil {
			return false
		}
	}
	if needsMaster(sub, s.snapshotForm(ctx, sub.ID)) {
		// 设成副包：读一次主包的现状给预览用（读不到不挡：预览里写明没读到；写之前还要再读，那一次必须成功）。
		if _, err := s.readMaster(ctx, sub); err != nil {
			s.logSend("读主包的现状失败（给预览用的那次，不挡）", sub.ID, "reason", err.Error())
		}
		if ctx.Err() != nil {
			return false
		}
	}
	next := PhaseCommitting
	if r.pause {
		next = PhaseAwaitingCommit
	}
	wctx := context.WithoutCancel(ctx)
	moved := false
	err = db.Tx(wctx, s.DB, func(tx *sql.Tx) error {
		now := s.now()
		res, err := tx.ExecContext(wctx, `UPDATE submission_sends SET phase = ?, base_detail = COALESCE(?, base_detail), updated_at = ?
			WHERE submission_id = ? AND phase = 'uploading' AND (SELECT state FROM submissions WHERE id = ?) = 'sending'`,
			next, base, now, sub.ID, sub.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil
		}
		moved = true
		_, err = tx.ExecContext(wctx, `UPDATE submissions SET revision = revision + 1, updated_at = ? WHERE id = ?`, now, sub.ID)
		return err
	})
	return err == nil && moved && next == PhaseCommitting && ctx.Err() == nil
}

// uploadOne 传一个文件：要凭证、传；超时、断线、5xx 换个凭证重传（最多 maxUploadAttempts 次），4xx、主机不在白名单不重传。
// 成功时记下回执（原文）和审计；失败时这次发送收成 failed。返回成没成。
func (s *Store) uploadOne(ctx context.Context, sub *Submission, f sendFile) bool {
	s.setProgress(sub.ID, &SendProgress{FileID: f.ID, Role: f.Role, Slot: f.Slot, Name: f.Name, Size: f.Size})
	defer s.setProgress(sub.ID, nil)
	fail := func(code, reason string) bool {
		if ctx.Err() != nil {
			return false // 被取消了（取消发送、服务退出）：不记失败，阶段照旧
		}
		s.logSend("往网易传文件失败", sub.ID, "file", f.ID, "role", f.Role, "reason", reason)
		_ = s.settle(ctx, sub.ID, PhaseUploading, StateFailed, ResultFailed, code, reason, nil, nil)
		return false
	}
	root, err := s.files()
	if err != nil {
		return fail("file_missing", "暂存目录打不开")
	}
	// 传之前再核一次文件（r10 L2）：和入库时的 SHA-256 一样才传（没批准过的内容不传上去）。
	if err := s.verifyFiles(ctx, []File{f.File}); err != nil {
		if ae, ok := apperr.As(err); ok && (ae.Code == "file_missing" || ae.Code == "file_changed") {
			return fail(ae.Code, ae.Message)
		}
		return fail("file_missing", fmt.Sprintf("文件「%s」读不出来", f.Name))
	}
	last := ""
	for attempt := 1; attempt <= maxUploadAttempts; attempt++ {
		if ctx.Err() != nil {
			return false
		}
		tok, err := s.Sender.GetFileToken(ctx, sub.AccountID, f.FileType, f.Secure)
		if err != nil {
			last = "要上传凭证失败：" + err.Error()
			continue
		}
		fh, err := root.Open(f.Path)
		if err != nil {
			return fail("file_missing", fmt.Sprintf("文件「%s」不在了", f.Name))
		}
		// 边传边算 SHA-256 和 MD5：传出去的字节要和批准的一样（r10 L2）；资源包还要和回执里的 md5 一样（见 checkReceipt）。
		sum256, sumMD5 := sha256.New(), md5.New()
		s.setSent(sub.ID, 0)
		res, err := s.Sender.UploadFile(ctx, sub.AccountID, tok, netease.UploadFile{Name: f.Name, ContentType: f.ContentType,
			Body: io.TeeReader(fh, io.MultiWriter(sum256, sumMD5)), Size: f.Size, Progress: func(n int64) { s.setSent(sub.ID, n) }})
		fh.Close()
		if err != nil {
			last = err.Error()
			continue
		}
		switch res.Outcome {
		case netease.WriteOK:
			rec, ok := netease.ReceiptOf(res.JSON, f.FileType, res.Signature)
			if !ok {
				last = "回执认不出"
				continue
			}
			if hex.EncodeToString(sum256.Sum(nil)) != f.SHA256 {
				return fail("file_changed", fmt.Sprintf("文件「%s」传的时候和入库时不一样了（回执没存）", f.Name))
			}
			s.logReceipt(sub.ID, f, rec, res.JSON, hex.EncodeToString(sumMD5.Sum(nil)))
			if retry, fatal := checkReceipt(f, rec, res.JSON, hex.EncodeToString(sumMD5.Sum(nil))); fatal != "" {
				return fail("upload_failed", fatal)
			} else if retry != "" {
				last = retry
				continue
			}
			if err := s.saveReceipt(ctx, sub.ID, f, rec); err != nil {
				return fail("upload_failed", "回执没存上："+err.Error())
			}
			return true
		case netease.WriteRejected, netease.WriteNotSent:
			text := res.Reason
			if res.Status != "" {
				text += "（" + res.Status + "）"
			}
			return fail("upload_rejected", fmt.Sprintf("文件「%s」被文件服务器拒绝：%s", f.Name, text))
		default:
			last = res.Reason
		}
	}
	return fail("upload_failed", fmt.Sprintf("文件「%s」传了 %d 次都没成：%s", f.Name, maxUploadAttempts, last))
}

// checkReceipt 核一个文件的回执（文件服务器回了 200、status 不是别的、带着签名之后）：retry 不为空时这一次不算传成、换凭证重传；
// fatal 不为空时不重传、这次发送失败（回执都不存）。
//   - 资源包（zip_package）：回执里的 md5 和传出去的字节的 md5 一样（回执里没有 md5 时不比）。真机上资源包的回执 md5 对得上。
//   - 别的（宣传图、视频封面、详情插图、授权证明、视频）：不拿 md5 判成败——公开主机的凭证带 rmMeta、图片回执多 picSize，文件
//     服务器会重新处理图片，回执的 md5 不是传出去的那些字节的（真机 2026-12-09，测试提交的第一张宣传图）；fsize 也可能和传出去
//     的大小不一样，不算失败。只看回执里的地址非空、https:// 开头，fsize 是正数（不满足的换凭证重传）。
//   - 详情插图、授权证明的地址还要过主机白名单（detailImageURLOK）：详情插图的地址要嵌进详情的 HTML（r10 L4），授权证明交给网易
//     的就是这个地址（r12 R3；真机在 x19.fp.ps.netease.com），不过不重传、失败。别的文件交给网易的是回执本身、地址只是平台记
//     下来用的，主机不在白名单里不算失败，logReceipt 里记下主机。
//   - 资源包的回执里必须有 md5（r12 R4：没有就核不了，换凭证重传）。
//   - 图片（宣传图、视频封面、详情插图、授权证明）回执里的 picSize（宽、高）要和入库时的宽高一样（r12 R1：图片被重新编码，但尺寸
//     不该变）；不一样换凭证重传。回执里没有 picSize 的不比（logReceipt 记 has_pic_size）。真机核实过（2026-12-10 测试提交的 9 份
//     图片回执）：picSize 都是 [宽, 高] 两个整数、和入库时的宽高逐一相同（992×558、1000×1000、900×580、1000×1869，含非正方形）；
//     视频、资源包的回执没有 picSize。宽高对调了也算对（r14：带 EXIF 转向的 JPEG 网易会不会转正没验过），logReceipt 记一行
//     pic_size_swapped，不重传。
//   - 视频（r12 R2，不用改）：真机回执有 https 地址、正数 fsize、没有 picSize，fsize 等于传出去的大小（2026-12-10 测试提交）。
func checkReceipt(f sendFile, rec netease.Receipt, body, sentMD5 string) (retry, fatal string) {
	if f.FileType == "zip_package" {
		got := receiptMD5(body)
		switch {
		case got == "":
			return "资源包的回执里没有 md5", ""
		case !strings.EqualFold(got, sentMD5):
			return "回执里的 md5 和传出去的对不上", ""
		}
		return "", ""
	}
	switch {
	case rec.URL == "":
		return "回执里没有地址", ""
	case !strings.HasPrefix(rec.URL, "https://"):
		return "回执里的地址不是 https", ""
	case rec.FSize <= 0:
		return "回执里的 fsize 不是正数", ""
	case (f.Role == RoleDetailImage || f.Role == RoleProof) && !detailImageURLOK(rec.URL):
		return "", fmt.Sprintf("%s「%s」的回执里的地址不在白名单里（回执没存）", RoleLabel(f.Role), f.Name)
	}
	if w, h, ok := picSize(body); ok && f.FileType == "image" {
		var m imageMeta
		if json.Unmarshal(f.Meta, &m) == nil && m.Width > 0 && m.Height > 0 && (w != m.Width || h != m.Height) && !(w == m.Height && h == m.Width) {
			return fmt.Sprintf("回执里的图片尺寸 %d×%d 和传出去的 %d×%d 不一样", w, h, m.Width, m.Height), ""
		}
	}
	return "", ""
}

// picSize 是图片回执里的 picSize（[宽, 高]）；没有、认不出时 ok 为假。
func picSize(body string) (int, int, bool) {
	var d struct {
		PicSize []json.Number `json:"picSize"`
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&d) != nil || len(d.PicSize) != 2 {
		return 0, 0, false
	}
	w, err1 := d.PicSize[0].Int64()
	h, err2 := d.PicSize[1].Int64()
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return int(w), int(h), true
}

// receiptHost 是回执地址的主机名（小写；解不开时空串）。
func receiptHost(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return strings.ToLower(p.Hostname())
}

// logReceipt 每个文件传完（文件服务器回了 200、回执认得出）记一行：传出去的大小、回执的 fsize、md5 一不一样、有没有 picSize、
// 地址的主机和它在不在白名单里（host_known），以后好判断哪些类型是原样存的、地址在哪。不记 md5 原值、地址的路径、签名。
func (s *Store) logReceipt(id int64, f sendFile, rec netease.Receipt, body, sentMD5 string) {
	var d struct {
		PicSize json.RawMessage `json:"picSize"`
	}
	_ = json.Unmarshal([]byte(body), &d)
	got := receiptMD5(body)
	s.logger().Info("文件传到网易了", "submission", id, "file", f.ID, "role", f.Role, "file_type", f.FileType, "size", f.Size,
		"fsize", rec.FSize, "has_md5", got != "", "md5_match", got != "" && strings.EqualFold(got, sentMD5),
		"has_pic_size", len(d.PicSize) > 0 && string(d.PicSize) != "null", "host", receiptHost(rec.URL), "host_known", detailImageURLOK(rec.URL),
		"pic_size_swapped", picSwapped(f, body))
}

// saveReceipt 记下一个文件的回执（body 原文）和审计（不记回执原文、签名）。发送已经被取消了也照样记（文件确实传上去了，下次
// 不用重传）。
func (s *Store) saveReceipt(ctx context.Context, id int64, f sendFile, rec netease.Receipt) error {
	wctx := context.WithoutCancel(ctx)
	return db.Tx(wctx, s.DB, func(tx *sql.Tx) error {
		now := s.now()
		var fsize any
		if rec.FSize > 0 {
			fsize = rec.FSize
		}
		if _, err := tx.ExecContext(wctx, `INSERT INTO submission_receipts (file_id, submission_id, sha256, file_type, secure, body, sign, url, fsize,
			uploaded_at) VALUES (?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?)
			ON CONFLICT (file_id) DO UPDATE SET sha256 = excluded.sha256, file_type = excluded.file_type, secure = excluded.secure,
				body = excluded.body, sign = excluded.sign, url = excluded.url, fsize = excluded.fsize, uploaded_at = excluded.uploaded_at`,
			f.ID, id, f.SHA256, f.FileType, f.Secure, rec.Body, rec.Sign, rec.URL, fsize, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(wctx, `UPDATE submission_sends SET updated_at = ? WHERE submission_id = ?`, now, id); err != nil {
			return err
		}
		return s.audit(wctx, tx, ActionSendFileUploaded, id, map[string]any{"file_id": f.ID, "role": f.Role, "slot": f.Slot,
			"size": f.Size, "file_type": f.FileType, "secure": f.Secure})
	})
}

// commitSend 写作品：更新先读最新详情（整份往返的底）、新建先记下作品列表里已有的同名作品；拼正文；阶段记成 writing（之后
// 进程退出就是结果不明）；发一次；按结果收尾。准备步骤（读详情、读列表、拼正文）失败时收成 failed（没写）；服务退出时阶段
// 留在 committing，下次接着做。
func (s *Store) commitSend(ctx context.Context, sub *Submission, r *sendRow) {
	fail := func(code, reason string) {
		if ctx.Err() != nil {
			return
		}
		s.logSend("往网易写作品之前的准备失败", sub.ID, "code", code, "reason", reason)
		_ = s.settle(ctx, sub.ID, PhaseCommitting, StateFailed, ResultFailed, code, reason, nil, nil)
	}
	files, err := filesOf(ctx, s.DB, sub.ID)
	if err != nil {
		return
	}
	receipts, err := loadReceipts(ctx, s.DB, sub.ID)
	if err != nil {
		return
	}
	need := sendFiles(sub, files[sub.ID])
	if !receiptsOK(need, receipts[sub.ID]) {
		fail("receipts_missing", "有文件还没传到网易（文件换过？）：再发一次会补传")
		return
	}
	// 回执太旧（比如服务停了很久之后接着写）：不写，回执作废（r12）。
	if err := s.receiptsFresh(ctx, sub, PhaseCommitting); err != nil {
		return
	}
	// 设成副包：拼 dlc_info 之前读主包的最新详情（副包名单）——这一次必须读到、形状认得出，读不到不写（副包名单的语义没核实，
	// 空的名单可能冲掉主包现有的副包关系）。
	var master *dlcMasterInfo
	if needsMaster(sub, s.snapshotForm(ctx, sub.ID)) {
		m, err := s.readMaster(ctx, sub)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			var me *masterError
			if errors.As(err, &me) {
				fail(me.code, me.reason)
			} else {
				fail("master_read_failed", "读主包的现状失败（没写作品，可以原样再发）："+err.Error())
			}
			return
		}
		master = m
	}
	in, err := s.bodyInput(ctx, sub, need, receipts[sub.ID], false, r.checkApply)
	if err != nil {
		return
	}
	in.master = master
	var itemsBefore, namesBefore any
	locked := r.uncertainAt.Valid
	switch sub.Kind {
	case KindUpdate:
		if s.Bases == nil {
			fail("base_read_failed", "服务没有接上网易")
			return
		}
		raw, err := s.Bases.ReadItemDetail(ctx, sub.AccountID, sub.Platform, sub.ItemID)
		if err != nil {
			fail("base_read_failed", "读网易上的最新详情失败（没写作品）："+err.Error())
			return
		}
		// 开关关着时，网易上此刻是副包 / 主包的不写（r11 P4；发送前检查按审批时的快照挡过一次，这里按最新详情再挡）。
		if t := detailDLCType(raw); !dlcWriteVerified && (t == DLCSlave || t == DLCMaster) {
			fail("dlc_roundtrip_unverified", dlcRoundtripText+"（没写作品）")
			return
		}
		in.base = raw
	case KindNew:
		// 作品编号已经落库：网易上已经建成了，不再新建（r10 H1）。
		if r.itemID.Valid {
			s.stopBeforeWrite(ctx, sub, "item_created", "网易上已经建成了这件作品（编号已落库）：没有再新建，核对后算成功", nil)
			return
		}
		list, err := s.Sender.ListItems(ctx, sub.AccountID, sub.Platform)
		if err != nil {
			fail("list_failed", "读作品列表失败（没写作品）："+err.Error())
			return
		}
		works := list.Items
		// 列表不完整（r10 复查 N1）：不记基线、不写。之前有过结果不明的回到结果不明；第一次写的失败、可再发。
		if !list.Complete {
			if locked {
				s.stopBeforeWrite(ctx, sub, "list_incomplete", listProblem(list)+"：没有再写，先核对", nil)
			} else {
				fail("list_incomplete", listProblem(list)+"：没记写之前的作品列表、没写作品，再发一次")
			}
			return
		}
		name := strings.TrimSpace(sub.Form.str(FieldItemName))
		if locked {
			// 之前有一次写结果不明：基线不动；列表里有不在基线里的作品（同名的、不同名的都算），平台认不出不是它的就不写，交给人看。
			if !r.itemsBefore.Valid {
				s.stopBeforeWrite(ctx, sub, "baseline_missing", "没有记下第一次写之前的作品列表：没有再写，核对后算成功", nil)
				return
			}
			var before []string
			_ = json.Unmarshal([]byte(r.itemsBefore.String), &before)
			if found := newWorks(works, before, r.firstWriteAt.Int64, name); len(found) > 0 {
				known, err := knownItems(ctx, s.DB, sub.ID)
				if err != nil {
					return
				}
				marks, err := marksOf(ctx, s.DB, sub.ID)
				if err != nil {
					return
				}
				cache, budget := parseCache(r.matchCache), maxDetailReads
				s.recognize(ctx, sub.AccountID, sub.Platform, found, marks, cache, known, &budget, nil)
				s.saveCache(ctx, sub.ID, cache)
				if n := len(blockingItems(found)); n > 0 {
					s.stopBeforeWrite(ctx, sub, "new_items_found", fmt.Sprintf("作品列表里有第一次写之后新出现、认不出不是它的作品（%d 件）：没有再写，先看核对结果", n), found)
					return
				}
			}
		} else {
			all, same := workIDs(works, name)
			text, _ := json.Marshal(all)
			itemsBefore = string(text)
			text, _ = json.Marshal(same)
			namesBefore = string(text)
		}
		// 同一个资源包已经由同账号另一份提交建成了作品（r13 N1，只查库）：比资源包回执的 md5；人放行过的（same_package_ok）照写。
		if !r.samePackageOK {
			if other, item, err := samePackageCreated(ctx, s.DB, sub, true); err != nil {
				fail("list_failed", "核对资源包有没有建成过作品出错（没写作品）："+err.Error())
				return
			} else if other != 0 {
				fail("package_already_created", samePackageText(other, item)+"（没写作品）")
				return
			}
		}
		// 账号名下别的提交没了结的新建（r10 复查 N4）：拿它们的基线再查一遍。认出了那次建成的作品：这一份进入结果不明（r11 P2）；
		// 认不出：照旧不写（失败或回到结果不明），记下是哪一条。
		hit, err := s.accountRecheck(ctx, sub, works)
		if err != nil {
			fail("list_failed", "核对账号名下没了结的新建出错（没写作品）："+err.Error())
			return
		}
		if hit != nil {
			switch {
			case hit.code == "uncertain_create_found":
				s.stopFoundCreate(ctx, sub, hit, locked)
			case locked:
				s.markCreate(ctx, sub.ID, hit.create.id)
				s.stopBeforeWrite(ctx, sub, hit.code, hit.reason, nil)
			default:
				s.markCreate(ctx, sub.ID, hit.create.id)
				fail(hit.code, hit.reason)
			}
			return
		}
	}
	out, err := s.buildBody(in)
	if err != nil {
		fail("body_failed", "拼不出写作品的正文："+err.Error())
		return
	}
	var sentKeys, baseDetail any
	if out.SentKeys != nil {
		text, _ := json.Marshal(out.SentKeys)
		sentKeys = string(text)
	}
	if in.base != nil {
		baseDetail = string(in.base)
	}
	wctx := context.WithoutCancel(ctx)
	marked := false
	err = db.Tx(wctx, s.DB, func(tx *sql.Tx) error {
		now := s.now()
		// 基线（items_before、names_before、first_write_at）只在没有锁定时记（锁定的是之前有一次写结果不明，见 send_guard.go）。
		res, err := tx.ExecContext(wctx, `UPDATE submission_sends SET phase = 'writing', writes = writes + 1, request = ?, sent_keys = ?,
			base_version = NULLIF(?, ''), base_detail = COALESCE(?, base_detail), last_write_at = ?, clean_checks = NULL,
			items_before = CASE WHEN uncertain_at IS NULL AND ? IS NOT NULL THEN ? ELSE items_before END,
			names_before = CASE WHEN uncertain_at IS NULL AND ? IS NOT NULL THEN ? ELSE names_before END,
			first_write_at = CASE WHEN uncertain_at IS NULL AND ? IS NOT NULL THEN ? ELSE first_write_at END, updated_at = ?
			WHERE submission_id = ? AND phase = 'committing' AND (SELECT state FROM submissions WHERE id = ?) = 'sending'`,
			string(out.Body), sentKeys, out.BaseVersion, baseDetail, now, itemsBefore, itemsBefore, namesBefore, namesBefore,
			itemsBefore, now, now, sub.ID, sub.ID)
		if err != nil {
			return err
		}
		marked = rowsOne(res)
		return nil
	})
	if err != nil || !marked {
		return
	}
	itemID := ""
	if sub.Kind == KindUpdate {
		itemID = sub.ItemID
	}
	wait := writeTimeout
	if s.WriteTimeout > 0 {
		wait = s.WriteTimeout
	}
	cctx, cancel := context.WithTimeout(wctx, wait)
	res, err := s.Sender.WriteItem(cctx, sub.AccountID, itemID, out.Body)
	cancel()
	if err != nil {
		_ = s.settle(wctx, sub.ID, PhaseWriting, StateFailed, ResultNotSent, "netease_unavailable", "没发出去："+err.Error(), nil, nil)
		return
	}
	switch res.Outcome {
	case netease.WriteOK:
		s.writeOK(wctx, sub, res)
	case netease.WriteRejected:
		_ = s.settle(wctx, sub.ID, PhaseWriting, StateFailed, ResultRejected, "netease_rejected", "网易拒绝了（作品没被改动）", res, nil)
	case netease.WriteNotLoggedIn:
		_ = s.settle(wctx, sub.ID, PhaseWriting, StateFailed, ResultNoLogin, "netease_no_login",
			"网易说没登录（没处理）：重新登录网易账号之后再发一次", res, nil)
	case netease.WriteNotSent:
		_ = s.settle(wctx, sub.ID, PhaseWriting, StateFailed, ResultNotSent, "netease_unavailable", res.Reason, res, nil)
	default:
		s.logSend("往网易写作品的结果不明", sub.ID, "reason", res.Reason)
		_ = s.settle(wctx, sub.ID, PhaseWriting, StateUnknown, ResultUnknown, "write_unknown",
			"不知道网易生效没有（"+res.Reason+"）：没有自动重发，先核对", res, nil)
	}
}

func rowsOne(res sql.Result) bool {
	n, err := res.RowsAffected()
	return err == nil && n == 1
}

// writeOK 收尾网易回 ok 的写（r10 M1）：回复里有 19 位的作品编号就先落库、按建成 / 改好处理（不管有没有 need_check_apply）；
// 要排队确认、又没带编号的进 confirm_queue（当结果不明：核对、定结论或取消）；新建回了 ok 却没有编号的按结果不明；更新直接
// 收成 sent。
func (s *Store) writeOK(ctx context.Context, sub *Submission, res *netease.WriteResult) {
	var d struct {
		ItemID         json.RawMessage `json:"item_id"`
		NeedCheckApply json.RawMessage `json:"need_check_apply"`
		QueueLength    json.RawMessage `json:"queue_length"`
	}
	_ = json.Unmarshal(res.Data, &d)
	id := replyItemID(d.ItemID)
	need, _ := looseBool(d.NeedCheckApply)
	detail := map[string]any{"result": ResultOK}
	if need {
		detail["need_check_apply"] = true
	}
	if id == "" && need {
		var queue *int64
		if n, ok := looseInt(d.QueueLength); ok {
			queue = &n
		}
		_ = s.settle(ctx, sub.ID, PhaseWriting, StateConfirmQueue, ResultQueued, "need_check_apply",
			"网易要求确认排队、回复里没有作品编号：不知道生效没有，先核对", res, queue)
		return
	}
	if sub.Kind == KindNew {
		if id == "" {
			_ = s.settle(ctx, sub.ID, PhaseWriting, StateUnknown, ResultUnknown, "no_item_id",
				"网易回了 ok，但回复里没有作品编号：先核对", res, nil)
			return
		}
		if err := s.saveItemID(ctx, sub.ID, id); err != nil {
			s.logSend("新作品的编号没存上", sub.ID, "error", err.Error())
		}
	} else {
		id = ""
	}
	if err := s.finishSent(ctx, sub, 0, id, ActionSent, detail); err != nil {
		s.logSend("发往网易成功之后收尾出错", sub.ID, "error", err.Error())
	}
}

// stopBeforeWrite：准备写的时候发现不能写（作品编号已落库、列表里有写之后新出现的作品、没有基线）——没发写请求，阶段
// committing → 结果不明（之前那次写本来就结果不明）。found 不为空时记成一次核对的结果，人直接看得到。
func (s *Store) stopBeforeWrite(ctx context.Context, sub *Submission, code, reason string, found []CheckItem) {
	wctx := context.WithoutCancel(ctx)
	if len(found) > 0 {
		now := s.now()
		chk := SendCheck{Kind: sub.Kind, CheckedAt: now, Outcome: CheckFound, Found: found, Diffs: []CheckDiff{}, CanMarkSent: true}
		text, _ := json.Marshal(chk)
		_, _ = s.DB.ExecContext(wctx, `UPDATE submission_sends SET check_result = ?, checked_at = ?, clean_checks = '[]' WHERE submission_id = ?
			AND phase = 'committing'`, string(text), now, sub.ID)
	}
	s.logSend("没有写作品", sub.ID, "code", code)
	_ = s.settle(wctx, sub.ID, PhaseCommitting, StateUnknown, ResultUnknown, code, reason, nil, nil)
}

// receiptMD5 是回执正文里的 md5（没有时空串）。
func receiptMD5(body string) string {
	var d struct {
		MD5 string `json:"md5"`
	}
	_ = json.Unmarshal([]byte(body), &d)
	return strings.TrimSpace(d.MD5)
}

// picSwapped：图片回执的 picSize 是入库时宽高对调的（不是正方形）——算对（r14），日志里记下。
func picSwapped(f sendFile, body string) bool {
	w, h, ok := picSize(body)
	var m imageMeta
	return ok && f.FileType == "image" && json.Unmarshal(f.Meta, &m) == nil && m.Width != m.Height && w == m.Height && h == m.Width
}
