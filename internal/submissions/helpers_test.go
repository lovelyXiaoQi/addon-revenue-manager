package submissions

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/audit"
	"arris/internal/db"
	"arris/internal/db/dbtest"
)

// 测试辅助：真的 SQLite（dbtest）、真的暂存目录（临时目录），可拨动的时钟；审计写进库里的 audit_log（和正式运行时一样在
// 同一个事务里），通知记在 events 里。
//
// 账号：owner（成员，uploads.submit + view.own）、other（另一个成员）、boss / boss2（有 uploads.review 的有效账号）。
// 网易账号 1（启用）、2（停用）；组件 1「齿轮工坊」在账号 1 上有 pe、pc 两个上架项（listing 1、2），组件 2「别人的」在
// 账号 1 上有 pe（listing 3）。

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type env struct {
	t     *testing.T
	ctx   context.Context
	conn  *sql.DB
	dir   string
	clock *clock
	s     *Store

	mu     sync.Mutex
	events []Event

	owner, other, boss, boss2 Actor
	// manualBases 为真时 newDraft 建的更新类草稿不自动标成"读到过现状"（测现状本身的测试自己读）。
	manualBases bool
}

const (
	userOwner int64 = iota + 1
	userOther
	userBoss
	userBoss2
)

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, ctx: context.Background(), conn: dbtest.New(t), dir: filepath.Join(t.TempDir(), "uploads"),
		clock: &clock{t: time.Unix(1_800_000_000, 0)}}
	e.s = e.newStore()
	e.exec(`INSERT INTO users (id, username, display_name, password_hash, is_active, must_change_password, totp_secret_enc,
		created_at, updated_at) VALUES
		(1, 'owner', '小明', 'x', 1, 0, NULL, 0, 0),
		(2, 'other', '司马某', 'x', 1, 0, NULL, 0, 0),
		(3, 'boss', 'Frank', 'x', 1, 0, 'enc', 0, 0),
		(4, 'boss2', '财务', 'x', 1, 0, 'enc', 0, 0)`)
	e.exec(`INSERT INTO user_permissions (user_id, node) VALUES (1, 'uploads.submit'), (1, 'uploads.view.own'),
		(2, 'uploads.submit'), (2, 'uploads.view.own'), (3, 'uploads.review'), (3, 'uploads.submit'), (4, 'uploads.review')`)
	e.exec(`INSERT INTO netease_accounts (id, label, session_state, is_active, sort_order, created_at, updated_at)
		VALUES (1, '账号 1', 'ok', 1, 0, 0, 0), (2, '账号 2', 'ok', 0, 1, 0, 0)`)
	e.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at)
		VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0), (2, 1, '4600000000000000003', '别人的', 0, 0)`)
	e.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at) VALUES
		(1, 1, 1, 'pe', '4600000000000000001', 'online', 0, 0),
		(2, 1, 1, 'pc', '4600000000000000002', 'online', 0, 0),
		(3, 2, 1, 'pe', '4600000000000000003', 'online', 0, 0)`)
	e.owner = Actor{UserID: userOwner, Submit: true, ViewOwn: true, Components: map[int64]bool{1: true}}
	e.other = Actor{UserID: userOther, Submit: true, ViewOwn: true, Components: map[int64]bool{2: true}}
	e.boss = Actor{UserID: userBoss, Submit: true, Review: true, AllComponents: true}
	e.boss2 = Actor{UserID: userBoss2, Review: true, AllComponents: true}
	return e
}

// newStore 是同一个库、同一个暂存目录上的一个新 Store（模拟进程重启）。
func (e *env) newStore() *Store {
	s := New(e.conn, e.dir)
	s.Now = e.clock.Now
	s.Audit = func(ctx context.Context, q db.Querier, action, target string, detail any) error {
		return audit.Record(ctx, q, audit.System(action, target, detail, e.clock.Now()))
	}
	s.Notify = func(ctx context.Context, q db.Querier, ev Event) error {
		e.mu.Lock()
		e.events = append(e.events, ev)
		e.mu.Unlock()
		return nil
	}
	e.t.Cleanup(func() { s.Close() })
	return s
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(q, args...); err != nil {
		e.t.Fatalf("%s：%v", q, err)
	}
}

func (e *env) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.conn.QueryRow(q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) takeEvents() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.events
	e.events = nil
	return out
}

// wantCode 断言错误是某个代号的 *apperr.Error。
func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	ae, ok := apperr.As(err)
	if !ok || ae.Code != code {
		t.Fatalf("错误 = %v（%T），want 代号 %s", err, err, code)
	}
}

func listingPtr(id int64) *int64 { return &id }

func slotPtr(n int) *int { return &n }

// newDraft 让 a 建一份草稿。
func (e *env) newDraft(a Actor, kind string, listing int64) *View {
	e.t.Helper()
	in := CreateInput{Kind: kind, AccountID: 1, Platform: "pe"}
	if kind == KindUpdate {
		in.ListingID = listingPtr(listing)
	}
	v, err := e.s.Create(e.ctx, a, in)
	if err != nil {
		e.t.Fatalf("建草稿：%v", err)
	}
	if kind == KindUpdate && !e.manualBases {
		e.markBaseRead(v.ID)
		v = e.get(a, v.ID)
	}
	return v
}

// markBaseRead 把一份更新类提交的现状标成读到过（一份空的快照，不预填）：不测现状的测试用，免得被 base_unread 挡住。
func (e *env) markBaseRead(id int64) {
	e.t.Helper()
	now := e.clock.Now().Unix()
	e.exec(`UPDATE submission_bases SET status = 'ready', raw = '{}', form = '{}', extra = '{}', fetched_at = ?, prefilled_at = ?
		WHERE submission_id = ?`, now, now, id)
}

// upload 用 a 把 data 分片（每片 chunk 字节）传到提交 sid 的一个位置并结束。
func (e *env) upload(a Actor, sid int64, role string, slot *int, name string, data []byte) (*File, error) {
	e.t.Helper()
	return e.uploadChunks(a, sid, role, slot, name, data, 64<<10)
}

func (e *env) uploadChunks(a Actor, sid int64, role string, slot *int, name string, data []byte, chunk int) (*File, error) {
	e.t.Helper()
	u, err := e.s.Begin(e.ctx, a, sid, BeginInput{Role: role, Slot: slot, Name: name, Size: int64(len(data))})
	if err != nil {
		return nil, err
	}
	for off := 0; off < len(data); off += chunk {
		end := min(off+chunk, len(data))
		if _, err := e.s.WriteChunk(e.ctx, a, u.ID, int64(off), bytes.NewReader(data[off:end])); err != nil {
			return nil, err
		}
	}
	f, _, err := e.s.Complete(e.ctx, a, u.ID)
	return f, err
}

func (e *env) mustUpload(a Actor, sid int64, role string, slot *int, name string, data []byte) *File {
	e.t.Helper()
	f, err := e.upload(a, sid, role, slot, name, data)
	if err != nil {
		e.t.Fatalf("上传 %s：%v", name, err)
	}
	return f
}

func (e *env) get(a Actor, id int64) *View {
	e.t.Helper()
	v, err := e.s.Get(e.ctx, a, id)
	if err != nil {
		e.t.Fatalf("读提交 %d：%v", id, err)
	}
	return v
}

// files 是暂存目录里的全部文件（相对路径，按字典序）。
func (e *env) files() []string {
	e.t.Helper()
	var out []string
	err := filepath.WalkDir(e.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(e.dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// liveRows 是库里还在的文件行的路径（按字典序）。
func (e *env) liveRows() []string {
	e.t.Helper()
	rows, err := e.conn.Query(`SELECT path FROM submission_files WHERE purged_at IS NULL ORDER BY path`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// wantConsistent 断言盘上的正式文件和库里还在的行一一对应，tmp 里的文件都有会话。
func (e *env) wantConsistent() {
	e.t.Helper()
	sessions := map[string]bool{}
	rows, err := e.conn.Query(`SELECT id FROM upload_sessions`)
	if err != nil {
		e.t.Fatal(err)
	}
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		sessions[id] = true
	}
	rows.Close()
	var finals []string
	for _, f := range e.files() {
		if name, ok := strings.CutPrefix(f, "tmp/"); ok {
			if !sessions[name] {
				e.t.Errorf("没有会话的临时文件：%s", f)
			}
			continue
		}
		finals = append(finals, f)
	}
	if got, want := strings.Join(finals, ","), strings.Join(e.liveRows(), ","); got != want {
		e.t.Errorf("盘上的文件 %s 和库里的行 %s 对不上", got, want)
	}
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// ───────────────────────── 样本文件 ─────────────────────────

// pngCache 存编好的样本图（[2]int{宽, 高} → 字节）：同样大小的图每次编出来都一样，几十个测试反复编同样大的图，竞态检测下纯 Go
// 的 PNG 编码很慢（b125）。取出来的是一份拷贝，调用方改了也不影响别人。
var pngCache sync.Map

func pngBytes(t testing.TB, w, h int) []byte {
	t.Helper()
	key := [2]int{w, h}
	if b, ok := pngCache.Load(key); ok {
		return bytes.Clone(b.([]byte))
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	pngCache.Store(key, bytes.Clone(b.Bytes()))
	return b.Bytes()
}

func jpegBytes(t testing.TB, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// zipBytes 打一个 zip：entries 是"路径 → 内容"（按路径的顺序写入）。
func zipBytes(t testing.TB, entries map[string]string) []byte {
	t.Helper()
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, n := range names {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(entries[n])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func manifest(name, uuid string) string {
	return `{"format_version": 2, "header": {"name": "` + name + `", "uuid": "` + uuid + `", "version": [1, 0, 0]},
		"modules": [{"type": "data", "uuid": "x", "version": [1, 0, 0]}]}`
}

// mp4Opts 是造一个最小 MP4 的参数。
type mp4Opts struct {
	timescale  uint32
	duration   uint64 // 按 timescale
	codec      string
	width      int
	height     int
	moovAtEnd  bool
	rotate90   bool
	mdatBytes  int
	audioFirst bool // 先放一条音频轨
	version1   bool // mvhd、tkhd 用 64 位的版本
}

func defaultMP4() mp4Opts {
	return mp4Opts{timescale: 1000, duration: 30_000, codec: "avc1", width: 1920, height: 1080, mdatBytes: 1000}
}

func mp4Box(typ string, payload ...[]byte) []byte {
	var body []byte
	for _, p := range payload {
		body = append(body, p...)
	}
	out := make([]byte, 8, 8+len(body))
	binary.BigEndian.PutUint32(out, uint32(8+len(body)))
	copy(out[4:], typ)
	return append(out, body...)
}

func u32(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
func u64(v uint64) []byte { b := make([]byte, 8); binary.BigEndian.PutUint64(b, v); return b }
func u16(v uint16) []byte { b := make([]byte, 2); binary.BigEndian.PutUint16(b, v); return b }

func mp4Bytes(o mp4Opts) []byte {
	ftyp := mp4Box("ftyp", []byte("isom"), u32(512), []byte("isomiso2avc1mp41"))
	var mvhd []byte
	if o.version1 {
		mvhd = mp4Box("mvhd", []byte{1, 0, 0, 0}, u64(0), u64(0), u32(o.timescale), u64(o.duration), make([]byte, 80))
	} else {
		mvhd = mp4Box("mvhd", []byte{0, 0, 0, 0}, u32(0), u32(0), u32(o.timescale), u32(uint32(o.duration)), make([]byte, 80))
	}
	matrix := make([]byte, 36)
	if o.rotate90 { // a=0 b=1 c=-1 d=0
		binary.BigEndian.PutUint32(matrix[4:], 0x00010000)
		binary.BigEndian.PutUint32(matrix[12:], 0xFFFF0000)
	} else {
		binary.BigEndian.PutUint32(matrix[0:], 0x00010000)
		binary.BigEndian.PutUint32(matrix[16:], 0x00010000)
	}
	binary.BigEndian.PutUint32(matrix[32:], 0x40000000)
	var tkhd []byte
	if o.version1 {
		tkhd = mp4Box("tkhd", []byte{1, 0, 0, 3}, u64(0), u64(0), u32(1), u32(0), u64(o.duration), make([]byte, 8),
			make([]byte, 8), matrix, u32(uint32(o.width)<<16), u32(uint32(o.height)<<16))
	} else {
		tkhd = mp4Box("tkhd", []byte{0, 0, 0, 3}, u32(0), u32(0), u32(1), u32(0), u32(uint32(o.duration)), make([]byte, 8),
			make([]byte, 8), matrix, u32(uint32(o.width)<<16), u32(uint32(o.height)<<16))
	}
	visual := mp4Box(o.codec, make([]byte, 6), u16(1), make([]byte, 16), u16(uint16(o.width)), u16(uint16(o.height)),
		make([]byte, 50))
	stsd := mp4Box("stsd", u32(0), u32(1), visual)
	stbl := mp4Box("stbl", stsd)
	minf := mp4Box("minf", stbl)
	hdlr := mp4Box("hdlr", u32(0), u32(0), []byte("vide"), make([]byte, 13))
	mdia := mp4Box("mdia", mp4Box("mdhd", make([]byte, 24)), hdlr, minf)
	trak := mp4Box("trak", tkhd, mdia)
	var tracks []byte
	if o.audioFirst {
		ahdlr := mp4Box("hdlr", u32(0), u32(0), []byte("soun"), make([]byte, 13))
		tracks = append(tracks, mp4Box("trak", mp4Box("mdia", ahdlr))...)
	}
	tracks = append(tracks, trak...)
	moov := mp4Box("moov", mvhd, tracks)
	mdat := mp4Box("mdat", make([]byte, o.mdatBytes))
	if o.moovAtEnd {
		return bytes.Join([][]byte{ftyp, mdat, moov}, nil)
	}
	return bytes.Join([][]byte{ftyp, moov, mdat}, nil)
}

// readFile 读暂存目录里的一个文件。
func (e *env) readFile(rel string) []byte {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.dir, filepath.FromSlash(rel)))
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func appendFile(t *testing.T, e *env, rel string, data []byte) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(e.dir, filepath.FromSlash(rel)), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
}

func truncateFile(t *testing.T, e *env, rel string, size int64) {
	t.Helper()
	if err := os.Truncate(filepath.Join(e.dir, filepath.FromSlash(rel)), size); err != nil {
		t.Fatal(err)
	}
}

func removeFile(t *testing.T, e *env, rel string) {
	t.Helper()
	if err := os.Remove(filepath.Join(e.dir, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
}

func jsonStr(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// patch 是改资料的请求：键、值（字符串）成对给。
func patch(kv ...string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = jsonStr(kv[i+1])
	}
	return out
}

// fillAndSubmit 让提交人填上作品名和详情，再提交审批（文件由调用方先传好）。
func (e *env) fillAndSubmit(id int64) *View {
	e.t.Helper()
	v := e.get(e.owner, id)
	v, err := e.s.UpdateForm(e.ctx, e.owner, id, v.Revision, patch(FieldItemName, "齿轮工坊", FieldInfo, "<p>介绍</p>"))
	if err != nil {
		e.t.Fatalf("改资料：%v", err)
	}
	v, err = e.s.Submit(e.ctx, e.owner, id, v.Revision)
	if err != nil {
		e.t.Fatalf("提交审批：%v", err)
	}
	return v
}
