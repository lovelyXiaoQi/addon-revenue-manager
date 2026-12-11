package submissions

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/db"
)

// 分片上传：
//
//  1. Begin 建会话：按声明的大小先挡一次各项上限；同一个位置（资源包、视频、视频封面、授权证明、某个图位）已有的会话作废
//     （新的覆盖旧的）。会话编号是 32 字节随机数（base64url），库里只存它的 SHA-256，临时文件就叫这个摘要。
//  2. WriteChunk 按顺序一片一片追加：请求带偏移量，偏移不等于已收到的字节数时 409 upload_offset 带上已收到的；同一片重发
//     （偏移 + 长度正好等于已收到的、内容和盘上的一样）原样回答，不重复追加。一片是全有或全无的：收到一半断了就截回去。
//     收到的字节永远不超过声明的大小（声明的大小已经按上限挡过），超了 413 upload_exceeds_size。
//     边收边算 SHA-256：每片写完、落盘（fsync）之后，把已收到的字节数和 SHA-256 的中间状态（MarshalBinary）一起写进库。
//     进程重启后续传从库里的中间状态接着算；中间状态读不出来（比如升级后格式变了）就在下一片或结束时把已收到的部分重读
//     一遍重算。盘上的临时文件比库里记的长（写完一片、还没记进库就崩了），续传前截回去；比库里记的短（数据丢了），会话作废。
//  3. Complete 结束：核对大小、声明了 SHA-256 就核对，做进门检查（inspect.go），再在一个事务里按实际大小再挡一次上限、
//     写 submission_files、删掉同位置的旧行和会话、revision 加 1、记审计，并在提交之前把临时文件挪到正式位置
//     （uploads/<提交编号>/<文件编号>）；提交失败就挪回去。提交之后删掉被替换的旧文件。
//
// 挪文件和写库的先后（启动时怎么收拾见 files.go 的 Recover）：
//
//   - 在事务里、提交之前挪：崩在挪之前，什么都没变，会话还在，可以再结束一次；崩在挪之后、提交之前，库里没有这一行、会话
//     还在，盘上多了一个没有行的正式文件、临时文件没了——启动时删掉没有行的正式文件，临时文件不在了的会话作废（客户端
//     重新上传）；崩在提交之后、删旧文件之前，旧文件没有行了——启动时同样删掉。
//   - 所以任何时候都不会有指向不存在的文件的行（除非文件被人在外面删了：启动时把这样的行记成已清掉，记审计）。

// Upload 是一个上传会话的样子。
type Upload struct {
	ID           string // 接口里用的会话编号（只在建会话时给出原值）
	SubmissionID int64
	Role         string
	Slot         *int
	Name         string
	Size         int64
	Received     int64
	ExpiresAt    int64
}

// BeginInput 是建会话的参数。
type BeginInput struct {
	Role   string
	Slot   *int
	Name   string
	Size   int64
	SHA256 string // 可选，64 位十六进制
}

type sessionRow struct {
	ID           string // 摘要
	SubmissionID int64
	Role         string
	Slot         *int
	Name         string
	Size         int64
	SHA256       string
	Received     int64
	HashState    []byte
	UserID       int64
	CreatedAt    int64
	ExpiresAt    int64
}

// sessionDigest 把接口里的会话编号换成库里的主键；格式不对时 ok 为假。
func sessionDigest(uploadID string) (string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(uploadID)
	if err != nil || len(raw) != 32 || len(uploadID) != 43 {
		return "", false
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), true
}

func newSessionID() (id, digest string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	id = base64.RawURLEncoding.EncodeToString(raw)
	digest, _ = sessionDigest(id)
	return id, digest, nil
}

func loadSession(ctx context.Context, q db.Querier, digest string) (*sessionRow, error) {
	var r sessionRow
	var slot sql.NullInt64
	var sum sql.NullString
	err := q.QueryRowContext(ctx, `SELECT id, submission_id, role, slot, name, size, sha256, received, hash_state, user_id, created_at,
		expires_at FROM upload_sessions WHERE id = ?`, digest).Scan(&r.ID, &r.SubmissionID, &r.Role, &slot, &r.Name, &r.Size, &sum,
		&r.Received, &r.HashState, &r.UserID, &r.CreatedAt, &r.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if slot.Valid {
		n := int(slot.Int64)
		r.Slot = &n
	}
	r.SHA256 = sum.String
	return &r, nil
}

func (r *sessionRow) view(uploadID string) *Upload {
	return &Upload{ID: uploadID, SubmissionID: r.SubmissionID, Role: r.Role, Slot: r.Slot, Name: r.Name, Size: r.Size,
		Received: r.Received, ExpiresAt: r.ExpiresAt}
}

func errExpired() error {
	return apperr.New(http.StatusGone, "upload_expired", "上传会话已过期，请重新上传")
}

func errLost() error {
	return apperr.New(http.StatusConflict, "upload_lost", "上传的临时文件不完整，请重新上传")
}

// session 读出 a 的一个会话：不存在、不是他的都是 404；过期了 410（顺手删掉）。调用方持有这个会话的锁。
func (s *Store) session(ctx context.Context, a Actor, uploadID string) (*sessionRow, error) {
	digest, ok := sessionDigest(uploadID)
	if !ok {
		return nil, errUploadNotFound()
	}
	r, err := loadSession(ctx, s.DB, digest)
	if err != nil {
		return nil, err
	}
	if r == nil || r.UserID != a.UserID {
		return nil, errUploadNotFound()
	}
	if r.ExpiresAt <= s.now() {
		if err := s.dropSession(ctx, r.ID); err != nil {
			return nil, err
		}
		return nil, errExpired()
	}
	return r, nil
}

// dropSession 删掉一个会话和它的临时文件。调用方持有这个会话的锁（或者确定没人在用它）。
func (s *Store) dropSession(ctx context.Context, digest string) error {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM upload_sessions WHERE id = ?`, digest); err != nil {
		return err
	}
	root, err := s.files()
	if err != nil {
		return err
	}
	if err := root.Remove(tmpPath(digest)); err != nil && !errors.Is(err, errNotExist) {
		return err
	}
	return nil
}

// cleanFileName 整理上传者给的文件名（只用来显示）：去掉路径部分和首尾空白，不能有控制字符，1–MaxFileNameRunes 个字。
func cleanFileName(raw string) (string, error) {
	name := raw
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || hasControl(name) {
		return "", apperr.BadRequest("bad_name", "文件名不对")
	}
	if utf8.RuneCountInString(name) > MaxFileNameRunes {
		return "", apperr.BadRequest("bad_name", fmt.Sprintf("文件名不能超过 %d 个字", MaxFileNameRunes))
	}
	return name, nil
}

func errFileTooLarge(role string) error {
	return apperr.New(http.StatusRequestEntityTooLarge, "file_too_large",
		fmt.Sprintf("%s不能超过 %s", RoleLabel(role), sizeText(FileLimit(role))))
}

func errSubmissionTooLarge() error {
	return apperr.New(http.StatusConflict, "submission_too_large",
		fmt.Sprintf("一份提交的文件合计不能超过 %s", sizeText(MaxSubmissionBytes)))
}

func errStorageFull() error {
	return apperr.New(http.StatusConflict, "storage_full",
		fmt.Sprintf("平台暂存的文件已满（合计 %s），请联系管理员", sizeText(MaxStorageBytes)))
}

func errTooManyFiles() error {
	return apperr.New(http.StatusConflict, "too_many_files", fmt.Sprintf("详情插图最多 %d 个", MaxDetailImages))
}

func errTooManyImages() error {
	return apperr.New(http.StatusConflict, "too_many_files", fmt.Sprintf("一份提交的宣传图最多 %d 张", MaxImagesPerSubmission))
}

// errQuota 是按人的上限（评审 M2）：409 quota_exceeded，说清是哪一条、现在多少、上限多少。
func errQuota(format string, args ...any) error {
	return apperr.New(http.StatusConflict, "quota_exceeded", fmt.Sprintf(format, args...))
}

// samePosition：同一个位置（替换关系）。详情插图没有位置，每个都是新的。
func samePosition(role string, slot *int, f File) bool {
	if role == RoleDetailImage || f.Role != role {
		return false
	}
	if role == RoleImage || role == RolePCImage {
		return f.Slot != nil && slot != nil && *f.Slot == *slot
	}
	return true
}

// sessionBytesSQL 是一个会话占着的字节：没过期的按声明的大小（还会收进来），过期了、还没被清掉的按已经收到的（临时文件
// 还在盘上，评审 M2）。参数是"现在"。
const sessionBytesSQL = `COALESCE(SUM(CASE WHEN expires_at > ? THEN size ELSE received END), 0)`

// usage 是现在占着的字节数：这份提交的（正式文件加会话，见 sessionBytesSQL）、全站的。不算 skipFiles 里的文件（要被替换的）
// 和 skipSession 这个会话。
func usage(ctx context.Context, q db.Querier, submissionID int64, skipFiles []int64, skipSession string, now int64) (sub, all int64, err error) {
	notIn := ""
	args := []any{}
	if len(skipFiles) > 0 {
		notIn = " AND id NOT IN (" + placeholders(len(skipFiles)) + ")"
		for _, id := range skipFiles {
			args = append(args, id)
		}
	}
	var subFiles, allFiles, subSessions, allSessions int64
	if err = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0) FROM submission_files WHERE purged_at IS NULL AND submission_id = ?`+notIn,
		append([]any{submissionID}, args...)...).Scan(&subFiles); err != nil {
		return
	}
	if err = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0) FROM submission_files WHERE purged_at IS NULL`+notIn,
		args...).Scan(&allFiles); err != nil {
		return
	}
	if err = q.QueryRowContext(ctx, `SELECT `+sessionBytesSQL+` FROM upload_sessions WHERE submission_id = ? AND id <> ?`,
		now, submissionID, skipSession).Scan(&subSessions); err != nil {
		return
	}
	if err = q.QueryRowContext(ctx, `SELECT `+sessionBytesSQL+` FROM upload_sessions WHERE id <> ?`,
		now, skipSession).Scan(&allSessions); err != nil {
		return
	}
	return subFiles + subSessions, allFiles + allSessions, nil
}

// checkRoom 检查再放进 size 字节之后各项上限还够不够。
func checkRoom(ctx context.Context, q db.Querier, submissionID int64, size int64, skipFiles []int64, skipSession string, now int64) error {
	sub, all, err := usage(ctx, q, submissionID, skipFiles, skipSession, now)
	if err != nil {
		return err
	}
	if sub+size > MaxSubmissionBytes {
		return errSubmissionTooLarge()
	}
	if all+size > MaxStorageBytes {
		return errStorageFull()
	}
	return nil
}

// countDetail 是这份提交现有的详情插图加上进行中的详情插图会话（不算 skipSession）。
func countDetail(ctx context.Context, q db.Querier, submissionID int64, skipSession string, now int64) (int, error) {
	var files, sessions int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM submission_files WHERE submission_id = ? AND role = 'detail_image'`,
		submissionID).Scan(&files); err != nil {
		return 0, err
	}
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM upload_sessions WHERE submission_id = ? AND role = 'detail_image'
		AND expires_at > ? AND id <> ?`, submissionID, now, skipSession).Scan(&sessions); err != nil {
		return 0, err
	}
	return files + sessions, nil
}

// countImages 是这份提交现有的宣传图（不算 skipFiles 里要被替换的）加上进行中的宣传图会话（不算 skipSession）。
func countImages(ctx context.Context, q db.Querier, submissionID int64, skipFiles []int64, skipSession string, now int64) (int, error) {
	var files, sessions int
	notIn, args := "", []any{submissionID}
	if len(skipFiles) > 0 {
		notIn = " AND id NOT IN (" + placeholders(len(skipFiles)) + ")"
		for _, id := range skipFiles {
			args = append(args, id)
		}
	}
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM submission_files WHERE submission_id = ? AND role = 'image'`+notIn,
		args...).Scan(&files); err != nil {
		return 0, err
	}
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM upload_sessions WHERE submission_id = ? AND role = 'image'
		AND expires_at > ? AND id <> ?`, submissionID, now, skipSession).Scan(&sessions); err != nil {
		return 0, err
	}
	return files + sessions, nil
}

// checkUserQuota 是按人的上限（评审 M2，Begin 的事务里）：先清掉这个人已经过期的会话（返回它们的编号，提交之后删临时文件），
// 再看他进行中的会话不超过 MaxUploadSessionsPerUser 个、他的字节合计加上这次声明的不超过 MaxBytesPerUser。skipFiles 是这次
// 要被替换的文件（不算）。会话、文件都只算草稿、已退回、待审批的提交上的（personalStatesSQL，复查 N1）：已批准的不算个人的。
func checkUserQuota(ctx context.Context, q db.Querier, userID, size int64, skipFiles []int64, now int64) ([]string, error) {
	expired, err := queryStrings(ctx, q, `SELECT id FROM upload_sessions WHERE user_id = ? AND expires_at <= ?`, userID, now)
	if err != nil {
		return nil, err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM upload_sessions WHERE user_id = ? AND expires_at <= ?`, userID, now); err != nil {
		return nil, err
	}
	const personal = ` AND submission_id IN (SELECT id FROM submissions WHERE state IN ` + personalStatesSQL + `)`
	var sessions int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM upload_sessions WHERE user_id = ?`+personal, userID).Scan(&sessions); err != nil {
		return nil, err
	}
	if sessions >= MaxUploadSessionsPerUser {
		return nil, errQuota("进行中的上传已有 %d 个（每人最多 %d 个）", sessions, MaxUploadSessionsPerUser)
	}
	notIn, args := "", []any{userID}
	if len(skipFiles) > 0 {
		notIn = " AND f.id NOT IN (" + placeholders(len(skipFiles)) + ")"
		for _, id := range skipFiles {
			args = append(args, id)
		}
	}
	var files, pending int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(f.size), 0) FROM submission_files f JOIN submissions s ON s.id = f.submission_id
		WHERE s.created_by = ? AND s.state IN `+personalStatesSQL+` AND f.purged_at IS NULL`+notIn, args...).Scan(&files); err != nil {
		return nil, err
	}
	if err := q.QueryRowContext(ctx, `SELECT `+sessionBytesSQL+` FROM upload_sessions WHERE user_id = ?`+personal, now, userID).
		Scan(&pending); err != nil {
		return nil, err
	}
	if used := files + pending; used+size > MaxBytesPerUser {
		return nil, errQuota("草稿、待审批、已退回的提交里的文件和进行中的上传合计 %s，再加这个 %s 超过每人上限 %s",
			sizeText(used), sizeText(size), sizeText(MaxBytesPerUser))
	}
	return expired, nil
}

// checkSlot：宣传图建会话之前先看这个账号、平台有没有这个图位（配置已读到时；没读到时不查），没有就 400 bad_slot，免得
// 整个文件传完才在进门检查里被拒。看不到、不是自己的提交不在这里说（交给后面的事务按原来的规矩回答）。
func (s *Store) checkSlot(ctx context.Context, a Actor, submissionID int64, slot int) error {
	sub, err := load(ctx, s.DB, submissionID)
	if err != nil || !a.sees(sub.CreatedBy) || !owns(a, sub.CreatedBy) {
		return nil
	}
	_, known, found, available, err := s.findSlot(ctx, sub.AccountID, sub.Platform, slot)
	if err != nil {
		return err
	}
	if known && !found {
		return apperr.BadRequest("bad_slot", noSlotText(sub.Platform, slot, available))
	}
	return nil
}

// Begin 为提交 submissionID 的一个位置建上传会话。只有提交人能传，只有 draft、returned 能传。宣传图的图位不在这个账号、
// 平台的图位里时 400 bad_slot（图位配置已读到时）。
func (s *Store) Begin(ctx context.Context, a Actor, submissionID int64, in BeginInput) (*Upload, error) {
	if !a.Submit {
		return nil, apperr.Forbidden()
	}
	if !validRole(in.Role) {
		return nil, apperr.BadRequest("bad_role", "用途只能是 "+strings.Join(Roles, "、"))
	}
	slotted := in.Role == RoleImage || in.Role == RolePCImage
	if slotted != (in.Slot != nil) || (in.Slot != nil && (*in.Slot < 0 || *in.Slot > maxSlotNumber)) {
		return nil, apperr.BadRequest("bad_slot", fmt.Sprintf("宣传图、电脑版宣传图要带图位编号（0–%d），别的用途不带", maxSlotNumber))
	}
	if in.Role == RoleImage {
		if err := s.checkSlot(ctx, a, submissionID, *in.Slot); err != nil {
			return nil, err
		}
	}
	if in.Role == RolePCImage {
		if err := s.checkPCSlot(ctx, a, submissionID, *in.Slot); err != nil {
			return nil, err
		}
	}
	name, err := cleanFileName(in.Name)
	if err != nil {
		return nil, err
	}
	if !extAllowed(in.Role, extension(name)) {
		return nil, apperr.BadRequest("bad_file_type",
			fmt.Sprintf("%s只能是 %s 文件", RoleLabel(in.Role), strings.Join(allowedExts(in.Role), "、")))
	}
	if in.Size <= 0 {
		return nil, apperr.BadRequest("bad_size", "文件大小不对")
	}
	if in.Size > FileLimit(in.Role) {
		return nil, errFileTooLarge(in.Role)
	}
	sum := strings.ToLower(strings.TrimSpace(in.SHA256))
	if sum != "" {
		if b, err := hex.DecodeString(sum); err != nil || len(b) != sha256.Size {
			return nil, apperr.BadRequest("bad_sha256", "SHA-256 要是 64 位十六进制")
		}
	}
	if _, err := s.files(); err != nil {
		return nil, err
	}
	id, digest, err := newSessionID()
	if err != nil {
		return nil, err
	}
	now := s.now()
	var killed []string
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if _, err := mutable(ctx, tx, a, submissionID, nil); err != nil {
			return err
		}
		files, err := filesOf(ctx, tx, submissionID)
		if err != nil {
			return err
		}
		var replaced []int64
		for _, f := range files[submissionID] {
			if samePosition(in.Role, in.Slot, f) {
				replaced = append(replaced, f.ID)
			}
		}
		// 同一个位置已有的会话作废：新的覆盖旧的（另一个标签页、换了个文件重传）。
		if in.Role != RoleDetailImage {
			rows, err := tx.QueryContext(ctx, `SELECT id FROM upload_sessions WHERE submission_id = ? AND role = ? AND slot IS ?`,
				submissionID, in.Role, in.Slot)
			if err != nil {
				return err
			}
			for rows.Next() {
				var k string
				if err := rows.Scan(&k); err != nil {
					rows.Close()
					return err
				}
				killed = append(killed, k)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM upload_sessions WHERE submission_id = ? AND role = ? AND slot IS ?`,
				submissionID, in.Role, in.Slot); err != nil {
				return err
			}
		} else {
			n, err := countDetail(ctx, tx, submissionID, "", now)
			if err != nil {
				return err
			}
			if n >= MaxDetailImages {
				return errTooManyFiles()
			}
		}
		if in.Role == RoleImage {
			n, err := countImages(ctx, tx, submissionID, replaced, "", now)
			if err != nil {
				return err
			}
			if n >= MaxImagesPerSubmission {
				return errTooManyImages()
			}
		}
		expired, err := checkUserQuota(ctx, tx, a.UserID, in.Size, replaced, now)
		if err != nil {
			return err
		}
		killed = append(killed, expired...)
		if err := checkRoom(ctx, tx, submissionID, in.Size, replaced, "", now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO upload_sessions (id, submission_id, role, slot, name, size, sha256, received, user_id,
			created_at, updated_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
			digest, submissionID, in.Role, in.Slot, name, in.Size, nullString(sum), a.UserID, now, now, now+int64(SessionIdle.Seconds()))
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, k := range killed {
		unlock := s.locks.lock(k)
		if root, err := s.files(); err == nil {
			_ = root.Remove(tmpPath(k))
		}
		unlock()
	}
	return &Upload{ID: id, SubmissionID: submissionID, Role: in.Role, Slot: in.Slot, Name: name, Size: in.Size,
		ExpiresAt: now + int64(SessionIdle.Seconds())}, nil
}

// sessionExpiry 是收到一片之后会话的过期时刻：现在 + SessionIdle，但不晚于建会话之后 SessionMaxAge。
func sessionExpiry(now, createdAt int64) int64 {
	return min(now+int64(SessionIdle/time.Second), createdAt+int64(SessionMaxAge/time.Second))
}

// Status 是一个会话现在的样子（续传前问一下收到了多少）。
func (s *Store) Status(ctx context.Context, a Actor, uploadID string) (*Upload, error) {
	digest, ok := sessionDigest(uploadID)
	if !ok {
		return nil, errUploadNotFound()
	}
	unlock := s.locks.lock(digest)
	defer unlock()
	r, err := s.session(ctx, a, uploadID)
	if err != nil {
		return nil, err
	}
	return r.view(uploadID), nil
}

// Abandon 放弃一个会话：删掉它和临时文件。
func (s *Store) Abandon(ctx context.Context, a Actor, uploadID string) error {
	digest, ok := sessionDigest(uploadID)
	if !ok {
		return errUploadNotFound()
	}
	unlock := s.locks.lock(digest)
	defer unlock()
	r, err := s.session(ctx, a, uploadID)
	if err != nil {
		return err
	}
	return s.dropSession(ctx, r.ID)
}

// restoreHash 接上 SHA-256 的中间状态；没有状态（还一个字节都没收到）时从头算；读不出来时 ok 为假（调用方重算）。
func restoreHash(state []byte, received int64) (hash.Hash, bool) {
	h := sha256.New()
	if len(state) == 0 {
		return h, received == 0
	}
	if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(state); err != nil {
		return sha256.New(), false
	}
	return h, true
}

// rehash 把临时文件的前 n 字节重读一遍算 SHA-256（中间状态接不上时）。
func rehash(ctx context.Context, f io.ReaderAt, n int64) (hash.Hash, error) {
	h := sha256.New()
	if _, err := io.Copy(h, &ctxReader{ctx: ctx, r: io.NewSectionReader(f, 0, n)}); err != nil {
		return nil, err
	}
	return h, nil
}

func hashState(h hash.Hash) ([]byte, error) {
	return h.(encoding.BinaryMarshaler).MarshalBinary()
}

// ChunkResult 是传完一片之后的样子。
type ChunkResult struct {
	Received int64
	Size     int64
}

// WriteChunk 在偏移 offset 处追加一片（body 是这一片的原始字节）。规则见文件开头。
func (s *Store) WriteChunk(ctx context.Context, a Actor, uploadID string, offset int64, body io.Reader) (*ChunkResult, error) {
	if offset < 0 {
		return nil, apperr.BadRequest("invalid_input", "偏移不能是负数")
	}
	digest, ok := sessionDigest(uploadID)
	if !ok {
		return nil, errUploadNotFound()
	}
	unlock := s.locks.lock(digest)
	defer unlock()
	r, err := s.session(ctx, a, uploadID)
	if err != nil {
		return nil, err
	}
	var state string
	if err := s.DB.QueryRowContext(ctx, `SELECT state FROM submissions WHERE id = ?`, r.SubmissionID).Scan(&state); err != nil {
		return nil, err
	}
	if !editable(state) {
		return nil, errBadState(state)
	}
	if offset > r.Received {
		return nil, errOffset(r.Received)
	}
	root, err := s.files()
	if err != nil {
		return nil, err
	}
	if offset < r.Received {
		return s.replay(ctx, r, offset, body)
	}
	f, err := root.OpenFile(tmpPath(r.ID), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() < r.Received {
		f.Close()
		if err := s.dropSession(ctx, r.ID); err != nil {
			return nil, err
		}
		return nil, errLost()
	}
	if st.Size() > r.Received { // 上次写完一片、还没记进库就断了：截回去
		if err := f.Truncate(r.Received); err != nil {
			return nil, err
		}
	}
	h, ok := restoreHash(r.HashState, r.Received)
	if !ok {
		if h, err = rehash(ctx, f, r.Received); err != nil {
			return nil, err
		}
	}
	if _, err := f.Seek(r.Received, io.SeekStart); err != nil {
		return nil, err
	}
	room := r.Size - r.Received
	limit := min(room, MaxChunkSize)
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, limit+1))
	rollback := func() error { return f.Truncate(r.Received) }
	switch {
	case copyErr != nil:
		if err := rollback(); err != nil {
			return nil, errors.Join(copyErr, err)
		}
		return nil, chunkReadError(ctx, copyErr)
	case n > limit:
		if err := rollback(); err != nil {
			return nil, err
		}
		if limit == MaxChunkSize {
			return nil, errChunkTooLarge()
		}
		return nil, apperr.New(http.StatusRequestEntityTooLarge, "upload_exceeds_size",
			fmt.Sprintf("收到的比声明的大小（%d 字节）多", r.Size))
	case n == 0:
		return nil, apperr.BadRequest("empty_chunk", "这一片是空的")
	}
	if err := f.Sync(); err != nil {
		_ = rollback()
		return nil, err
	}
	hs, err := hashState(h)
	if err != nil {
		return nil, err
	}
	now := s.now()
	res, err := s.DB.ExecContext(ctx, `UPDATE upload_sessions SET received = ?, hash_state = ?, updated_at = ?, expires_at = ?
		WHERE id = ? AND received = ?`, r.Received+n, hs, now, sessionExpiry(now, r.CreatedAt), r.ID, r.Received)
	if err != nil {
		_ = rollback()
		return nil, err
	}
	if k, _ := res.RowsAffected(); k != 1 {
		_ = rollback()
		return nil, errUploadNotFound()
	}
	return &ChunkResult{Received: r.Received + n, Size: r.Size}, nil
}

func errChunkTooLarge() error {
	return apperr.New(http.StatusRequestEntityTooLarge, "chunk_too_large", fmt.Sprintf("一片最多 %s", sizeText(MaxChunkSize)))
}

// chunkReadError：读这一片时出错。读期限到了（按最低速率判死，评审 L3：net/http 这时也会取消请求的 ctx）是 400
// upload_interrupted；客户端自己断开（ctx 取消）原样交回去（HTTP 层记成 499）；请求体超了上限是 413；别的（连接断了）也是
// 400 upload_interrupted：这一片没收下，从原来的偏移重发。
func chunkReadError(ctx context.Context, err error) error {
	var ne net.Error
	if errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return apperr.BadRequest("upload_interrupted", "这一片太久没收到数据，已断开，请从原来的偏移重发")
	}
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), err)
	}
	var mb *http.MaxBytesError
	if errors.As(err, &mb) {
		return errChunkTooLarge()
	}
	return apperr.BadRequest("upload_interrupted", "这一片没传完，请从原来的偏移重发")
}

// replay 处理偏移比已收到的小的一片：正好是最后收下的那一片的重发（偏移 + 长度 = 已收到，内容和盘上一样）就原样回答，
// 别的 409 upload_offset。
func (s *Store) replay(ctx context.Context, r *sessionRow, offset int64, body io.Reader) (*ChunkResult, error) {
	buf, err := io.ReadAll(io.LimitReader(body, MaxChunkSize+1))
	if err != nil {
		return nil, chunkReadError(ctx, err)
	}
	if int64(len(buf)) > MaxChunkSize {
		return nil, errChunkTooLarge()
	}
	if len(buf) == 0 || offset+int64(len(buf)) != r.Received {
		return nil, errOffset(r.Received)
	}
	root, err := s.files()
	if err != nil {
		return nil, err
	}
	f, err := root.Open(tmpPath(r.ID))
	if err != nil {
		return nil, errOffset(r.Received)
	}
	defer f.Close()
	have := make([]byte, len(buf))
	if n, _ := f.ReadAt(have, offset); n != len(buf) || !bytes.Equal(have, buf) {
		return nil, errOffset(r.Received)
	}
	return &ChunkResult{Received: r.Received, Size: r.Size}, nil
}

// Complete 结束一个会话：核对、检查、挪到正式位置、写库。返回新文件和提交新的 revision。不合格（422 file_rejected）、
// SHA-256 对不上（422 checksum_mismatch）时会话和临时文件删掉；各项上限（409）、提交已经不能改（409 bad_state）时会话
// 留着（腾出地方之后可以再结束一次，过期了由定期清理收走）。
func (s *Store) Complete(ctx context.Context, a Actor, uploadID string) (*File, int64, error) {
	digest, ok := sessionDigest(uploadID)
	if !ok {
		return nil, 0, errUploadNotFound()
	}
	unlock := s.locks.lock(digest)
	defer unlock()
	r, err := s.session(ctx, a, uploadID)
	if err != nil {
		return nil, 0, err
	}
	if r.Received < r.Size {
		return nil, 0, errIncomplete(r.Received, r.Size)
	}
	sub, err := mutable(ctx, s.DB, a, r.SubmissionID, nil)
	if err != nil {
		return nil, 0, err
	}
	root, err := s.files()
	if err != nil {
		return nil, 0, err
	}
	tmp := tmpPath(r.ID)
	f, err := root.Open(tmp)
	if err != nil {
		if errors.Is(err, errNotExist) {
			return nil, 0, errors.Join(s.dropSession(ctx, r.ID), errLost())
		}
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	if st.Size() != r.Size {
		f.Close()
		return nil, 0, errors.Join(s.dropSession(ctx, r.ID), errLost())
	}
	h, ok := restoreHash(r.HashState, r.Received)
	if !ok {
		if h, err = rehash(ctx, f, r.Size); err != nil {
			f.Close()
			return nil, 0, err
		}
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if r.SHA256 != "" && sum != r.SHA256 {
		f.Close()
		return nil, 0, errors.Join(s.dropSession(ctx, r.ID),
			apperr.New(http.StatusUnprocessableEntity, "checksum_mismatch", "收到的文件和声明的 SHA-256 对不上，请重新上传"))
	}
	// 进门检查全站同时最多 MaxConcurrentInspections 个，多的排队。检查读的东西有上限（资源包的目录 ≤ MaxZipDirectory 且
	// 先自己数过、MP4 ≤ mp4MaxRead、图片只读头），所以检查到一半进程没了的会话保留着、再结束一次是安全的。
	release, err := s.inspectTurn(ctx)
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	s.at("inspect")
	insp, err := s.inspect(ctx, sub, r.Role, r.Slot, r.Name, f, r.Size)
	release()
	f.Close()
	if err != nil {
		if IsRejected(err) {
			return nil, 0, errors.Join(s.dropSession(ctx, r.ID), err)
		}
		return nil, 0, err
	}
	meta, err := json.Marshal(insp.Meta)
	if err != nil {
		return nil, 0, err
	}

	var added File
	var replaced []File
	var revision int64
	moved := false
	final := ""
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		replaced, moved = nil, false
		cur, err := loadSession(ctx, tx, r.ID)
		if err != nil {
			return err
		}
		if cur == nil || cur.Received != r.Size {
			return errUploadNotFound()
		}
		sub, err := mutable(ctx, tx, a, r.SubmissionID, nil)
		if err != nil {
			return err
		}
		files, err := filesOf(ctx, tx, sub.ID)
		if err != nil {
			return err
		}
		var skip []int64
		for _, f := range files[sub.ID] {
			if samePosition(r.Role, r.Slot, f) {
				replaced = append(replaced, f)
				skip = append(skip, f.ID)
			}
		}
		now := s.now()
		if r.Role == RoleDetailImage {
			n, err := countDetail(ctx, tx, sub.ID, r.ID, now)
			if err != nil {
				return err
			}
			if n >= MaxDetailImages {
				return errTooManyFiles()
			}
		}
		if r.Role == RoleImage {
			n, err := countImages(ctx, tx, sub.ID, skip, r.ID, now)
			if err != nil {
				return err
			}
			if n >= MaxImagesPerSubmission {
				return errTooManyImages()
			}
		}
		if r.Size > FileLimit(r.Role) {
			return errFileTooLarge(r.Role)
		}
		if err := checkRoom(ctx, tx, sub.ID, r.Size, skip, r.ID, now); err != nil {
			return err
		}
		// 先删同位置的旧行（一个位置只能有一行，库里有唯一索引），再写新行。
		for _, old := range replaced {
			if _, err := tx.ExecContext(ctx, `DELETE FROM submission_files WHERE id = ?`, old.ID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, meta,
			path, uploaded_by, uploaded_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
			sub.ID, r.Role, r.Slot, r.Name, r.Size, sum, insp.ContentType, string(meta), a.UserID, now)
		if err != nil {
			return err
		}
		fid, err := res.LastInsertId()
		if err != nil {
			return err
		}
		final = finalPath(sub.ID, fid)
		if _, err := tx.ExecContext(ctx, `UPDATE submission_files SET path = ? WHERE id = ?`, final, fid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM upload_sessions WHERE id = ?`, r.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE submissions SET revision = revision + 1, updated_at = ? WHERE id = ?`, now, sub.ID); err != nil {
			return err
		}
		revision = sub.Revision + 1
		detail := map[string]any{"file_id": fid, "role": r.Role, "name": r.Name, "size": r.Size, "sha256": sum, "revision": revision}
		if r.Slot != nil {
			detail["slot"] = *r.Slot
		}
		if len(replaced) > 0 {
			detail["replaced"] = replaced[0].ID
		}
		if err := s.audit(ctx, tx, ActionFileAdded, sub.ID, detail); err != nil {
			return err
		}
		added = File{ID: fid, SubmissionID: sub.ID, Role: r.Role, Slot: r.Slot, Name: r.Name, Size: r.Size, SHA256: sum,
			ContentType: insp.ContentType, Meta: meta, Path: final, UploadedBy: &a.UserID, UploadedAt: now}
		if err := root.MkdirAll(strings.SplitN(final, "/", 2)[0], 0o700); err != nil {
			return err
		}
		s.at("before-rename")
		if err := root.Rename(tmp, final); err != nil {
			return err
		}
		moved = true
		s.at("after-rename")
		return nil
	})
	if err != nil {
		if moved {
			// 提交失败：挪回去，会话还在，可以再结束一次。
			if rerr := root.Rename(final, tmp); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
		return nil, 0, err
	}
	s.at("after-commit")
	for _, old := range replaced {
		_ = root.Remove(old.Path) // 删不掉的（比如已经不在了）启动时收拾
	}
	return &added, revision, nil
}
