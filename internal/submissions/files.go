package submissions

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
)

var errNotExist = fs.ErrNotExist

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// ───────────────────────── 取文件、删文件 ─────────────────────────

// OpenFile 打开提交 submissionID 里的文件 fileID 给 a 看（预览、下载）：看不到这份提交的和不存在的一样 404；文件已经
// 清掉了 410 file_purged。调用方负责关掉返回的文件。
func (s *Store) OpenFile(ctx context.Context, a Actor, submissionID, fileID int64) (*File, *os.File, error) {
	sub, err := load(ctx, s.DB, submissionID)
	if err != nil {
		return nil, nil, err
	}
	if !a.sees(sub.CreatedBy) {
		return nil, nil, errNotFound()
	}
	f, err := scanFile(s.DB.QueryRowContext(ctx, `SELECT `+fileColumns+` FROM submission_files WHERE id = ? AND submission_id = ?`,
		fileID, submissionID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, errFileNotFound()
	}
	if err != nil {
		return nil, nil, err
	}
	purged := apperr.New(http.StatusGone, "file_purged", "文件已经清掉了")
	if !f.Live() {
		return nil, nil, purged
	}
	root, err := s.files()
	if err != nil {
		return nil, nil, err
	}
	fh, err := root.Open(f.Path)
	if errors.Is(err, errNotExist) {
		return nil, nil, purged
	}
	if err != nil {
		return nil, nil, err
	}
	return &f, fh, nil
}

// DeleteFile 删掉提交里的一个文件（draft、returned，只有提交人）。删的是详情插图时，详情里对它的引用一起去掉。
// 返回提交新的 revision。审计 uploads.file_deleted。
func (s *Store) DeleteFile(ctx context.Context, a Actor, submissionID, fileID int64) (int64, error) {
	var gone File
	var revision int64
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		sub, err := mutable(ctx, tx, a, submissionID, nil)
		if err != nil {
			return err
		}
		files, err := filesOf(ctx, tx, submissionID)
		if err != nil {
			return err
		}
		found := false
		remaining := map[int64]bool{}
		for _, f := range files[submissionID] {
			if f.ID == fileID {
				gone, found = f, true
				continue
			}
			if f.Role == RoleDetailImage && f.Live() {
				remaining[f.ID] = true
			}
		}
		if !found {
			return errFileNotFound()
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM submission_files WHERE id = ?`, fileID); err != nil {
			return err
		}
		set, args := "revision = revision + 1, updated_at = ?", []any{s.now()}
		if gone.Role == RoleDetailImage {
			base, err := loadBase(ctx, tx, submissionID)
			if err != nil {
				return err
			}
			if _, text, changed, err := stripImage(sub.Form, remaining, base.env().baseImages, pcOff(sub.Platform, sub.Form)); err != nil {
				return err
			} else if changed {
				set += ", form = ?"
				args = append(args, text)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE submissions SET `+set+` WHERE id = ?`, append(args, submissionID)...); err != nil {
			return err
		}
		revision = sub.Revision + 1
		detail := map[string]any{"file_id": gone.ID, "role": gone.Role, "name": gone.Name, "size": gone.Size, "sha256": gone.SHA256,
			"revision": revision}
		if gone.Slot != nil {
			detail["slot"] = *gone.Slot
		}
		return s.audit(ctx, tx, ActionFileDeleted, submissionID, detail)
	})
	if err != nil {
		return 0, err
	}
	if root, err := s.files(); err == nil && gone.Live() {
		_ = root.Remove(gone.Path) // 删不掉的启动时收拾
	}
	return revision, nil
}

// ───────────────────────── 启动时收拾 ─────────────────────────

// RecoverStats 是启动时收拾的结果。
type RecoverStats struct {
	OrphanFiles     int // 删掉的、库里没有对应的行的正式文件（崩在挪文件之后、提交之前；替换后没来得及删的旧文件……）
	OrphanTemps     int // 删掉的、没有会话的临时文件
	BrokenSessions  int // 作废的会话（临时文件不在了、比记的短）
	TrimmedSessions int // 截回去的临时文件（比记的长：写完一片还没记进库就崩了）
	MissingFiles    int // 文件不在了的行（记成已清掉，记审计）
}

// Recover 在服务启动时、开始接请求之前调用一次（这时没有别的上传在进行），把上次异常退出留下的东西收拾干净：
//
//   - 每个上传会话：临时文件比库里记的已收到字节数长就截回去；短了、或者已经收到过字节却没有临时文件，会话作废；
//   - tmp 里没有会话的文件删掉；
//   - <提交编号>/<文件编号> 里库里没有对应的、还在的行的文件删掉（空目录也删掉）；
//   - 库里还在的行，文件却不在了：记成已清掉（purged_at），记审计 uploads.file_missing（系统操作）。这样的提交提交审批时
//     会被 Blockers 的 file_missing 拦下，批准时被 file_missing 拦下。
//
// 只认自己的命名（数字的目录和文件名、tmp 里 64 位十六进制的文件名），别的东西不动。
func (s *Store) Recover(ctx context.Context) (RecoverStats, error) {
	var st RecoverStats
	root, err := s.files()
	if err != nil {
		return st, err
	}
	// 1. 会话。
	rows, err := s.DB.QueryContext(ctx, `SELECT id, received FROM upload_sessions`)
	if err != nil {
		return st, err
	}
	sessions := map[string]int64{}
	for rows.Next() {
		var id string
		var received int64
		if err := rows.Scan(&id, &received); err != nil {
			rows.Close()
			return st, err
		}
		sessions[id] = received
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, err
	}
	for id, received := range sessions {
		info, err := root.Stat(tmpPath(id))
		switch {
		case errors.Is(err, errNotExist):
			if received == 0 {
				continue
			}
		case err != nil:
			return st, err
		case info.Size() == received:
			continue
		case info.Size() > received:
			f, err := root.OpenFile(tmpPath(id), os.O_RDWR, 0o600)
			if err != nil {
				return st, err
			}
			err = f.Truncate(received)
			f.Close()
			if err != nil {
				return st, err
			}
			st.TrimmedSessions++
			continue
		}
		if err := s.dropSession(ctx, id); err != nil {
			return st, err
		}
		delete(sessions, id)
		st.BrokenSessions++
	}
	// 2. 没有会话的临时文件。
	temps, err := fs.ReadDir(root.FS(), tmpDir)
	if err != nil {
		return st, err
	}
	for i, e := range temps {
		if i >= maxRecoverPerStart {
			break
		}
		if _, ok := sessions[e.Name()]; ok || e.IsDir() || !isHex64(e.Name()) {
			continue
		}
		if err := root.Remove(tmpPath(e.Name())); err != nil && !errors.Is(err, errNotExist) {
			return st, err
		}
		st.OrphanTemps++
	}
	// 3. 正式文件和库里的行对一遍。
	live := map[string]File{}
	rows, err = s.DB.QueryContext(ctx, `SELECT `+fileColumns+` FROM submission_files WHERE purged_at IS NULL`)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			rows.Close()
			return st, err
		}
		live[f.Path] = f
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, err
	}
	dirs, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return st, err
	}
	seen := map[string]bool{}
	for i, d := range dirs {
		if i >= maxRecoverPerStart {
			break
		}
		if !d.IsDir() || !isID(d.Name()) {
			continue
		}
		entries, err := fs.ReadDir(root.FS(), d.Name())
		if err != nil {
			return st, err
		}
		for _, e := range entries {
			if e.IsDir() || !isID(e.Name()) {
				continue
			}
			p := d.Name() + "/" + e.Name()
			if _, ok := live[p]; ok {
				seen[p] = true
				continue
			}
			if err := root.Remove(p); err != nil && !errors.Is(err, errNotExist) {
				return st, err
			}
			st.OrphanFiles++
		}
		_ = root.Remove(d.Name()) // 空了就删掉（不空时删不掉，不管它）
	}
	// 4. 文件不在了的行。
	now := s.now()
	for p, f := range live {
		if seen[p] {
			continue
		}
		err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `UPDATE submission_files SET purged_at = ? WHERE id = ? AND purged_at IS NULL`, now, f.ID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return nil
			}
			return s.audit(ctx, tx, ActionFileMissing, f.SubmissionID, map[string]any{"file_id": f.ID, "role": f.Role, "name": f.Name,
				"size": f.Size, "sha256": f.SHA256})
		})
		if err != nil {
			return st, err
		}
		st.MissingFiles++
	}
	return st, nil
}

func isID(name string) bool {
	if name == "" || len(name) > 19 || name[0] == '0' {
		return false
	}
	for i := 0; i < len(name); i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}

func isHex64(name string) bool {
	if len(name) != 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// ───────────────────────── 定期清理 ─────────────────────────

// PruneStats 是一次定期清理的结果。
type PruneStats struct {
	ExpiredSessions int // 收走的过期会话（连同临时文件）
	Submissions     int // 清掉文件的提交
	Files           int // 清掉的文件
	Bytes           int64
}

// PruneSessions 收走过期的上传会话（SessionIdle 没有进度，或者活满 SessionMaxAge）连同临时文件，返回收走了几个。定期清理每 SessionPruneEvery 跑一次
// （评审 M2：过期会话的临时文件在被收走之前照样占着盘）。
func (s *Store) PruneSessions(ctx context.Context) (int, error) {
	root, err := s.files()
	if err != nil {
		return 0, err
	}
	now := s.now()
	ids, err := queryStrings(ctx, s.DB, `SELECT id FROM upload_sessions WHERE expires_at <= ?`, now)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		unlock := s.locks.lock(id)
		res, err := s.DB.ExecContext(ctx, `DELETE FROM upload_sessions WHERE id = ? AND expires_at <= ?`, id, now)
		if err == nil {
			if k, _ := res.RowsAffected(); k == 1 {
				n++
				if rerr := root.Remove(tmpPath(id)); rerr != nil && !errors.Is(rerr, errNotExist) {
					err = rerr
				}
			}
		}
		unlock()
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// Prune 是每天一次的定期清理：
//
//   - 过期的上传会话连同临时文件删掉（PruneSessions；它另外每小时还跑一次）；
//   - 撤销（以及以后的已传到网易）满 PurgeAfter 的提交，文件删掉，行和 SHA-256 留着（files_purged_at、purged_at），
//     记审计 uploads.files_purged（系统操作）。先记库再删文件：崩在中间时文件没有"还在的行"了，启动时当孤儿删掉。
//     提交人撤销自己的，文件在撤销时已经清掉了（见 Cancel），这里只剩审批人撤销的。
func (s *Store) Prune(ctx context.Context) (PruneStats, error) {
	var st PruneStats
	root, err := s.files()
	if err != nil {
		return st, err
	}
	if st.ExpiredSessions, err = s.PruneSessions(ctx); err != nil {
		return st, err
	}
	now := s.now()

	cutoff := now - int64(PurgeAfter/time.Second)
	subIDs, err := queryInts(ctx, s.DB, `SELECT id FROM submissions WHERE state IN ('cancelled', 'sent') AND ended_at IS NOT NULL
		AND ended_at <= ? AND files_purged_at IS NULL ORDER BY id`, cutoff)
	if err != nil {
		return st, err
	}
	for _, id := range subIDs {
		var paths []string
		var bytes int64
		err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
			var err error
			paths, bytes, err = s.purgeFilesTx(ctx, tx, id, now)
			return err
		})
		if err != nil {
			return st, err
		}
		for _, p := range paths {
			if err := root.Remove(p); err != nil && !errors.Is(err, errNotExist) {
				return st, err
			}
		}
		_ = root.Remove(itoa(id))
		st.Submissions++
		st.Files += len(paths)
		st.Bytes += bytes
	}
	return st, nil
}

// purgeFilesTx 在事务里把提交 id 还在的文件记成已清掉（purged_at；提交的 files_purged_at），记审计 uploads.files_purged
// （files、bytes），返回要删的文件和字节数。已经清过的（files_purged_at 不为空）返回空。调用方在提交之后删文件：先记库再删，
// 崩在中间时文件没有"还在的行"了，启动时当孤儿删掉。提交要已经结束（ended_at 不为空，库里的 CHECK）。
func (s *Store) purgeFilesTx(ctx context.Context, tx *sql.Tx, id, now int64) ([]string, int64, error) {
	files, err := filesOf(ctx, tx, id)
	if err != nil {
		return nil, 0, err
	}
	var paths []string
	var bytes int64
	for _, f := range files[id] {
		if f.Live() {
			paths = append(paths, f.Path)
			bytes += f.Size
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE submissions SET files_purged_at = ? WHERE id = ? AND files_purged_at IS NULL`, now, id)
	if err != nil {
		return nil, 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, 0, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE submission_files SET purged_at = ? WHERE submission_id = ? AND purged_at IS NULL`,
		now, id); err != nil {
		return nil, 0, err
	}
	// 网易现状的原文跟着清（评审 P5）；对照用的 form、extra 留着（快照仍算"读到过"，同一上架项的复用照旧拿得到）。
	if _, err := tx.ExecContext(ctx, `UPDATE submission_bases SET raw = NULL WHERE submission_id = ?`, id); err != nil {
		return nil, 0, err
	}
	if err := s.audit(ctx, tx, ActionFilesPurged, id, map[string]any{"files": len(paths), "bytes": bytes}); err != nil {
		return nil, 0, err
	}
	return paths, bytes, nil
}

// removePurged 删掉提交 id 已经记成清掉的文件和它的目录（提交之后；删不掉的——比如正有人在下载而系统不让删——启动时当
// 孤儿收拾）。
func (s *Store) removePurged(id int64, paths []string) {
	if len(paths) == 0 {
		return
	}
	root, err := s.files()
	if err != nil {
		return
	}
	for _, p := range paths {
		_ = root.Remove(p)
	}
	_ = root.Remove(itoa(id))
}

func queryStrings(ctx context.Context, q db.Querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func queryInts(ctx context.Context, q db.Querier, query string, args ...any) ([]int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
