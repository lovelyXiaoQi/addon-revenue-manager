package submissions

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// 评审 M2：按人的上限。没结束的提交 MaxOpenSubmissionsPerUser 份；撤销一份之后又能建。有审批权的人也一样。
func TestQuotaOpenSubmissions(t *testing.T) {
	e := newEnv(t)
	var first *View
	for i := 0; i < MaxOpenSubmissionsPerUser; i++ {
		v := e.newDraft(e.owner, KindNew, 0)
		if first == nil {
			first = v
		}
	}
	_, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindNew, AccountID: 1, Platform: "pe"})
	wantCode(t, err, "quota_exceeded")
	if !strings.Contains(err.Error(), "10 份") {
		t.Fatalf("说明里要有现在多少、上限多少：%v", err)
	}
	if _, err := e.s.Cancel(e.ctx, e.owner, first.ID, first.Revision, "", false); err != nil {
		t.Fatal(err)
	}
	e.newDraft(e.owner, KindNew, 0)
	// 别人不受他的额度影响；审批人自己的额度也一样算。
	e.newDraft(e.other, KindNew, 0)
	for i := 0; i < MaxOpenSubmissionsPerUser; i++ {
		e.newDraft(e.boss, KindNew, 0)
	}
	_, err = e.s.Create(e.ctx, e.boss, CreateInput{Kind: KindNew, AccountID: 1, Platform: "pe"})
	wantCode(t, err, "quota_exceeded")
}

// 复查 N1：按人的上限只算草稿、已退回、待审批的。批准满 10 份之后还能建、还能传；已批准的文件不算个人字节，但照旧算全站的；
// 待审批的算个人份数。
func TestQuotaIgnoresApproved(t *testing.T) {
	e := newEnv(t)
	var approved []*View
	for i := 0; i < MaxOpenSubmissionsPerUser; i++ {
		approved = append(approved, e.inState(StateApproved))
	}
	sub := e.newDraft(e.owner, KindNew, 0)
	e.mustUpload(e.owner, sub.ID, RolePackage, nil, "a.zip", zipBytes(t, map[string]string{"a": "1"}))
	// 一份已批准的资源包记成 1 GiB：个人照样能开 50 MiB 的会话。
	e.exec(`UPDATE submission_files SET size = ? WHERE submission_id = ?`, MaxBytesPerUser, approved[0].ID)
	if _, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleVideo, Name: "v.mp4", Size: MaxVideoBytes}); err != nil {
		t.Fatalf("已批准的不算个人字节：%v", err)
	}
	// 已批准的照旧算全站：记到正好 8 GiB 之后再开会话 409 storage_full。
	e.exec(`UPDATE submission_files SET size = ? WHERE submission_id = ?`, MaxStorageBytes-MaxBytesPerUser, approved[1].ID)
	_, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "p.png", Size: 1 << 20})
	wantCode(t, err, "storage_full")
	if _, all, err := usage(e.ctx, e.conn, sub.ID, nil, "", e.clock.Now().Unix()); err != nil || all < MaxStorageBytes {
		t.Fatalf("全站：%d %v", all, err)
	}
	e.exec(`UPDATE submission_files SET size = 100 WHERE submission_id IN (?, ?)`, approved[0].ID, approved[1].ID)

	// 待审批的算个人份数：草稿 8 份 + 待审批 1 份 + 上面那份草稿 = 10，再建 409，说明里写清算的是哪些。
	for i := 0; i < MaxOpenSubmissionsPerUser-2; i++ {
		e.newDraft(e.owner, KindNew, 0)
	}
	e.inState(StatePending)
	_, err = e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindNew, AccountID: 1, Platform: "pe"})
	wantCode(t, err, "quota_exceeded")
	if !strings.Contains(err.Error(), "草稿、待审批、已退回的提交已有 10 份（每人最多 10 份）") {
		t.Fatalf("%v", err)
	}
}

// 进行中的会话每人 MaxUploadSessionsPerUser 个；过期了的在建新会话时先清掉（连同临时文件），不算。
func TestQuotaUploadSessions(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	var first *Upload
	for i := 0; i < MaxUploadSessionsPerUser; i++ {
		u, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleDetailImage, Name: "d.png", Size: 100})
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = u
			if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(make([]byte, 50))); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleDetailImage, Name: "d.png", Size: 100})
	wantCode(t, err, "quota_exceeded")
	// 别人不受影响。
	other := e.newDraft(e.other, KindNew, 0)
	if _, err := e.s.Begin(e.ctx, e.other, other.ID, BeginInput{Role: RoleProof, Name: "p.png", Size: 100}); err != nil {
		t.Fatal(err)
	}
	// 都过期了：建新会话时先清掉这个人自己过期的（行和临时文件），再算。
	e.clock.Advance(SessionIdle + time.Second)
	if _, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleDetailImage, Name: "d.png", Size: 100}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM upload_sessions WHERE user_id = ?`, userOwner); n != 1 {
		t.Fatalf("过期的应清掉：还剩 %d 个", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM upload_sessions WHERE user_id = ?`, userOther); n != 1 {
		t.Fatalf("别人过期的不归他清：%d", n)
	}
	firstDigest, _ := sessionDigest(first.ID)
	for _, f := range e.files() {
		if strings.Contains(f, firstDigest) {
			t.Fatal("过期会话的临时文件应删掉")
		}
	}
}

// 每人的字节合计 MaxBytesPerUser：他的文件加进行中的会话声明的大小。
func TestQuotaUserBytes(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		sub := e.newDraft(e.owner, KindNew, 0)
		if _, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RolePackage, Name: "a.zip", Size: MaxPackageBytes}); err != nil {
			t.Fatal(err)
		}
	}
	sub := e.newDraft(e.owner, KindNew, 0)
	_, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleVideo, Name: "v.mp4", Size: MaxVideoBytes})
	wantCode(t, err, "quota_exceeded")
	if !strings.Contains(err.Error(), "1 GiB") {
		t.Fatalf("说明：%v", err)
	}
	if _, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleVideo, Name: "v.mp4", Size: 24 << 20}); err != nil {
		t.Fatalf("正好 1 GiB：%v", err)
	}
}

// 过期而还没被清掉的会话按已收到的字节算进额度（临时文件还在盘上），不是一过期就不算了。
func TestExpiredSessionsStillCount(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	u, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "p.png", Size: 5000})
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(make([]byte, 1200))); err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now().Unix()
	subBytes, all, err := usage(e.ctx, e.conn, sub.ID, nil, "", now)
	if err != nil || subBytes != 5000 || all != 5000 {
		t.Fatalf("没过期按声明的：%d %d %v", subBytes, all, err)
	}
	e.clock.Advance(SessionIdle + time.Second)
	subBytes, all, err = usage(e.ctx, e.conn, sub.ID, nil, "", e.clock.Now().Unix())
	if err != nil || subBytes != 1200 || all != 1200 {
		t.Fatalf("过期了按已收到的：%d %d %v", subBytes, all, err)
	}
	// 每小时的清理收走它之后就不算了。
	if n, err := e.s.PruneSessions(e.ctx); err != nil || n != 1 {
		t.Fatalf("清理：%d %v", n, err)
	}
	if _, all, _ = usage(e.ctx, e.conn, sub.ID, nil, "", e.clock.Now().Unix()); all != 0 {
		t.Fatalf("清掉之后：%d", all)
	}
	e.wantConsistent()
}

// 一份提交的宣传图最多 MaxImagesPerSubmission 张（不同图位各一张；同一个图位是替换，不多算）。
func TestImagesPerSubmission(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	img := pngBytes(t, 4, 4)
	for i := 0; i < MaxImagesPerSubmission; i++ {
		e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(i), "i.png", img)
	}
	_, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleImage, Slot: slotPtr(500), Name: "i.png", Size: 10})
	wantCode(t, err, "too_many_files")
	// 同一个图位再传：替换，不算多出来的。
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(3), "i2.png", img)
}

// 评审 L2：批准、退回、撤销时作废这份提交上进行中的会话并删临时文件；撤回不动。
func TestTransitionsDropSessions(t *testing.T) {
	type step func(e *env, v *View) error
	cases := map[string]struct {
		from string
		do   step
		drop bool
	}{
		"撤销草稿": {StateDraft, func(e *env, v *View) error {
			_, err := e.s.Cancel(e.ctx, e.owner, v.ID, v.Revision, "", false)
			return err
		}, true},
		"退回": {StatePending, func(e *env, v *View) error { _, err := e.s.Return(e.ctx, e.boss, v.ID, v.Revision, "改"); return err }, true},
		"批准": {StatePending, func(e *env, v *View) error { _, err := e.s.Approve(e.ctx, e.boss, v.ID, v.Revision, ""); return err }, true},
		"撤回": {StatePending, func(e *env, v *View) error { _, err := e.s.Withdraw(e.ctx, e.owner, v.ID, v.Revision); return err }, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			sub := e.newDraft(e.owner, KindNew, 0)
			e.mustUpload(e.owner, sub.ID, RolePackage, nil, "a.zip", zipBytes(t, map[string]string{"a": "1"}))
			u, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleProof, Name: "p.png", Size: 100})
			if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(make([]byte, 10))); err != nil {
				t.Fatal(err)
			}
			v := e.get(e.owner, sub.ID)
			v, _ = e.s.UpdateForm(e.ctx, e.owner, sub.ID, v.Revision, patch(FieldItemName, "作品", FieldInfo, "<p>介绍</p>"))
			if c.from == StatePending {
				var err error
				if v, err = e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.do(e, v); err != nil {
				t.Fatal(err)
			}
			n := e.count(`SELECT COUNT(*) FROM upload_sessions WHERE submission_id = ?`, sub.ID)
			if c.drop != (n == 0) {
				t.Fatalf("会话还剩 %d 个", n)
			}
			e.wantConsistent()
		})
	}
}

// 补充：有审批权的人撤销别人的提交，不管哪个状态都要写原因（原因记在 review_note）；撤销已批准的还要身份确认；提交人撤销
// 自己的不用写。can.cancel_needs_note 跟着说。
func TestCancelNotes(t *testing.T) {
	for _, state := range []string{StateDraft, StatePending, StateReturned} {
		t.Run(state, func(t *testing.T) {
			e := newEnv(t)
			v := e.inState(state)
			if c := e.get(e.boss2, v.ID).Can; !c.Cancel || !c.CancelNeedsNote {
				t.Fatalf("审批人：%+v", c)
			}
			if c := e.get(e.owner, v.ID).Can; !c.Cancel || c.CancelNeedsNote {
				t.Fatalf("提交人：%+v", c)
			}
			_, err := e.s.Cancel(e.ctx, e.boss2, v.ID, v.Revision, " ", false)
			wantCode(t, err, "note_required")
			got, err := e.s.Cancel(e.ctx, e.boss2, v.ID, v.Revision, "重复了", false)
			if err != nil || got.ReviewNote != "重复了" || got.ReviewedBy == nil || *got.ReviewedBy != userBoss2 {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
	e := newEnv(t)
	v := e.inState(StateReturned)
	if _, err := e.s.Cancel(e.ctx, e.owner, v.ID, v.Revision, "", false); err != nil {
		t.Fatalf("提交人撤销自己的不用写原因：%v", err)
	}
}

// H1 的另一半：检查到一半进程没了（这里是检查之前崩掉），会话保留着；重新打开、收拾之后再结束一次，照常检查、照常结果。
func TestCrashDuringInspectionIsRetryable(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	data := zipBytes(t, map[string]string{"a": "1"})
	u, _ := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RolePackage, Name: "a.zip", Size: int64(len(data))})
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	e.s.hook = func(stage string) {
		if stage == "inspect" {
			panic("检查时进程没了")
		}
	}
	func() {
		defer func() { _ = recover() }()
		_, _, _ = e.s.Complete(e.ctx, e.owner, u.ID)
	}()
	e.s.Close()
	e.s = e.newStore()
	st, err := e.s.Recover(e.ctx)
	if err != nil || st != (RecoverStats{}) {
		t.Fatalf("收拾：%+v %v", st, err)
	}
	if f, _, err := e.s.Complete(e.ctx, e.owner, u.ID); err != nil || f.SHA256 != sum(data) {
		t.Fatalf("再结束一次：%+v %v", f, err)
	}
	e.wantConsistent()
}

// 进门检查全站同时最多 MaxConcurrentInspections 个，多的排队；ctx 结束了就不等了。
func TestInspectTurn(t *testing.T) {
	s := New(nil, t.TempDir())
	var releases []func()
	for i := 0; i < MaxConcurrentInspections; i++ {
		r, err := s.inspectTurn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, r)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.inspectTurn(ctx); err == nil {
		t.Fatal("名额满了应该排队，等到 ctx 结束")
	}
	got := make(chan error, 1)
	go func() {
		r, err := s.inspectTurn(context.Background())
		if r != nil {
			r()
		}
		got <- err
	}()
	releases[0]()
	releases[0]() // 放两次只算一次
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("放回名额之后排队的应拿到")
	}
	releases[1]()
}

// 取文件的并发：每人 MaxDownloadsPerUser 个，多的 429 download_busy。
func TestDownloadGate(t *testing.T) {
	g := NewDownloadGate(MaxDownloadsPerUser)
	var rs []func()
	for i := 0; i < MaxDownloadsPerUser; i++ {
		r, err := g.Acquire(1)
		if err != nil {
			t.Fatal(err)
		}
		rs = append(rs, r)
	}
	_, err := g.Acquire(1)
	wantCode(t, err, "download_busy")
	if _, err := g.Acquire(2); err != nil {
		t.Fatal("别人不受影响")
	}
	rs[0]()
	if _, err := g.Acquire(1); err != nil {
		t.Fatal(err)
	}
}

// gateAt 是一个用假时钟的传一片的 Gate。
func gateAt(c *clock) *Gate {
	g := NewChunkGate()
	g.now = c.Now
	return g
}

func mustAcquire(t *testing.T, g *Gate, user int64) func() {
	t.Helper()
	r, err := g.Acquire(user)
	if err != nil {
		t.Fatalf("用户 %d 应拿到名额：%v", user, err)
	}
	return r
}

func wantBusy(t *testing.T, g *Gate, user int64, minRetry time.Duration) {
	t.Helper()
	_, err := g.Acquire(user)
	wantCode(t, err, "upload_busy")
	var re *RetryError
	if !errors.As(err, &re) || re.After < minRetry {
		t.Fatalf("用户 %d 的 retry_after：%v", user, err)
	}
}

// 复查 N3 的公平：有别人在等名额时，刚传完一片的人排到后面；空出的名额先给等得最久的；不再来要的过一会儿当作不等了。
func TestGateFairness(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	g := gateAt(c)
	rA := mustAcquire(t, g, 1)
	rB := mustAcquire(t, g, 2)
	wantBusy(t, g, 3, gateRetry) // 满了：3 开始等
	c.Advance(time.Second)
	wantBusy(t, g, 4, gateRetry) // 4 也开始等，排在 3 后面
	c.Advance(time.Second)
	rA()
	wantBusy(t, g, 1, gateRetry) // 1 刚传完：有人在等，排到后面
	wantBusy(t, g, 4, gateRetry) // 空出一个，先给等得最久的 3
	rC := mustAcquire(t, g, 3)
	c.Advance(time.Second)
	rB()
	wantBusy(t, g, 2, gateRetry) // 2 刚传完：4、1 在等
	r4 := mustAcquire(t, g, 4)
	rC()
	wantBusy(t, g, 2, gateRetry) // 空出的给排在前面的 1
	r1 := mustAcquire(t, g, 1)
	r4()
	r1()
	r2 := mustAcquire(t, g, 2) // 2 一直在等：轮到它
	r2()

	// 不再来要的（waitWindow 里没再来）当作不等了，空出的名额不再为他留着。
	rA = mustAcquire(t, g, 1)
	rB = mustAcquire(t, g, 2)
	wantBusy(t, g, 3, gateRetry)
	rA()
	wantBusy(t, g, 1, gateRetry)
	c.Advance(gateWaitRounds*gateRetry + time.Second)
	rA = mustAcquire(t, g, 1) // 3、1 都过了 waitWindow 没再来：谁来都给
	rA()
	rB()
}

// 复查 N3 的连续占用上限：没人在等时一个人连续传多久都行；连续占着满 MaxChunkHold、又有别人在等，ChunkHoldCooldown 里
// 不再给他（retry_after 是剩下的时间），之后照常；中间断开超过 chunkHoldGap 的重新算。
func TestGateHoldCooldown(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	g := gateAt(c)
	// 1 一片接一片地传 20 分钟，没人在等：一直给。
	for elapsed := time.Duration(0); elapsed < 2*MaxChunkHold; elapsed += 12 * time.Second {
		r := mustAcquire(t, g, 1)
		c.Advance(12 * time.Second)
		r()
	}
	// 2 占着另一个名额，3 来了没名额：在等。1 再来要：连续占用早已超过上限，冷却一分钟。
	r2 := mustAcquire(t, g, 2)
	r1 := mustAcquire(t, g, 1)
	wantBusy(t, g, 3, gateRetry)
	c.Advance(10 * time.Second)
	r1()
	_, err := g.Acquire(1)
	wantCode(t, err, "upload_busy")
	var re *RetryError
	if !errors.As(err, &re) || re.After != ChunkHoldCooldown || !strings.Contains(err.Error(), "连续上传 10 分钟") {
		t.Fatalf("冷却：%v", err)
	}
	r3 := mustAcquire(t, g, 3)
	r2()
	r3()
	// 冷却中：就算没人在等也不给，retry_after 是剩下的时间。
	c.Advance(20 * time.Second)
	_, err = g.Acquire(1)
	if !errors.As(err, &re) || re.After != ChunkHoldCooldown-20*time.Second {
		t.Fatalf("冷却剩下的：%v", err)
	}
	c.Advance(ChunkHoldCooldown - 20*time.Second)
	r1 = mustAcquire(t, g, 1) // 冷却完了：重新开始算
	r1()

	// 停过一阵（超过 chunkHoldGap）再传的，连续占用重新算：9 分钟、停 6 秒、又 9 分钟，有人在等也不冷却。
	g = gateAt(c)
	for round := 0; round < 2; round++ {
		if round > 0 {
			c.Advance(chunkHoldGap + time.Second)
		}
		for elapsed := time.Duration(0); elapsed < 9*time.Minute; elapsed += 12 * time.Second {
			r := mustAcquire(t, g, 1)
			c.Advance(12 * time.Second)
			r()
		}
	}
	r2 = mustAcquire(t, g, 2)
	r1 = mustAcquire(t, g, 1)
	wantBusy(t, g, 3, gateRetry)
	r1()
	_, err = g.Acquire(1) // 只是排到 3 后面（公平），不是冷却
	wantCode(t, err, "upload_busy")
	if !errors.As(err, &re) || re.After != gateRetry || strings.Contains(err.Error(), "连续上传") {
		t.Fatalf("不该冷却：%v", err)
	}
	r2()
}

// 评审 L5：options 里 has_open_submission 总是给，open_submission_id 只在看得到那份提交时给；已经从网易消失的上架项不能建。
func TestOptionsOpenSubmissionVisibility(t *testing.T) {
	e := newEnv(t)
	// 小明能更新组件 1；司马某也给他能更新组件 1（模拟同一个组件两个人都能看到流水）。
	theirs := e.newDraft(e.owner, KindUpdate, 1)
	other := e.other
	other.Components = map[int64]bool{1: true}
	o, err := e.s.Options(e.ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range o.Listings {
		if l.ListingID == 1 && (!l.HasOpenSubmission || l.OpenSubmissionID != nil) {
			t.Fatalf("别人的那份：%+v", l)
		}
	}
	o, _ = e.s.Options(e.ctx, e.owner)
	if l := o.Listings[0]; l.ListingID != 1 || !l.HasOpenSubmission || l.OpenSubmissionID == nil || *l.OpenSubmissionID != theirs.ID {
		t.Fatalf("自己的那份：%+v", l)
	}
	if l := o.Listings[1]; l.HasOpenSubmission || l.OpenSubmissionID != nil {
		t.Fatalf("没有提交的：%+v", l)
	}
	e.exec(`UPDATE listings SET missing_since = 1 WHERE id = 2`)
	_, err = e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: "pc", ListingID: listingPtr(2)})
	wantCode(t, err, "bad_listing")
}
