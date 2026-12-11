package qqchan

import (
	"testing"
	"time"
)

// b96：一次授权查询还在路上时，主动消息被拒（40034105）记成受限；这次查询回来是"变成已授权"——不把那次比它新的受限恢复，不马上
// 再撞一次。之前会：TestRefusedWhileAllowedRetriesAndReports 在机器忙时偶发"同一条通知 10 毫秒里发了两次"——上线时那次查询刚把
// 状态改成已授权、还没走到恢复那一步，通知就被拒了，恢复又把它放开、马上再发。这里用通道卡住查询和发送，不靠时间差。
func TestRefusalDuringGrantQueryNotResumed(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	botGate := make(chan struct{})
	sendGate := make(chan struct{})
	e.fake.set(func(f *fakeQQ) {
		f.botState = func(n int, _ string) (int, string) {
			if n == 1 {
				return 200, `{"member_role":"member"}` // 第一次：查过了，但没给授权的结果（不明）
			}
			return 200, `{"allow_proactive_msg":true,"member_role":"member"}`
		}
		f.respond = func(int, sentMsg) (int, string) {
			<-sendGate
			return 400, `{"err_code":40034105,"message":"no permission"}`
		}
	})
	e.configureActive(true)
	e.eventually("第一次查过", func() bool { return e.fake.queries() == 1 && e.grant().Error != "" })
	e.idle()
	e.fake.set(func(f *fakeQQ) { f.botGate = botGate })
	e.clock.Advance(GrantRecheck + time.Minute) // 到了兜底复查的时候：有通知要发时，复查和主动尝试一起去
	e.post("复查时被拒")
	e.eventually("复查、主动消息都在路上", func() bool { return e.fake.queries() == 2 && len(e.fake.snapshot()) == 1 })
	close(sendGate) // 被拒：受限
	e.eventually("受限", func() bool { return e.status().Active.State == ActiveRestricted })
	close(botGate) // 复查回来：变成已授权
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	e.idle()
	time.Sleep(150 * time.Millisecond)
	e.idle()
	if n := len(e.fake.snapshot()); n != 1 {
		t.Fatalf("受限比这次查询新，不该马上再撞一次：发了 %d 次 %+v", n, e.fake.snapshot())
	}
	if st := e.status(); st.Active.State != ActiveRestricted || !e.hasProblem(ProblemActiveStopped) {
		t.Fatalf("应还受限（已授权仍被拒）：%+v %+v", st.Active, e.rt.Problems())
	}
}
