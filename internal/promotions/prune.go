package promotions

import (
	"context"
	"database/sql"
	"time"

	"arris/internal/db"
)

// ImageRetention 是宣传图的保留期：旧版本的源图、没人引用的图保留 30 天。
const ImageRetention = 30 * 24 * time.Hour

// ImagePruneStats 是一次清理的结果。
type ImagePruneStats struct {
	Released int64 // 放掉了源图的素材版本数
	Deleted  int64 // 删掉的图片数
}

// PruneImages 是每天的定期清理里的一项（同一个写事务）。素材版本只增不删，每张图都被保存它的那个版本引用着，所以先放掉用不上的
// 引用，再删没人引用的图：
//
//  1. 放掉旧版本的源图（重新裁剪用的工作图）：同一组件的新版本已经保存超过 ImageRetention、没有未了结的申请（done、failed、
//     cancelled 以外）在用这个版本、也不在任何账号的每周授权里的版本，清掉 source_sha256 和 crop。成图不动——素材的历史、
//     申请记录、审计都按版本引用它，历史版本照样能看、能另存；只是重新裁剪改从成图裁。
//  2. 删掉没人引用的图：没有任何素材版本的成图或源图指着它、存进来超过 ImageRetention 的。刚传的不删。
func (s *Store) PruneImages(ctx context.Context) (ImagePruneStats, error) {
	var st ImagePruneStats
	cutoff := s.Now().Add(-ImageRetention).Unix()
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE promotion_materials AS m SET source_sha256=NULL, crop=NULL
			WHERE m.source_sha256 IS NOT NULL
			  AND EXISTS (SELECT 1 FROM promotion_materials n WHERE n.component_id=m.component_id AND n.version>m.version AND n.updated_at<?)
			  AND NOT EXISTS (SELECT 1 FROM promotion_applications a WHERE a.component_id=m.component_id AND a.version=m.version
			      AND a.state NOT IN ('done','failed','cancelled'))
			  AND NOT EXISTS (SELECT 1 FROM promotion_schedules p, json_each(p.materials) g
			      WHERE json_extract(g.value,'$.component_id')=m.component_id AND json_extract(g.value,'$.version')=m.version)`, cutoff)
		if err != nil {
			return err
		}
		if st.Released, err = res.RowsAffected(); err != nil {
			return err
		}
		res, err = tx.ExecContext(ctx, `DELETE FROM promotion_images AS i WHERE i.created_at<?
			AND NOT EXISTS (SELECT 1 FROM promotion_materials m WHERE m.image_sha256=i.sha256)
			AND NOT EXISTS (SELECT 1 FROM promotion_materials m WHERE m.source_sha256=i.sha256)`, cutoff)
		if err != nil {
			return err
		}
		st.Deleted, err = res.RowsAffected()
		return err
	})
	return st, err
}
