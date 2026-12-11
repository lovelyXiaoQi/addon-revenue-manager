package submissions

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// 正常传完：分好几片，结束后文件挪到 uploads/<提交>/<文件>，SHA-256、大小、类型、meta 对，会话和临时文件没了，revision 加 1，
// 记了审计。
func TestUploadInChunks(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	data := zipBytes(t, map[string]string{"manifest.json": manifest("包", "u"), "big.bin": strings.Repeat("x", 300_000)})
	u, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RolePackage, Name: `C:\fakepath\组件.mcpack`, Size: int64(len(data)),
		SHA256: strings.ToUpper(sum(data))})
	if err != nil {
		t.Fatal(err)
	}
	if u.Name != "组件.mcpack" || u.Received != 0 || u.ExpiresAt != e.clock.Now().Add(SessionIdle).Unix() || len(u.ID) != 43 {
		t.Fatalf("会话：%+v", u)
	}
	const chunk = 100_000
	for off := 0; off < len(data); off += chunk {
		end := min(off+chunk, len(data))
		res, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, int64(off), bytes.NewReader(data[off:end]))
		if err != nil || res.Received != int64(end) || res.Size != int64(len(data)) {
			t.Fatalf("偏移 %d：%+v %v", off, res, err)
		}
	}
	st, err := e.s.Status(e.ctx, e.owner, u.ID)
	if err != nil || st.Received != int64(len(data)) {
		t.Fatalf("进度：%+v %v", st, err)
	}
	f, rev, err := e.s.Complete(e.ctx, e.owner, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if f.SHA256 != sum(data) || f.Size != int64(len(data)) || f.ContentType != "application/zip" || f.Name != "组件.mcpack" ||
		f.Path != itoa(sub.ID)+"/"+itoa(f.ID) || rev != sub.Revision+1 || !strings.Contains(string(f.Meta), `"entries":2`) {
		t.Fatalf("文件：%+v rev %d", f, rev)
	}
	if !bytes.Equal(e.readFile(f.Path), data) {
		t.Fatal("正式文件的内容不对")
	}
	if n := e.count(`SELECT COUNT(*) FROM upload_sessions`); n != 0 {
		t.Fatalf("会话还在：%d", n)
	}
	e.wantConsistent()
	if got := e.files(); len(got) != 1 || got[0] != f.Path {
		t.Fatalf("暂存目录：%v", got)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND target = ? AND detail LIKE '%"role":"package"%'`,
		ActionFileAdded, itoa(sub.ID)); n != 1 {
		t.Fatal("应记审计")
	}
	// 会话结束了：再问、再传、再结束都是 404。
	if _, err := e.s.Status(e.ctx, e.owner, u.ID); !isNotFound(err) {
		t.Fatalf("结束后的会话：%v", err)
	}
}

func isNotFound(err error) bool {
	var ae interface{ Error() string }
	return err != nil && errors.As(err, &ae) && strings.Contains(err.Error(), "不存在")
}

// 偏移不对：比已收到的多（跳了一段）、比已收到的少又不是重发同一片，都回 409 upload_offset 带已收到的字节数；同一片重发
// （偏移 + 长度 = 已收到、内容一样）原样回答，不重复追加。
func TestUploadOffsets(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	data := pngBytes(t, 300, 300)
	u, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleDetailImage, Name: "a.png", Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	half := len(data) / 2
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 10, bytes.NewReader(data[10:half])); !isOffset(err, 0) {
		t.Fatalf("跳过开头：%v", err)
	}
	if res, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data[:half])); err != nil || res.Received != int64(half) {
		t.Fatalf("第一片：%+v %v", res, err)
	}
	// 同一片重发（回答丢了，客户端又发了一遍）：原样回答。
	if res, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data[:half])); err != nil || res.Received != int64(half) {
		t.Fatalf("重发同一片：%+v %v", res, err)
	}
	// 偏移对、内容不一样：不是同一片。
	other := append([]byte(nil), data[:half]...)
	other[5] ^= 0xFF
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(other)); !isOffset(err, int64(half)) {
		t.Fatalf("内容不一样的重发：%v", err)
	}
	// 和已收到的部分重叠一半：409，从已收到的地方续。
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, int64(half-10), bytes.NewReader(data[half-10:])); !isOffset(err, int64(half)) {
		t.Fatalf("重叠：%v", err)
	}
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, int64(half+1), bytes.NewReader(data[half+1:])); !isOffset(err, int64(half)) {
		t.Fatalf("跳一个字节：%v", err)
	}
	// 没传完就结束：409 upload_incomplete 带已收到的。
	if _, _, err := e.s.Complete(e.ctx, e.owner, u.ID); !isIncomplete(err, int64(half)) {
		t.Fatalf("没传完就结束：%v", err)
	}
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, int64(half), bytes.NewReader(data[half:])); err != nil {
		t.Fatal(err)
	}
	f, _, err := e.s.Complete(e.ctx, e.owner, u.ID)
	if err != nil || f.SHA256 != sum(data) {
		t.Fatalf("结束：%+v %v", f, err)
	}
	if !bytes.Equal(e.readFile(f.Path), data) {
		t.Fatal("重发不应重复追加")
	}
}

func isOffset(err error, received int64) bool {
	var oe *OffsetError
	return errors.As(err, &oe) && oe.Received == received && strings.Contains(oe.app.Code, "upload_offset")
}

func isIncomplete(err error, received int64) bool {
	var oe *OffsetError
	return errors.As(err, &oe) && oe.Received == received && oe.app.Code == "upload_incomplete"
}

// 收到的超过声明的大小（声明小、实际大）：413 upload_exceeds_size，这一片不收下；一片超过 4 MiB：413 chunk_too_large；
// 空的一片 400。
func TestUploadSizeChecks(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	data := append([]byte("<html><script>alert(1)</script></html>"), make([]byte, 200)...) // 冒充 .png 的 HTML
	u, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: int64(len(data) - 10)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data))
	wantCode(t, err, "upload_exceeds_size")
	if st, _ := e.s.Status(e.ctx, e.owner, u.ID); st.Received != 0 {
		t.Fatalf("超了的那一片不该收下：%d", st.Received)
	}
	_, err = e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(nil))
	wantCode(t, err, "empty_chunk")
	// 收满声明的大小以后再来一个字节也是超了。
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data[:len(data)-10])); err != nil {
		t.Fatal(err)
	}
	_, err = e.s.WriteChunk(e.ctx, e.owner, u.ID, int64(len(data)-10), bytes.NewReader(data[len(data)-10:]))
	wantCode(t, err, "upload_exceeds_size")
	// 收满了：内容是 HTML，结束时检查不合格，会话作废、临时文件删掉。
	_, _, err = e.s.Complete(e.ctx, e.owner, u.ID)
	wantCode(t, err, "file_rejected")
	if n := e.count(`SELECT COUNT(*) FROM upload_sessions`); n != 0 || len(e.files()) != 0 {
		t.Fatalf("不合格的会话应作废：%d %v", n, e.files())
	}

	big, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RolePackage, Name: "a.zip", Size: 10 << 20})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.s.WriteChunk(e.ctx, e.owner, big.ID, 0, bytes.NewReader(make([]byte, MaxChunkSize+1)))
	wantCode(t, err, "chunk_too_large")
	if res, err := e.s.WriteChunk(e.ctx, e.owner, big.ID, 0, bytes.NewReader(make([]byte, MaxChunkSize))); err != nil ||
		res.Received != MaxChunkSize {
		t.Fatalf("正好 4 MiB 的一片：%+v %v", res, err)
	}
}

// 读到一半断了：这一片不收下（截回去），从原来的偏移重发。
func TestUploadInterruptedChunk(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	data := pngBytes(t, 200, 200)
	u, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: int64(len(data))})
	broken := io.MultiReader(bytes.NewReader(data[:100]), errReader{})
	_, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, broken)
	wantCode(t, err, "upload_interrupted")
	if st, _ := e.s.Status(e.ctx, e.owner, u.ID); st.Received != 0 {
		t.Fatalf("没传完的一片不该收下：%d", st.Received)
	}
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if f, _, err := e.s.Complete(e.ctx, e.owner, u.ID); err != nil || f.SHA256 != sum(data) {
		t.Fatalf("%+v %v", f, err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("连接断了") }

// 声明了 SHA-256、收到的对不上：422 checksum_mismatch，会话作废。
func TestUploadChecksumMismatch(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	data := pngBytes(t, 50, 50)
	wrong := sum([]byte("别的"))
	u, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: int64(len(data)), SHA256: wrong})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.s.Complete(e.ctx, e.owner, u.ID)
	wantCode(t, err, "checksum_mismatch")
	if n := e.count(`SELECT COUNT(*) FROM upload_sessions`); n != 0 || len(e.files()) != 0 {
		t.Fatal("会话应作废")
	}
	_, err = e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: 10, SHA256: "xyz"})
	wantCode(t, err, "bad_sha256")
}

// 会话一小时没有进度就过期：再用是 410 upload_expired（顺手删掉）；每传一片顺延到一小时之后。
func TestUploadSessionExpiry(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	data := pngBytes(t, 50, 50)
	u, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: int64(len(data))})
	e.clock.Advance(SessionIdle - time.Minute)
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data[:10])); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(SessionIdle - time.Minute) // 传过一片，顺延了
	if st, err := e.s.Status(e.ctx, e.owner, u.ID); err != nil || st.Received != 10 {
		t.Fatalf("%+v %v", st, err)
	}
	e.clock.Advance(2 * time.Minute)
	_, err := e.s.Status(e.ctx, e.owner, u.ID)
	wantCode(t, err, "upload_expired")
	if n := e.count(`SELECT COUNT(*) FROM upload_sessions`); n != 0 || len(e.files()) != 0 {
		t.Fatal("过期的会话应删掉")
	}
}

// 联调：建会话时过期时刻是一小时之后，每传一片续到一小时之后，但从建会话算起最长 24 小时。
func TestUploadSessionIdleAndMaxAge(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	size := int64(100)
	u, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: size})
	if err != nil || SessionIdle != time.Hour || u.ExpiresAt != e.clock.Now().Add(time.Hour).Unix() {
		t.Fatalf("%+v %v", u, err)
	}
	created := e.clock.Now()
	for i := int64(0); i < 30; i++ {
		e.clock.Advance(59 * time.Minute)
		if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, i, bytes.NewReader([]byte{1})); err != nil {
			if e.clock.Now().Before(created.Add(SessionMaxAge)) {
				t.Fatalf("第 %d 片：%v", i, err)
			}
			wantCode(t, err, "upload_expired")
			return
		}
		st, _ := e.s.Status(e.ctx, e.owner, u.ID)
		want := min(e.clock.Now().Add(SessionIdle).Unix(), created.Add(SessionMaxAge).Unix())
		if st.ExpiresAt != want {
			t.Fatalf("第 %d 片之后过期时刻 %d，want %d", i, st.ExpiresAt, want)
		}
	}
	t.Fatal("活满 24 小时应过期")
}

// 会话只有建它的人能用：别人用同一个编号是 404；编号的写法不对也是 404。
func TestUploadSessionOwner(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	u, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: 10})
	for _, f := range []func() error{
		func() error { _, err := e.s.Status(e.ctx, e.other, u.ID); return err },
		func() error { _, err := e.s.WriteChunk(e.ctx, e.other, u.ID, 0, strings.NewReader("x")); return err },
		func() error { _, _, err := e.s.Complete(e.ctx, e.other, u.ID); return err },
		func() error { return e.s.Abandon(e.ctx, e.other, u.ID) },
		func() error { _, err := e.s.Status(e.ctx, e.owner, "short"); return err },
		func() error { _, err := e.s.Status(e.ctx, e.owner, strings.Repeat("A", 43)); return err },
	} {
		wantCode(t, f(), "not_found")
	}
	// 别人的草稿不能建会话（看不到 → 404；看得到但不是提交人 → 403）。
	_, err := e.s.Begin(e.ctx, e.other, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: 10})
	wantCode(t, err, "not_found")
	_, err = e.s.Begin(e.ctx, e.boss, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: 10})
	wantCode(t, err, "forbidden")
	if err := e.s.Abandon(e.ctx, e.owner, u.ID); err != nil {
		t.Fatal(err)
	}
	_, err = e.s.Status(e.ctx, e.owner, u.ID)
	wantCode(t, err, "not_found")
}

// 进程重启（重新打开一个 Store）后续传：SHA-256 从库里的中间状态接着算；中间状态读不出来时重读已收到的部分。
func TestUploadResumeAfterRestart(t *testing.T) {
	for _, broken := range []bool{false, true} {
		e := newEnv(t)
		sub := e.newDraft(e.owner, KindNew, 0)
		data := mp4Bytes(defaultMP4())
		u, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleVideo, Name: "v.mp4", Size: int64(len(data)), SHA256: sum(data)})
		half := len(data) / 2
		if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data[:half])); err != nil {
			t.Fatal(err)
		}
		e.s.Close()
		if broken {
			e.exec(`UPDATE upload_sessions SET hash_state = X'00'`)
		}
		e.s = e.newStore()
		if st, err := e.s.Recover(e.ctx); err != nil || st != (RecoverStats{}) {
			t.Fatalf("收拾：%+v %v", st, err)
		}
		st, err := e.s.Status(e.ctx, e.owner, u.ID)
		if err != nil || st.Received != int64(half) {
			t.Fatalf("重启后的进度：%+v %v", st, err)
		}
		if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, int64(half), bytes.NewReader(data[half:])); err != nil {
			t.Fatal(err)
		}
		f, _, err := e.s.Complete(e.ctx, e.owner, u.ID)
		if err != nil || f.SHA256 != sum(data) {
			t.Fatalf("中间状态坏了=%v：%+v %v", broken, f, err)
		}
	}
}

// 写完一片、还没记进库就崩了：临时文件比库里记的长，启动时截回去，再从库里记的偏移续传，结果对。临时文件比记的短（数据丢了）
// 或者没了：会话作废。没有会话的临时文件删掉。
func TestRecoverTrimsAndDropsSessions(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	data := pngBytes(t, 400, 400)
	long, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: int64(len(data))})
	if _, err := e.s.WriteChunk(e.ctx, e.owner, long.ID, 0, bytes.NewReader(data[:100])); err != nil {
		t.Fatal(err)
	}
	digest, _ := sessionDigest(long.ID)
	appendFile(t, e, tmpPath(digest), data[100:300]) // 第二片写到盘上了，库里还是 100
	short, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleVideoCover, Name: "c.png", Size: 1000})
	if _, err := e.s.WriteChunk(e.ctx, e.owner, short.ID, 0, bytes.NewReader(make([]byte, 500))); err != nil {
		t.Fatal(err)
	}
	shortDigest, _ := sessionDigest(short.ID)
	truncateFile(t, e, tmpPath(shortDigest), 200)
	appendFile(t, e, tmpPath(strings.Repeat("ab", 32)), []byte("孤儿"))
	e.s.Close()

	e.s = e.newStore()
	st, err := e.s.Recover(e.ctx)
	if err != nil || st.TrimmedSessions != 1 || st.BrokenSessions != 1 || st.OrphanTemps != 1 {
		t.Fatalf("收拾：%+v %v", st, err)
	}
	e.wantConsistent()
	if _, err := e.s.Status(e.ctx, e.owner, short.ID); !isNotFound(err) {
		t.Fatalf("数据丢了的会话应作废：%v", err)
	}
	if _, err := e.s.WriteChunk(e.ctx, e.owner, long.ID, 100, bytes.NewReader(data[100:])); err != nil {
		t.Fatal(err)
	}
	if f, _, err := e.s.Complete(e.ctx, e.owner, long.ID); err != nil || f.SHA256 != sum(data) {
		t.Fatalf("%+v %v", f, err)
	}
}

// 结束时崩在挪文件之前、之后（提交之前）、提交之后（删旧文件之前）：重新打开、收拾之后不留孤儿文件、不留指向不存在的文件的行；
// 崩在挪之前的可以再结束一次，崩在挪之后的会话作废（重新上传），崩在提交之后的新文件在、旧文件删掉。
func TestCompleteCrashRecovery(t *testing.T) {
	for _, stage := range []string{"before-rename", "after-rename", "after-commit"} {
		t.Run(stage, func(t *testing.T) {
			e := newEnv(t)
			sub := e.newDraft(e.owner, KindNew, 0)
			old := e.mustUpload(e.owner, sub.ID, RoleProof, nil, "旧.png", pngBytes(t, 10, 10))
			data := pngBytes(t, 20, 20)
			u, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "新.png", Size: int64(len(data))})
			if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data)); err != nil {
				t.Fatal(err)
			}
			e.s.hook = func(s string) {
				if s == stage {
					panic("模拟进程崩掉")
				}
			}
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("应该崩在 " + stage)
					}
				}()
				_, _, _ = e.s.Complete(e.ctx, e.owner, u.ID)
			}()
			e.s.Close()

			e.s = e.newStore()
			if _, err := e.s.Recover(e.ctx); err != nil {
				t.Fatal(err)
			}
			e.wantConsistent()
			files := e.get(e.owner, sub.ID).Files
			switch stage {
			case "before-rename":
				if len(files) != 1 || files[0].ID != old.ID {
					t.Fatalf("什么都不该变：%+v", files)
				}
				f, _, err := e.s.Complete(e.ctx, e.owner, u.ID)
				if err != nil || f.SHA256 != sum(data) {
					t.Fatalf("可以再结束一次：%v", err)
				}
				e.wantConsistent()
			case "after-rename":
				if len(files) != 1 || files[0].ID != old.ID || !files[0].Live() {
					t.Fatalf("旧文件还在：%+v", files)
				}
				if _, err := e.s.Status(e.ctx, e.owner, u.ID); !isNotFound(err) {
					t.Fatalf("临时文件没了的会话作废：%v", err)
				}
			case "after-commit":
				if len(files) != 1 || files[0].ID == old.ID || files[0].SHA256 != sum(data) {
					t.Fatalf("新文件替换了旧的：%+v", files)
				}
			}
		})
	}
}

// 文件被人在外面删了：启动时这一行记成已清掉（记审计），提交审批被拦下（file_missing）。
func TestRecoverMarksMissingFiles(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	f := e.mustUpload(e.owner, sub.ID, RolePackage, nil, "a.zip", zipBytes(t, map[string]string{"a": "1"}))
	removeFile(t, e, f.Path)
	st, err := e.s.Recover(e.ctx)
	if err != nil || st.MissingFiles != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	e.wantConsistent()
	v := e.get(e.owner, sub.ID)
	if v.Files[0].Live() || !contains(v.Blockers, "file_missing") {
		t.Fatalf("%+v %v", v.Files[0], v.Blockers)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND username = 'system'`, ActionFileMissing); n != 1 {
		t.Fatal("应记审计")
	}
	// 再传同一个位置就替换掉丢了的那一行。
	e.mustUpload(e.owner, sub.ID, RolePackage, nil, "b.zip", zipBytes(t, map[string]string{"b": "1"}))
	if v := e.get(e.owner, sub.ID); len(v.Files) != 1 || !v.Files[0].Live() {
		t.Fatalf("%+v", v.Files)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// 替换：同一个位置再传，旧行和旧文件删掉；详情插图不替换，最多 20 个；删文件时详情里的引用一起去掉。
func TestReplaceAndDetailImages(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	a := e.mustUpload(e.owner, sub.ID, RoleVideoCover, nil, "a.png", pngBytes(t, 992, 558))
	b := e.mustUpload(e.owner, sub.ID, RoleVideoCover, nil, "b.png", pngBytes(t, 992, 558))
	if v := e.get(e.owner, sub.ID); len(v.Files) != 1 || v.Files[0].ID != b.ID {
		t.Fatalf("%+v", v.Files)
	}
	e.wantConsistent()
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND detail LIKE ?`, ActionFileAdded,
		`%"replaced":`+itoa(a.ID)+`%`); n != 1 {
		t.Fatal("替换应记在审计里")
	}
	// 宣传图按图位：不同图位各一张，同一图位替换。
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(1), "1.png", pngBytes(t, 10, 10))
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(2), "2.png", pngBytes(t, 10, 10))
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(1), "1b.png", pngBytes(t, 10, 10))
	if n := e.count(`SELECT COUNT(*) FROM submission_files WHERE role = 'image'`); n != 2 {
		t.Fatalf("宣传图 %d 张", n)
	}
	var detail []*File
	for i := 0; i < MaxDetailImages; i++ {
		detail = append(detail, e.mustUpload(e.owner, sub.ID, RoleDetailImage, nil, "d.png", pngBytes(t, 5, 5)))
	}
	_, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleDetailImage, Name: "d.png", Size: 10})
	wantCode(t, err, "too_many_files")
	// 详情里引用两张插图，删掉其中一张：引用跟着去掉。
	cur := e.get(e.owner, sub.ID)
	info := `<p>介绍<img src="` + ImageRef(detail[0].ID) + `"><img src="` + ImageRef(detail[1].ID) + `"></p>`
	v, err := e.s.UpdateForm(e.ctx, e.owner, sub.ID, cur.Revision, patch(FieldInfo, info))
	if err != nil {
		t.Fatal(err)
	}
	rev, err := e.s.DeleteFile(e.ctx, e.owner, sub.ID, detail[0].ID)
	if err != nil || rev != v.Revision+1 {
		t.Fatalf("删文件：%d %v", rev, err)
	}
	if got := e.get(e.owner, sub.ID).Form.str(FieldInfo); got != `<p>介绍<img src="`+ImageRef(detail[1].ID)+`"></p>` {
		t.Fatalf("详情：%s", got)
	}
	e.wantConsistent()
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, ActionFileDeleted); n != 1 {
		t.Fatal("删文件应记审计")
	}
	_, err = e.s.DeleteFile(e.ctx, e.owner, sub.ID, detail[0].ID)
	wantCode(t, err, "not_found")
}

// 上限：单个文件（建会话时按声明的）、一份提交合计、全站合计；收的时候按实际的再挡（结束时）。
func TestUploadLimits(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	for role, limit := range map[string]int64{RolePackage: MaxPackageBytes, RoleVideo: MaxVideoBytes, RoleProof: MaxImageBytes} {
		name := map[string]string{RolePackage: "a.zip", RoleVideo: "a.mp4", RoleProof: "a.png"}[role]
		_, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: role, Name: name, Size: limit + 1})
		wantCode(t, err, "file_too_large")
		if _, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: role, Name: name, Size: limit}); err != nil {
			t.Fatalf("%s 正好上限：%v", role, err)
		}
	}
	// 一份提交合计（进行中的会话按声明的大小算）：资源包 200 + 视频 50 + 证明 10 + 封面 10 + 插图 10×3 = 300 MiB 正好，再多一个字节就超。
	for i := 0; i < 3; i++ {
		if _, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleDetailImage, Name: "d.png", Size: MaxImageBytes}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleVideoCover, Name: "c.png", Size: MaxImageBytes}); err != nil {
		t.Fatal(err)
	}
	_, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleDetailImage, Name: "d.png", Size: 1})
	wantCode(t, err, "submission_too_large")
	// 全站：别的提交占满 8 GiB（直接写行，模拟）。
	other := e.newDraft(e.other, KindNew, 0)
	e.exec(`INSERT INTO submission_files (submission_id, role, name, size, sha256, content_type, path, uploaded_at)
		VALUES (?, 'package', 'x.zip', ?, ?, 'application/zip', 'x', 0)`, other.ID, MaxStorageBytes-MaxSubmissionBytes, strings.Repeat("0", 64))
	sub2 := e.newDraft(e.owner, KindNew, 0)
	_, err = e.s.Begin(e.ctx, e.owner, sub2.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: 1})
	wantCode(t, err, "storage_full")

	// 结束时按实际的再挡：建会话时还有地方，结束前这份提交的地方被占了（直接写一行来模拟）。
	e.exec(`DELETE FROM submission_files WHERE path = 'x'`)
	e.exec(`DELETE FROM upload_sessions`)
	data := pngBytes(t, 30, 30)
	u, err := e.s.Begin(e.ctx, e.owner, sub2.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO submission_files (submission_id, role, name, size, sha256, content_type, path, uploaded_at)
		VALUES (?, 'package', 'x.zip', ?, ?, 'application/zip', 'y', 0)`, sub2.ID, MaxSubmissionBytes-10, strings.Repeat("0", 64))
	_, _, err = e.s.Complete(e.ctx, e.owner, u.ID)
	wantCode(t, err, "submission_too_large")
	// 会话还在：腾出地方之后可以再结束一次。
	e.exec(`DELETE FROM submission_files WHERE path = 'y'`)
	if _, _, err := e.s.Complete(e.ctx, e.owner, u.ID); err != nil {
		t.Fatal(err)
	}
}

// 建会话时的参数检查。
func TestBeginValidation(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	for code, in := range map[string]BeginInput{
		"bad_role":      {Role: "exe", Name: "a.exe", Size: 1},
		"bad_slot":      {Role: RoleImage, Name: "a.png", Size: 1},
		"bad_name":      {Role: RoleProof, Name: "  ", Size: 1},
		"bad_file_type": {Role: RolePackage, Name: "a.rar", Size: 1},
		"bad_size":      {Role: RoleProof, Name: "a.png", Size: 0},
	} {
		_, err := e.s.Begin(e.ctx, e.owner, sub.ID, in)
		wantCode(t, err, code)
	}
	_, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Slot: slotPtr(1), Name: "a.png", Size: 1})
	wantCode(t, err, "bad_slot")
	_, err = e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleImage, Slot: slotPtr(100000), Name: "a.png", Size: 1})
	wantCode(t, err, "bad_slot")
	// 真机的轮播图编号 1001–1005：在范围里（图位配置还没读到时不按图位查）。
	if _, err = e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleImage, Slot: slotPtr(1001), Name: "a.png", Size: 1}); err != nil {
		t.Fatalf("图位 1001：%v", err)
	}
	_, err = e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a\nb.png", Size: 1})
	wantCode(t, err, "bad_name")
	// 同一个位置再建会话：旧的作废。
	first, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: 10})
	if _, err := e.s.WriteChunk(e.ctx, e.owner, first.ID, 0, strings.NewReader("12345")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "b.png", Size: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Status(e.ctx, e.owner, first.ID); !isNotFound(err) {
		t.Fatalf("旧会话应作废：%v", err)
	}
	e.wantConsistent()
}

// 提交审批之后（冻结）不能再传、不能再结束、不能删文件。
func TestUploadFrozenAfterSubmit(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	pkg := e.mustUpload(e.owner, sub.ID, RolePackage, nil, "a.zip", zipBytes(t, map[string]string{"a": "1"}))
	data := pngBytes(t, 10, 10)
	u, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: int64(len(data))})
	v := e.fillAndSubmit(sub.ID)
	_, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data))
	wantCode(t, err, "bad_state")
	_, _, err = e.s.Complete(e.ctx, e.owner, u.ID)
	wantCode(t, err, "upload_incomplete")
	_, err = e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: 1})
	wantCode(t, err, "bad_state")
	_, err = e.s.DeleteFile(e.ctx, e.owner, sub.ID, pkg.ID)
	wantCode(t, err, "bad_state")
	if v.State != StatePending {
		t.Fatal(v.State)
	}
}

// 并发上限：同一个用户一片、全站两片，多的 429 upload_busy 带 retry_after；放回之后又能拿到。
func TestGate(t *testing.T) {
	g := NewGate(1, 2)
	r1, err := g.Acquire(1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.Acquire(1)
	wantCode(t, err, "upload_busy")
	var re *RetryError
	if !errors.As(err, &re) || re.RetryAfterSeconds() < 1 {
		t.Fatalf("应带 retry_after：%v", err)
	}
	r2, err := g.Acquire(2)
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.Acquire(3)
	wantCode(t, err, "upload_busy")
	r1()
	r1() // 放两次只算一次
	r3, err := g.Acquire(3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Acquire(1); err == nil {
		t.Fatal("全站已经两片在传")
	}
	r2()
	r3()
	if _, err := g.Acquire(1); err != nil {
		t.Fatal(err)
	}
}
