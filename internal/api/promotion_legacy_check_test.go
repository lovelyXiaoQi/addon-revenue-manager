package api

import (
	"net/http"
	"strings"
	"testing"

	"arris/internal/jpegscan/jpegscantest"
)

// putLegacyImage 把组件 component 第 1 版的成图换成一张迁移 0050 之前原样存下的图（normalized=0）：扫描段太多的渐进式 JPEG，
// 尺寸在旧的上限内，按现在的上限重新编码不了。
func putLegacyImage(t *testing.T, h *harness, component int64) {
	t.Helper()
	legacy := jpegscantest.Progressive(4096, 2000, 1500)
	sum := digestHex(legacy)
	if _, err := h.conn.Exec(`INSERT INTO promotion_images(sha256,format,width,height,size,data,created_at) VALUES(?,'jpeg',4096,2000,?,?,0)`,
		sum, len(legacy), legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := h.conn.Exec(`UPDATE promotion_materials SET image_sha256=?, source_sha256=NULL, crop=NULL WHERE component_id=? AND version=1`,
		sum, component); err != nil {
		t.Fatal(err)
	}
}

// 核对单里要上传的成图是放不进现在上限的旧图：核对时当场说要重新上传（拿不到票据，提交不了），不上传、不申请。
func TestPromotionReviewFlagsLegacyImage(t *testing.T) {
	f, _, c := newPromotionNetwork(t, "ok")
	putLegacyImage(t, f.h, 81)
	if body := c.get(reviewPath).wantError(http.StatusUnprocessableEntity, "bad_promotion_image"); body.Detail != "这个旧版本的宣传图需要重新上传" {
		t.Fatal(body)
	}
	if f.uploads.Load() != 0 || f.applies.Load() != 0 || f.tokens.Load() != 0 {
		t.Fatal("核对时不该上传或申请")
	}
}

// 每周授权预览里授权的一件用着放不进现在上限的旧图：预览当场说是哪一件、要重新上传，授权不了；没有它的授权照常。
func TestWeeklyReviewFlagsLegacyImage(t *testing.T) {
	f, u, c := weeklyHarness(t)
	putLegacyImage(t, f.h, 82)
	c.reauth(u)
	body := c.post(weeklyPath+"/review", weeklyInput(91)).wantError(http.StatusConflict, "promotion_not_ready")
	if !strings.HasPrefix(body.Detail, "「") || !strings.HasSuffix(body.Detail, "」这个旧版本的宣传图需要重新上传") {
		t.Fatal(body)
	}
	in := weeklyInput(91)
	in.Materials = in.Materials[:1] // 只授权组件 81
	c.post(weeklyPath+"/review", in).wantStatus(http.StatusOK)
	if f.uploads != 0 || f.posts != 0 {
		t.Fatal("授权预览不该上传或申请")
	}
}
