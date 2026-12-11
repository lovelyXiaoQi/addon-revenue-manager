// Package submissions 是二期"平台内的提交与审批"（2.1）：提交单（submissions）、提交的文件（submission_files）、
// 分片上传（upload_sessions）、文件暂存、进门检查和审批；批准之后由有 works.operate 的人发往网易（2.4，send.go）。
//
// 两个词：审批是平台内管理员对成员提交的批准；审核是网易对作品的审核。这里只有审批。
//
// # 状态
//
//		draft ──提交审批──▶ pending ──批准──▶ approved ──发往网易（send.go）──▶ sending ──▶ sent / failed / unknown / confirm_queue
//		  ▲                   │  └──退回（要写意见）──▶ returned ──改后再提交审批──▶ pending
//		  └──────撤回─────────┘
//		draft / pending / returned / approved ──撤销──▶ cancelled
//
//	  - 只有 draft、returned 能改资料和文件，并且只有提交人（建草稿的人）能改；pending 之后冻结；
//	  - 提交审批的最低要求见 Blockers；提交审批时算 content_digest（资料加全部文件的 SHA-256），批准时再算一遍核对，并且
//	    把每个文件重读一遍核对 SHA-256：批的就是看的那一版；
//	  - 改资料、提交审批、撤回、批准、退回、撤销都要带上看到的 revision，对不上 409 revision_conflict；传文件、删文件也让
//	    revision 加 1；
//	  - 提交人批准自己的提交要有 uploads.review.own，没有的只在有审批权的有效账号只剩他一个时可以（SelfApprovalAllowed）；
//	    退回、撤销自己的可以；
//	  - 撤回（pending → draft）只有提交人能做；撤销：提交人能撤销自己的 draft / pending / returned（不用写原因），有审批权的
//	    人能撤销任何没结束的（以审批人的身份撤销都要写原因，撤销 approved 还要身份确认）；批准、退回、撤销时这份提交上进行中
//	    的上传会话一起作废；
//	  - 一个上架项同一时间只能有一份没结束的提交（库里的部分唯一索引）；
//	  - 按人、按并发的上限都在 limits.go（每人草稿、已退回、待审批的提交，进行中的会话，字节合计；进门检查、下载的并发；
//	    传一片的名额）。
//
// # 文件
//
// 见 upload.go（分片上传、结束、挪到正式位置）、inspect.go（进门检查）、files.go（目录、启动时收拾、定期清理）。
//
// # 资料和网易上的现状
//
// 资料的键和保存时的检查见 form.go，表单的选项见 options.go，提交审批的条件见 rules.go 的 Blockers，更新类提交在网易上的
// 现状（快照、预填、对照）见 base.go。
//
// # 往网易传（2.4）
//
// 状态机、接口、落库、写请求的规矩见 send.go；正文怎么拼见 send_body.go；后台见 send_run.go。已经做到的：
//
//   - 合并只取平台认识的键（sendFormKeys，白名单），不照搬资料里别的键（评审 P7）；定价、主类别更新里不合。
//   - 模组标签的 source 发之前按那时的默认标签表重算（评审 P6；网易现状里原有的标签照旧）。
//   - 免费：price_type "free"、price 0、price_rank −4（W1 真机核实）。
//   - 授权证明只在资料里 is_original 明确是 false 时传；新建作品没写是否原创的发送前挡（is_original）。
//   - 折扣：更新时资料的每一段补上 is_activity_discount: 0，最新详情里平台活动的段原样接在后面；资料里没有 discount 是"照
//     网易上的"。新建的正文不带折扣（参考实现也只有更新带），资料里有的给提示 new_discount_not_sent，建成后用更新加。
//   - 现状快照只用来预填、对照（预览里的 drifted）；写之前重新读最新的详情，在它上面合并。
//   - 同步生成电脑版：新开、改电脑版资料或图的这一版不发（sync_pc_unverified）；网易上已同步、这次没改电脑版的更新，
//     sync_item_info 原样带回（去掉值为 null 的键）。要真机核实的还是原来那些：新建时 sync_pc_flag + sync_item_info 一起带还是
//     先建后改、sync_item_info 里哪些键必填、资料的 pc_* 怎么对到 sync_item_info、电脑版图用回执还是地址、要不要 version、
//     电脑版那件何时生成。
//
// 新建的这几样写法真机核实过（2026-12-10 测试提交：建成后只读读回详情，写法和读回来的对得上）：
//
//   - 钻石定价：price_type "diamond"、price 该档的价格、price_rank 档位下标（300 ↔ 0）。
//   - 模组标签：tags [{name, source}]（读回来 source 都是 0）；最多 item_tag_limit 个（表单配置，读不到按 3）——发了 5 个网易
//     不报错、只留 3 个（留的不是前三个），所以提交审批和发送前都按上限挡（rules.go 的 tags、send.go 的发送前检查）。
//   - 视频：video_info_list [{cover: 封面回执, size: 视频回执的 fsize, url: 视频回执}]（读回来 url、cover 是地址字符串）。
//   - 授权证明：corp_proof_image 发回执里的地址字符串（发回执对象被拒「URL格式错误」；mcdev_income 发回执是错的）。
//   - 详情插图：先传到公开主机，<img src> 换成回执里的 url（MCDevManager 的做法；mcdev_income 另加 data-fp-body /
//     data-fp-sign，平台的过滤器不留）。
//
// 没有实证的写法（预览的 unverified 里同一份，被拒了照 errors 改）：
//
//   - 更新时换宣传图：那一项换成 {channel_id, channel_url: 回执, version: 配置里的版本}（新建的写法核实过，更新没试过）；
//     更新时换视频、授权证明、详情插图、改标签同理没试过。
//   - 上传凭证没说有效期（真机看着约 15 分钟）、回执有没有有效期不知道：凭证现要现传；回执先按不过期处理（重启、取消、
//     结果不明之后再发都沿用），写作品被网易明确拒绝时作废这份提交的回执，再发时重传——这条路真机走通了（2026-12-10：
//     被拒后重传了全部文件，新回执的地址和上一轮不同，图片回执的 md5 和上一轮相同），回执放多久还认没试过。
//   - 公开主机的图片会被文件服务器重新处理（回执的 fsize 变大、md5 不是传出去那些字节的，同一张图两次处理结果相同）：回执的
//     md5 只对资源包校验（send_run.go 的 checkReceipt），认作品也不用图片的 md5（send_recheck.go）。
//
// # 审计
//
// 都在改动的同一个事务里写（AuditFunc，由 HTTP 层的 AuditHook 提供），对象是提交编号：
// uploads.submission_created、uploads.form_updated、uploads.submitted、uploads.withdrawn、uploads.approved、
// uploads.returned、uploads.cancelled、uploads.file_added（替换时详情带 replaced）、uploads.file_deleted、
// uploads.files_purged（提交人撤销自己的提交时当场清文件）；系统做的：uploads.files_purged（审批人撤销的满 14 天清文件）、
// uploads.file_missing（启动时发现文件不在了）、uploads.form_prefilled（更新类的提交按网易现状预填资料）。不记文件内容。
package submissions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"

	"arris/internal/catalog"
	"arris/internal/db"
)

// AuditFunc 记一行审计日志（同 catalog.AuditFunc）。由人发起的修改在自己的事务里、写成功之后调用它，q 就是这个事务；
// 系统做的（定期清理、启动时收拾）ctx 里没有当前用户，按系统操作记。
type AuditFunc func(ctx context.Context, q db.Querier, action, target string, detail any) error

// NotifyFunc 记下一件要通知的事（internal/notify 的 Service.SubmissionEvent），在改状态的同一个事务 q 里。
type NotifyFunc func(ctx context.Context, q db.Querier, e Event) error

// Store 是提交单和文件暂存。用 New 创建，导出的字段在第一次使用之前设好。可以被多个 goroutine 同时使用。
type Store struct {
	DB *sql.DB
	// Dir 是文件暂存的目录：数据目录下的 uploads（正式文件 <提交编号>/<文件编号>，进行中的 tmp/<会话编号的摘要>）。
	// 第一次用到时建（权限 0700，同数据目录里别的东西）。
	Dir    string
	Now    func() time.Time
	Audit  AuditFunc
	Notify NotifyFunc
	// Slots 是宣传图的图位（网易的作品表单配置，internal/formconfig）；nil 时当作"还没读到"（不按图位查，也不查必填图位）。
	Slots SlotSource
	// Forms 是资料表单的选项（同一份配置，internal/formconfig）；nil 时当作"还没读到"（不查资料的值）。
	Forms OptionSource
	// Bases 读网易上作品的现状（accounts.Manager.ReadItemDetail），给更新类的提交存快照；nil 时快照一直是"要读"（见 base.go）。
	Bases BaseSource
	// Log 写后台读现状失败的 WARN（见 base.go 的 logReadFailure）；nil 时用 slog.Default()。
	Log *slog.Logger
	// Gate 是分片的并发上限（同一个用户一片、全站两片），接口层传一片之前先拿到它的许可。
	Gate *Gate
	// Downloads 是取大文件的并发上限（每人 MaxDownloadsPerUser 个），接口层取资源包、视频（BigDownload）之前先拿到它的许可。
	Downloads *Gate
	// Sender 往网易写（accounts.Manager）：发往网易要它（send.go）；nil 时发送前检查挡住（sender_unavailable）。
	Sender Sender
	// WriteTimeout 是写作品的请求最多等多久；0 = writeTimeout（2 分钟）。测试里改短。
	WriteTimeout time.Duration
	// Catalog 给新建成功的作品挂上组件 / 上架项（catalog.EnsureListing）；nil 时按 DB 现建一个（不记审计）。
	Catalog *catalog.Store

	rootMu sync.Mutex
	root   *os.Root
	locks  keyLocks
	// inspectSem 是进门检查的名额（MaxConcurrentInspections 个，见 inspectTurn）。
	inspectOnce sync.Once
	inspectSem  chan struct{}
	// hook 只给本包的测试用：在结束上传的几个关键点上调用（模拟进程在那里崩掉：hook 里 panic）。
	hook func(stage string)
	// baseReadTimeout 只给本包的测试用：后台读一件现状最多等多久（0 = BaseReadTimeout）。
	baseReadTimeout time.Duration
	// baseMu 管下面两样（只在内存里，重启后清零）：budget 是各网易账号最近 BaseBudgetWindow 里读现状的时刻（Unix 秒）；
	// refreshed 是各人最近一次要求重读的时刻。
	baseMu    sync.Mutex
	budget    map[int64][]int64
	refreshed map[int64]int64
	readFails map[int64]int // 各提交连续读现状失败的次数（日志里的"第几次"；读成功清零）
	// kick 叫醒读现状的后台（cmd/arris 的 baseLoop）：建了更新类的草稿、要求重读时。
	kickOnce sync.Once
	kick     chan struct{}
	// sendRun 是进程里正在跑的发送任务（send_run.go）。
	sendRun sendRunner
}

// New 返回一个 Store：dir 是暂存目录（数据目录下的 uploads）。
func New(conn *sql.DB, dir string) *Store {
	return &Store{DB: conn, Dir: dir, Now: time.Now, Gate: NewChunkGate(), Downloads: NewDownloadGate(MaxDownloadsPerUser)}
}

func (s *Store) now() int64 {
	if s.Now == nil {
		return time.Now().Unix()
	}
	return s.Now().Unix()
}

func (s *Store) audit(ctx context.Context, q db.Querier, action string, submissionID int64, detail any) error {
	if s.Audit == nil {
		return nil
	}
	return s.Audit(ctx, q, action, strconv.FormatInt(submissionID, 10), detail)
}

func (s *Store) notify(ctx context.Context, q db.Querier, e Event) error {
	if s.Notify == nil {
		return nil
	}
	return s.Notify(ctx, q, e)
}

func (s *Store) at(stage string) {
	if s.hook != nil {
		s.hook(stage)
	}
}

// tmpDir 是进行中的上传放的子目录。
const tmpDir = "tmp"

// files 返回暂存目录（os.Root：一切读写都在它里面，路径逃不出去）；第一次用到时建目录。
func (s *Store) files() (*os.Root, error) {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	if s.root != nil {
		return s.root, nil
	}
	if s.Dir == "" {
		return nil, errors.New("submissions: 没有设置暂存目录（Store.Dir）")
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("建暂存目录 %s：%w", s.Dir, err)
	}
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return nil, fmt.Errorf("打开暂存目录 %s：%w", s.Dir, err)
	}
	if err := root.MkdirAll(tmpDir, 0o700); err != nil {
		root.Close()
		return nil, fmt.Errorf("建暂存目录 %s/%s：%w", s.Dir, tmpDir, err)
	}
	s.root = root
	return root, nil
}

// Close 关掉暂存目录（服务退出时）。之后再用会重新打开。
func (s *Store) Close() error {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	if s.root == nil {
		return nil
	}
	err := s.root.Close()
	s.root = nil
	return err
}

// finalPath 是正式文件相对暂存目录的路径：<提交编号>/<文件编号>。
func finalPath(submissionID, fileID int64) string {
	return strconv.FormatInt(submissionID, 10) + "/" + strconv.FormatInt(fileID, 10)
}

func tmpPath(sessionID string) string { return tmpDir + "/" + sessionID }

// keyLocks 是按键的互斥锁（同一个上传会话的分片、结束、放弃、清理一次只做一件）。只在本进程内：服务是单进程的。
type keyLocks struct {
	mu sync.Mutex
	m  map[string]*keyLock
}

type keyLock struct {
	mu   sync.Mutex
	refs int
}

func (l *keyLocks) lock(key string) func() {
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]*keyLock{}
	}
	k := l.m[key]
	if k == nil {
		k = &keyLock{}
		l.m[key] = k
	}
	k.refs++
	l.mu.Unlock()
	k.mu.Lock()
	return func() {
		k.mu.Unlock()
		l.mu.Lock()
		k.refs--
		if k.refs == 0 {
			delete(l.m, key)
		}
		l.mu.Unlock()
	}
}

// ───────────────────────── 读 ─────────────────────────

const submissionColumns = `s.id, s.kind, s.account_id, COALESCE(a.label, ''), s.platform, s.listing_id, l.component_id,
	COALESCE(c.name, ''), COALESCE(l.item_id, ''), s.title, s.form, s.form_schema, s.initial_form_digest, s.state, s.revision,
	COALESCE(s.content_digest, ''), s.created_by, COALESCE(cu.display_name, ''), s.submitted_at, s.reviewed_by,
	COALESCE(ru.display_name, ''), s.reviewed_at, COALESCE(s.review_note, ''), COALESCE(s.review_decision, ''), s.created_at,
	s.updated_at, s.ended_at, s.files_purged_at`

const submissionFrom = ` FROM submissions s
	LEFT JOIN netease_accounts a ON a.id = s.account_id
	LEFT JOIN listings l ON l.id = s.listing_id
	LEFT JOIN components c ON c.id = l.component_id
	LEFT JOIN users cu ON cu.id = s.created_by
	LEFT JOIN users ru ON ru.id = s.reviewed_by`

func scanSubmission(row interface{ Scan(...any) error }) (*Submission, error) {
	var s Submission
	var listing, component, createdBy, submittedAt, reviewedBy, reviewedAt, endedAt, purgedAt sql.NullInt64
	if err := row.Scan(&s.ID, &s.Kind, &s.AccountID, &s.AccountLabel, &s.Platform, &listing, &component, &s.ComponentName,
		&s.ItemID, &s.Title, &s.FormText, &s.FormSchema, &s.InitialDigest, &s.State, &s.Revision, &s.ContentDigest, &createdBy,
		&s.CreatorName, &submittedAt, &reviewedBy, &s.ReviewerName, &reviewedAt, &s.ReviewNote, &s.ReviewDecision, &s.CreatedAt,
		&s.UpdatedAt, &endedAt, &purgedAt); err != nil {
		return nil, err
	}
	s.ListingID, s.ComponentID, s.CreatedBy = ptr(listing), ptr(component), ptr(createdBy)
	s.SubmittedAt, s.ReviewedBy, s.ReviewedAt, s.EndedAt, s.FilesPurgedAt = ptr(submittedAt), ptr(reviewedBy), ptr(reviewedAt),
		ptr(endedAt), ptr(purgedAt)
	f, err := parseForm(s.FormText)
	if err != nil {
		return nil, fmt.Errorf("提交 %d 的资料不是 JSON 对象：%w", s.ID, err)
	}
	s.Form = f
	return &s, nil
}

func ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// load 读一份提交；不存在时 404。
func load(ctx context.Context, q db.Querier, id int64) (*Submission, error) {
	s, err := scanSubmission(q.QueryRowContext(ctx, `SELECT `+submissionColumns+submissionFrom+` WHERE s.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound()
	}
	return s, err
}

const fileColumns = `id, submission_id, role, slot, name, size, sha256, content_type, meta, path, uploaded_by, uploaded_at, purged_at`

func scanFile(row interface{ Scan(...any) error }) (File, error) {
	var f File
	var slot, by, purged sql.NullInt64
	var meta string
	if err := row.Scan(&f.ID, &f.SubmissionID, &f.Role, &slot, &f.Name, &f.Size, &f.SHA256, &f.ContentType, &meta, &f.Path,
		&by, &f.UploadedAt, &purged); err != nil {
		return f, err
	}
	if slot.Valid {
		n := int(slot.Int64)
		f.Slot = &n
	}
	f.Meta = capMeta([]byte(meta)) // 上限之前写进库的超大 meta 按上限截断再给出去
	f.UploadedBy, f.PurgedAt = ptr(by), ptr(purged)
	return f, nil
}

// filesOf 读这些提交的文件（一次查询），按提交编号归好，每份里按编号排。
func filesOf(ctx context.Context, q db.Querier, ids ...int64) (map[int64][]File, error) {
	out := map[int64][]File{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := q.QueryContext(ctx, `SELECT `+fileColumns+` FROM submission_files WHERE submission_id IN (`+placeholders(len(ids))+
		`) ORDER BY submission_id, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		out[f.SubmissionID] = append(out[f.SubmissionID], f)
	}
	return out, rows.Err()
}

func placeholders(n int) string {
	b := make([]byte, 0, 2*n)
	for i := 0; i < n; i++ {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '?')
	}
	return string(b)
}

// detailImages 是一份提交现有的详情插图（文件编号），过滤详情用。
func detailImages(files []File) map[int64]bool {
	out := map[int64]bool{}
	for _, f := range files {
		if f.Role == RoleDetailImage && f.Live() {
			out[f.ID] = true
		}
	}
	return out
}
