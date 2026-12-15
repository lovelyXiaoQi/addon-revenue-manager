package promotions

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/guard"
	"arris/internal/netease"
	"arris/internal/secret"
)

// Gateway 只有两处外部写入口。before 在账号队列和限速等待结束后、真正写出之前执行。
type Gateway interface {
	ReadPromotions(context.Context, int64) (*Snapshot, error)
	ReadPromotionRecords(context.Context, int64) ([]netease.PromotionApplication, error)
	ReadPromotionGate(context.Context, int64, bool) (netease.PromotionGate, error)
	UploadPromotion(context.Context, int64, netease.UploadFile, func() error) (string, error)
	ApplyPromotion(context.Context, int64, netease.PromotionApply, func() error) (netease.PromotionReply, error)
}

type Operator struct {
	UserID     int64
	Authorize  func(context.Context, db.Querier) error
	Remote     Gateway
	CheckGrant GrantCheck
	job        *dispatch
}

// Sender 共用人工和每周授权的单件发送流程。重启时旧核对票据失效，已入库的操作由 Recover 分类处理。
type Sender struct {
	store  *Store
	box    *secret.Box
	log    *slog.Logger
	guard  guard.Guard
	mu     sync.Mutex
	wg     sync.WaitGroup
	life   context.Context
	cancel context.CancelFunc
}

func NewSender(store *Store, log *slog.Logger) *Sender {
	ctx, cancel := context.WithCancel(context.Background())
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Sender{store: store, box: secret.Ephemeral(), log: log, life: ctx, cancel: cancel}
}

// Wait 等已经派发出去的后台任务（单件申请、回读、排期时段）都结束。测试在断言进度之前用它，不靠轮询和真实时间；
// 调用时不能同时有人派发新任务（WaitGroup 的规矩）。
func (s *Sender) Wait() { s.wg.Wait() }

func (s *Sender) Close() {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
}

const (
	reviewTTL     = 10 * time.Minute
	ticketPurpose = "promotion-single-application"
	repeatWarning = "本账号在这个推广周期已有申请，继续申请可能降低成功率。"
)

type Target struct {
	ComponentID int64 `json:"component_id" minimum:"1"`
	Version     int64 `json:"version" minimum:"1"`
	Start       int64 `json:"start_time" minimum:"1"`
}

// Review 是一份限时核对单。图片不随核对单给出：image_sha256 是这一版成图的 SHA-256，浏览器按它取成图
// （GET …/applications/image，带 v 时长期缓存）。
type Review struct {
	Target
	AccountID   int64  `json:"account_id"`
	Label       string `json:"label"`
	ItemID      string `json:"item_id"`
	Name        string `json:"item_name"`
	Feature     string `json:"feature"`
	Activity    string `json:"activity"`
	Update      string `json:"update"`
	Extra       string `json:"extra"`
	ImageSHA256 string `json:"image_sha256" doc:"这一版成图的 SHA-256，取图时带上前 12 位（v）"`
	Used        int    `json:"used"`
	Cap         int    `json:"weekly_cap"`
	RecentTip   string `json:"recent_tip"`
	RepeatTip   string `json:"repeat_tip"`
	Expires     int64  `json:"expires_at"`
	Ticket      string `json:"ticket"`
	ScheduledAt int64  `json:"scheduled_at,omitempty" doc:"从排期立即申请时的原计划时刻"`
}

// reviewDigest 是核对指纹里核对单那一段的 JSON 形状：键和顺序同改用 image_sha256 之前的 Review（那时的 image_base64
// 在算指纹时恒为空）。指纹存在申请记录里，二次确认、发送前都拿它比对：形状一变，升级时正等二次确认的申请就会被当成「已变化」。
type reviewDigest struct {
	Target
	AccountID   int64  `json:"account_id"`
	Label       string `json:"label"`
	ItemID      string `json:"item_id"`
	Name        string `json:"item_name"`
	Feature     string `json:"feature"`
	Activity    string `json:"activity"`
	Update      string `json:"update"`
	Extra       string `json:"extra"`
	Image       string `json:"image_base64"`
	Used        int    `json:"used"`
	Cap         int    `json:"weekly_cap"`
	RecentTip   string `json:"recent_tip"`
	RepeatTip   string `json:"repeat_tip"`
	Expires     int64  `json:"expires_at"`
	Ticket      string `json:"ticket"`
	ScheduledAt int64  `json:"scheduled_at,omitempty"`
}

func fingerprintOf(r Review) reviewDigest {
	return reviewDigest{Target: r.Target, AccountID: r.AccountID, Label: r.Label, ItemID: r.ItemID, Name: r.Name, Feature: r.Feature,
		Activity: r.Activity, Update: r.Update, Extra: r.Extra, Used: r.Used, Cap: r.Cap, RecentTip: r.RecentTip, RepeatTip: r.RepeatTip,
		Expires: r.Expires, Ticket: r.Ticket, ScheduledAt: r.ScheduledAt}
}

type Approval struct {
	Ticket    string `json:"ticket" minLength:"1" maxLength:"4096"`
	Confirmed bool   `json:"confirmed"`
	Recent    bool   `json:"recent_acknowledged"`
	Repeat    bool   `json:"repeat_acknowledged"`
}

// Operation 是持久化进度的公开字段，不含原始身份、图片地址、签名、凭据、正文和原始回复。
type Operation struct {
	ID          string `json:"id"`
	AccountID   int64  `json:"account_id"`
	Automatic   bool   `json:"automatic"`
	ScheduledAt int64  `json:"scheduled_at,omitempty"`
	Target
	ItemID    string `json:"item_id"`
	Name      string `json:"item_name"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
	Attempt   int    `json:"attempt"`
	RemoteID  string `json:"application_id"`
	Conflict  bool   `json:"receipt_conflict"`
	ReleaseAt int64  `json:"release_at"`
	Expires   int64  `json:"expires_at"`
	Created   int64  `json:"created_at"`
	Updated   int64  `json:"updated_at"`
	Sent      int64  `json:"sent_at"`
}

type operation struct {
	Operation
	Developer, Fingerprint            string
	RuleVersion                       int64
	Recent, RepeatPending             bool
	matchedManually                   bool
	retryOf                           string
	ImageURL, RequestDigest, Baseline string
}

type ticket struct {
	Op     operation
	Actor  int64
	Repeat bool
	Slot   *SlotRef
}

type evidence struct {
	snapshot *Snapshot
	gate     netease.PromotionGate
}

type proposal struct {
	op     operation
	review Review
	image  ImageInfo
	plan   *Plan
}

func stopped(reason string) error {
	return apperr.New(http.StatusConflict, "promotion_not_ready", reason)
}

func expired() error {
	return apperr.New(http.StatusConflict, "promotion_review_changed", "申请资料、名额或授权已变化，请重新核对")
}

func (s *Sender) read(ctx context.Context, remote Gateway, account, start int64) (evidence, error) {
	snap, err := remote.ReadPromotions(ctx, account)
	if err != nil {
		return evidence{}, err
	}
	for _, w := range snap.Weeks {
		if w.Start != start {
			continue
		}
		if !w.Permit || w.Recent == nil || w.Remaining == nil {
			return evidence{}, stopped("目标展示周不允许申请或资格待核实")
		}
		gate, err := remote.ReadPromotionGate(ctx, account, *w.Recent)
		if err != nil {
			return evidence{}, err
		}
		if gate.Limited {
			return evidence{}, stopped("网易限制了该账号的手机版推广申请")
		}
		if *w.Recent && gate.Tip == "" {
			return evidence{}, stopped("未能核实网易近期申请提示")
		}
		return evidence{snap, gate}, nil
	}
	return evidence{}, stopped("网易未开放该展示周")
}

// assess 同时用于核对单、上传前及提交前。组装文案和排期用同一套规则，不信任客户端的图文和排名。
func (s *Sender) assess(ctx context.Context, q db.Querier, account int64, target Target, e evidence, own string, scheduled bool) (*proposal, error) {
	now := s.store.Now()
	if target.Start <= now.Unix() {
		return nil, stopped("展示周已经开始")
	}
	set, list, dev, err := plansIn(ctx, q, account, e.snapshot, now, own)
	if err != nil {
		return nil, err
	}
	var plan *Plan
	for i := range set.Plans {
		if set.Plans[i].Start == target.Start {
			plan = &set.Plans[i]
			break
		}
	}
	if plan == nil {
		return nil, stopped("目标展示周不存在")
	}
	if plan.Blocked != "" {
		return nil, stopped(plan.Blocked)
	}
	if plan.Capacity == nil || *plan.Capacity <= 0 {
		return nil, stopped("本周没有可用名额")
	}
	var row *PlanRow
	for i := range plan.Rows {
		if plan.Rows[i].ComponentID == target.ComponentID {
			row = &plan.Rows[i]
			break
		}
	}
	if row == nil || row.ComponentID <= 0 || row.Version != target.Version || row.Version <= 0 || len(row.ItemID) != 19 {
		return nil, expired()
	}
	if row.State != "selected" && !(scheduled && row.State == "reserve") {
		return nil, stopped("该组件已申请或不在本周拟申请名单内")
	}
	var m *Material
	for i := range list {
		if list[i].ComponentID == row.ComponentID {
			m = &list[i].Material
			break
		}
	}
	if m == nil || m.Image == nil || !m.ImageConfirmed || m.ItemID != row.ItemID {
		return nil, expired()
	}
	copy, missing := m.forWeek(bjtime.Of(time.Unix(target.Start, 0)))
	if len(missing) > 0 {
		return nil, expired()
	}
	review := Review{Target: target, AccountID: account, Label: dev.label, ItemID: row.ItemID, Name: row.Name,
		Feature: m.Feature, Activity: copy.Activity, Update: copy.Update, Extra: m.Extra, Used: plan.Used, Cap: set.Rule.WeeklyCap, RecentTip: e.gate.Tip}
	// 即使总数没变，已有申请换成另一笔也要重新核对。展示顺序和审核进度变化不改变已核对的申请内容。
	ids := []string{}
	for _, a := range e.snapshot.Applications {
		if a.Start == target.Start {
			ids = append(ids, a.ID)
		}
	}
	sort.Strings(ids)
	baseline, _ := json.Marshal(ids)
	raw, err := json.Marshal([]any{dev.key, fingerprintOf(review), set.Rule, m.Image.SHA256, plan.Recent, ids})
	if err != nil {
		return nil, err
	}
	op := operation{Operation: Operation{AccountID: account, Target: target, ItemID: row.ItemID, Name: row.Name}, Developer: dev.key,
		Fingerprint: digest(raw), RuleVersion: set.Rule.Version, Recent: plan.Recent, Baseline: string(baseline)}
	return &proposal{op: op, review: review, image: *m.Image, plan: plan}, nil
}

// uploadImage 是交给网易的成图字节。平台生成的成图原样上传；旧版本原样存下的上传文件先重新编码成 940×450
// （排队等图片处理的位子），原文件的元数据和附加在后面的字节都不会传出去。
func (s *Sender) uploadImage(ctx context.Context, info ImageInfo) ([]byte, error) {
	data, err := loadImage(ctx, s.store.DB, info)
	if err != nil {
		return nil, err
	}
	if info.Normalized {
		return data, nil
	}
	return s.store.normalize(ctx, info, data, func(int, int) (int, int) { return BannerWidth, BannerHeight }, true)
}

// Review 只读。第二次确认复用第一次请求的素材、回执和基准记录，不能替换图片或改投其他周。
func (s *Sender) Review(ctx context.Context, actor Operator, account int64, target Target, repeatID string, slot *SlotRef) (*Review, error) {
	if slot != nil && repeatID != "" {
		return nil, badInput("继续申请不能更换原时段")
	}
	var prev operation
	if repeatID != "" {
		var err error
		prev, err = operationIn(ctx, s.store.DB, account, repeatID)
		if err != nil {
			return nil, err
		}
		if prev.State != "confirm" || prev.Expires <= s.store.Now().Unix() {
			return nil, stopped("确认已失效，请核对或取消该笔申请")
		}
		target = prev.Target
	}
	e, err := s.read(ctx, actor.Remote, account, target.Start)
	if err != nil {
		return nil, err
	}
	var p *proposal
	err = db.ReadTx(ctx, s.store.DB, func(tx *sql.Tx) error {
		var err error
		p, err = s.assess(ctx, tx, account, target, e, repeatID, prev.Automatic || prev.ScheduledAt != 0 || slot != nil)
		if err != nil {
			return err
		}
		if slot != nil {
			return s.checkPendingSlot(ctx, tx, actor, *slot, p)
		}
		if prev.ScheduledAt != 0 {
			if err = s.checkLinkedSlot(ctx, tx, actor, prev); err != nil {
				return err
			}
			p.op.ScheduledAt = prev.ScheduledAt
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// 只核对库里成图的字节没坏（不解码、不随核对单给出），坏了现在就说，不等到上传。确认之后要上传的（不是二次确认：
	// 二次确认沿用第一次上传的图片地址），旧版本原样存下的成图还要看放不放得进现在的上限（legacyFits，每周授权预览的
	// checkLegacy 同一个检查）。
	data, err := loadImage(ctx, s.store.DB, p.image)
	if err != nil {
		return nil, err
	}
	if repeatID == "" && !p.image.Normalized {
		if err := legacyFits(data, p.image.Format); err != nil {
			return nil, err
		}
	}
	p.review.ImageSHA256 = p.image.SHA256
	if repeatID != "" {
		if prev.Fingerprint != p.op.Fingerprint || prev.Developer != p.op.Developer || !prev.RepeatPending {
			return nil, expired()
		}
		p.op.ID, p.op.Expires = prev.ID, prev.Expires
		p.review.RepeatTip = repeatWarning
	} else {
		var random [16]byte
		_, _ = rand.Read(random[:])
		p.op.ID = hex.EncodeToString(random[:])
		until := s.store.Now().Add(reviewTTL).Unix()
		if slot != nil {
			until = min(until, p.op.Expires)
		}
		p.op.Expires = until
	}
	p.review.Expires = p.op.Expires
	p.review.ScheduledAt = p.op.ScheduledAt
	b, err := json.Marshal(ticket{Op: p.op, Actor: actor.UserID, Repeat: repeatID != "", Slot: slot})
	if err != nil {
		return nil, err
	}
	p.review.Ticket, err = s.box.Encrypt(b, ticketPurpose)
	if err != nil {
		return nil, err
	}
	return &p.review, nil
}

func (s *Sender) approved(a Operator, account int64, in Approval) (ticket, error) {
	var t ticket
	if in.Ticket == "" || len(in.Ticket) > 4096 || !in.Confirmed {
		return t, badInput("请确认本次单件申请")
	}
	b, err := s.box.Decrypt(in.Ticket, ticketPurpose)
	if err != nil || json.Unmarshal(b, &t) != nil || t.Actor != a.UserID || t.Op.AccountID != account {
		return ticket{}, expired()
	}
	if in.Repeat != t.Repeat || in.Recent != t.Op.Recent {
		return ticket{}, badInput("请核对网易提示后再确认")
	}
	return t, nil
}
