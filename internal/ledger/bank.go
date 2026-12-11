package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"sort"

	"arris/internal/apperr"
	"arris/internal/catalog"
	"arris/internal/db"
)

// SetBankAmount 录入、修改或清除（fen 为 nil）某账号某平台在这个结算期的银行到账金额：
//
//   - 金额没变（包括本来就没录、又清除一次）：什么都不做，不写审计。
//   - 还没计算的：只改金额。
//   - 已经计算的改成另一个金额：在计算时定格的钻石和比例上按新金额重新分配（与计算用同一个算法），同一个事务里完成，
//     不出现"未计算"的中间状态；不看现在的流水和比例——要换用现在的，点"重新计算"。改成 0、从 0 改起也一样：
//     计算时参与分成的每一笔都定格了（到账为 0 时是金额 0 的应得），不管改过几次，结果都等于"用定格的数据按
//     现在的金额计算"。定格的参与者解释不了这一行登记的钻石（9f4474a 之前到账为 0 时算的行没有定格参与者，按它们分
//     会把钱整笔留在公账）时，什么都不改，回答 409 snapshot_incomplete，要先重新计算。
//   - 清除：这一行的计算一并作废（回到没录入）。
//
// 审计动作是 income.bank_amounts_set，target 是结算期 ID；详情是哪个"账号 × 平台"、原来和现在的金额
// （分，null 表示没录）；重新分配时另带 redistributed（按定格的数据重新分配）、新的 distributable_fen、company_fen
// 和各成员的应得 members；清除了已算好的分成时另带 calculation_cleared。
//
// 录入的到账来源记成"手动"（bank_source = manual）；和按结算单填的金额一样也改成手动（只换来源，记审计，详情带 source），之后
// 不再按结算单自动改。
//
// 这一期算的时候用了扣除项（periodHasFrozenDeductions：有定格的扣除项或定格的扣除金额）时，一个算过的行的到账真的变了（修改、
// 清除、改回结算单）：这一期所有算过的行的计算全部作废（回到录了到账、没算），同一个事务里完成，要重新计算——
// 税费、共有成本跟着到账变，范围是全部的固定金额要在各行之间重新摊，组件成本牵涉别的行，只改一行算不对。被清除的那一行照旧删掉。
// 详情里另带 calculation_cleared、period_cleared、被作废的行 cleared_rows（account_id、platform）和这些行作废之前各成员的应得
// previous_members（形状同 members；之后重新计算时这些行没有前值，钱的变化在这里接上）。
//
// 没算过的行（第一次录到账、按结算单自动填、补 0、还没算的行换金额、清掉）只写这一行，别的行定格的不动：那一轮算过的行之间仍然
// 自洽（全部范围的固定金额、组件成本在它们里面合计正好），这一期因为有一行"录了到账、没算"进待计算，重新计算时整期重摊。所以按
// 结算单自动填（只碰没算过的行）永远不会作废已经算好的行。没有定格扣除的期照上面的规则（重新分配、只清这一行）。
func (s *Service) SetBankAmount(ctx context.Context, periodID, accountID int64, platform string, fen *int64, by *int64) error {
	if !catalog.ValidPlatform(platform) {
		return apperr.BadRequest("bad_platform", "平台只能是 pe 或 pc")
	}
	if fen != nil && (*fen < 0 || *fen >= maxFen) {
		return apperr.BadRequest("bad_amount", "金额格式不对")
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		label, err := periodLabelIn(ctx, tx, periodID)
		if err != nil {
			return err
		}
		return s.setBankIn(ctx, tx, periodID, label, accountID, platform, fen, bankSource{kind: BankManual}, by)
	})
}

// 到账从哪来（AccountRow 旁的 RowExtra.BankSource）。
const (
	BankManual    = "manual"    // 管理员录的
	BankStatement = "statement" // 按网易结算单填的
)

// bankSource 是一次写到账的来源：statement 时带着依据的结算单。
type bankSource struct {
	kind        string
	statementID int64
}

// setBankIn 是 SetBankAmount、SetBankFromStatement、按结算单自动填的共同实现（在调用方的事务 tx 里）。金额没变时：手动录的什么都
// 不做；按结算单的，来源和依据的结算单也一样才什么都不做，否则只改来源（记审计）。
func (s *Service) setBankIn(ctx context.Context, tx *sql.Tx, periodID int64, label string, accountID int64, platform string, fen *int64,
	src bankSource, by *int64) error {
	now := s.Now().Unix()
	{
		if err := mustExist(ctx, tx, "网易账号", `SELECT 1 FROM netease_accounts WHERE id = ?`, accountID); err != nil {
			return err
		}
		stored, err := s.loadStoredAccountRows(ctx, tx, periodID)
		if err != nil {
			return err
		}
		key := accountPlatform{accountID, platform}
		st := stored[key]
		previous := nullablePtr(st.Bank)
		sameAmount := (previous == nil && fen == nil) || (previous != nil && fen != nil && *previous == *fen)
		// 手动录的和现在的来源都是手动（或者本来就没录）才算一样：和结算单一样的金额手动录一次，来源改成手动。
		sameSource := (previous == nil && fen == nil) ||
			(src.kind == BankManual && st.BankSource != BankStatement) ||
			(src.kind == BankStatement && st.BankSource == BankStatement && st.StatementID.Int64 == src.statementID)
		if sameAmount && sameSource {
			return nil // 没变
		}
		var statementID sql.NullInt64
		if src.kind == BankStatement {
			statementID = sql.NullInt64{Int64: src.statementID, Valid: true}
		}
		detail := map[string]any{
			"period": label, "account_id": accountID, "platform": platform,
			"amount_fen": fen, "previous_fen": previous,
		}
		if src.kind == BankStatement {
			detail["source"], detail["statement_id"] = BankStatement, src.statementID
		}
		periodFrozen := false // 这一行算过、这一期算的时候用了扣除项：要整期作废
		if !sameAmount && st.CalculatedAt.Valid {
			if periodFrozen, err = periodHasFrozenDeductions(ctx, tx, periodID); err != nil {
				return err
			}
		}
		switch {
		case sameAmount:
			// 只换来源（改回结算单的数而金额本来就一样，或者手动录了和结算单一样的数）。
			if _, err := tx.ExecContext(ctx, `UPDATE period_accounts SET bank_source = ?, bank_statement_id = ?, bank_set_at = ?, bank_set_by = ?
				WHERE period_id = ? AND account_id = ? AND platform = ?`, src.kind, statementID, now, nullInt(by), periodID, accountID, platform); err != nil {
				return err
			}
			detail["source"] = src.kind
		case periodFrozen:
			// 这一行算过、这一期算的时候用了扣除项：所有算过的行作废，重新计算才算得对（见 SetBankAmount）。
			cleared, before, err := invalidatePeriod(ctx, tx, periodID, stored)
			if err != nil {
				return err
			}
			if fen == nil {
				if _, err := tx.ExecContext(ctx,
					`DELETE FROM period_accounts WHERE period_id = ? AND account_id = ? AND platform = ?`,
					periodID, accountID, platform); err != nil {
					return err
				}
			} else if err := upsertBank(ctx, tx, periodID, accountID, platform, *fen, now, by, src.kind, statementID); err != nil {
				return err
			}
			detail["calculation_cleared"], detail["period_cleared"], detail["cleared_rows"] = true, true, cleared
			detail["previous_members"] = membersDetail(before)
		case fen == nil:
			if err := clearCalculation(ctx, tx, periodID, accountID, platform); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM period_accounts WHERE period_id = ? AND account_id = ? AND platform = ?`,
				periodID, accountID, platform); err != nil {
				return err
			}
			if st.CalculatedAt.Valid {
				detail["calculation_cleared"] = true // 原来算好的分成作废了
			}
		case st.CalculatedAt.Valid:
			dist, byMember, err := redistribute(ctx, tx, periodID, key, st.Total.Int64, st.Registered.Int64, *fen)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE period_accounts SET bank_amount_fen = ?, bank_set_at = ?, bank_set_by = ?, distributable_fen = ?, company_fen = ?,
				        bank_source = ?, bank_statement_id = ?
				 WHERE period_id = ? AND account_id = ? AND platform = ?`,
				*fen, now, nullInt(by), dist.DistributableFen, dist.CompanyFen, src.kind, statementID, periodID, accountID, platform); err != nil {
				return err
			}
			detail["redistributed"] = true // 按计算时定格的钻石和比例重新分配
			detail["distributable_fen"], detail["company_fen"] = dist.DistributableFen, dist.CompanyFen
			detail["members"] = membersDetail(byMember)
		default:
			if err := upsertBank(ctx, tx, periodID, accountID, platform, *fen, now, by, src.kind, statementID); err != nil {
				return err
			}
		}
		return s.audit(ctx, tx, "income.bank_amounts_set", periodTarget(periodID), detail)
	}
}

// upsertBank 写一行的到账和来源（没有这一行时建出来；计算的列不动）。
func upsertBank(ctx context.Context, tx *sql.Tx, periodID, accountID int64, platform string, fen, now int64, by *int64,
	source string, statementID sql.NullInt64) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO period_accounts (period_id, account_id, platform, bank_amount_fen, bank_set_at, bank_set_by, bank_source, bank_statement_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (period_id, account_id, platform) DO UPDATE SET
		     bank_amount_fen = excluded.bank_amount_fen, bank_set_at = excluded.bank_set_at, bank_set_by = excluded.bank_set_by,
		     bank_source = excluded.bank_source, bank_statement_id = excluded.bank_statement_id`,
		periodID, accountID, platform, fen, now, nullInt(by), source, statementID)
	return err
}

// periodHasFrozenDeductions 报告这一期算的时候用了扣除项：有定格的扣除项（period_deduction_snapshot），或者有算过的行定格了
// 扣除金额。
func periodHasFrozenDeductions(ctx context.Context, q db.Querier, periodID int64) (bool, error) {
	var yes bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM period_deduction_snapshot WHERE period_id = ?)
		OR EXISTS (SELECT 1 FROM period_deduction_amounts WHERE period_id = ?)`, periodID, periodID).Scan(&yes)
	return yes, err
}

// invalidatePeriod 把这一期所有算过的行的计算作废（回到录了到账、没算；到账和来源不动），返回被作废的行
// （按账号、平台排好，手机版在前）和作废之前这些行各成员的应得合计。
func invalidatePeriod(ctx context.Context, tx *sql.Tx, periodID int64, stored map[accountPlatform]storedAccountRow) ([]map[string]any,
	map[int64]int64, error) {
	var keys []accountPlatform
	for key, st := range stored {
		if st.CalculatedAt.Valid {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].AccountID != keys[j].AccountID {
			return keys[i].AccountID < keys[j].AccountID
		}
		return keys[i].Platform > keys[j].Platform // pe 在 pc 前
	})
	before, err := earnedOfRows(ctx, tx, periodID, keys)
	if err != nil {
		return nil, nil, err
	}
	out := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		if err := clearCalculation(ctx, tx, periodID, key.AccountID, key.Platform); err != nil {
			return nil, nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE period_accounts SET total_diamonds = NULL, registered_diamonds = NULL, distributable_fen = NULL,
				company_fen = NULL, calculated_at = NULL, calculated_by = NULL, tax_fen = NULL, cost_fen = NULL, component_cost_fen = NULL,
				deductions_revision = NULL
			WHERE period_id = ? AND account_id = ? AND platform = ?`, periodID, key.AccountID, key.Platform); err != nil {
			return nil, nil, err
		}
		out = append(out, map[string]any{"account_id": key.AccountID, "platform": key.Platform})
	}
	return out, before, nil
}

// errSnapshotIncomplete：已经算过的行定格的参与者解释不了登记的钻石，不能在它上面改到账（409 snapshot_incomplete）。
func errSnapshotIncomplete(registered, frozen int64) *apperr.Error {
	return apperr.New(http.StatusConflict, "snapshot_incomplete", fmt.Sprintf(
		"这一行算的时候登记了 %d 钻参与分成，定格下来的参与者只有 %d 钻，改到账前要重新计算", registered, frozen))
}

// redistribute 在计算时定格的数字上按新的到账金额重新分配一个已经计算的"账号 × 平台"：参与分成的"组件 × 平台"、
// 它们的钻石（period_records）、各成员的比例（period_shares）都用定格的，全部钻石用定格的 total；条目的先后与
// CalculateWith 相同（组件 id、成员 id），所以同样的金额重新分配出来和当时算的一分不差。改写这一行的应得和
// 定格记录里的分得金额，返回新的分配和各成员的应得合计。
//
// 计算时到账为 0 也把参与分成的每一笔存成金额 0 的应得（见 Distribution），所以从 0 改起照样分给成员；改成 0 时
// 每一笔都改写成 0。先把这一行定格的应得全部清零、再写新的金额，定格记录里每行的分得按新的应得重算（没有应得的
// 为 0）：不管 Distribute 交回几笔，各笔之和都等于可分配额。
//
// 写之前先核对：定格的参与者（period_shares 里有比例、钻石大于 0 的"组件 × 平台"）的钻石合计要等于这一行登记的
// registered（计算时算出来的"参与分成的钻石"）。对不上说明定格的数据不全——9f4474a 之前，到账为 0 时 Distribute 在
// 写出参与者之前就返回了——按它分会把本该分给成员的钱整笔留在公账，也不能拿今天的比例去补历史：回答
// errSnapshotIncomplete，什么都不写。
func redistribute(ctx context.Context, tx *sql.Tx, periodID int64, key accountPlatform, total, registered, bank int64) (Distribution, map[int64]int64, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT ps.listing_id, ps.member_id, ps.ratio_bps, pr.net_diamonds
		 FROM period_shares ps JOIN period_records pr ON pr.period_id = ps.period_id AND pr.listing_id = ps.listing_id
		 WHERE ps.period_id = ? AND ps.account_id = ? AND ps.platform = ? AND ps.listing_id IS NOT NULL
		 ORDER BY ps.component_id, ps.listing_id, ps.member_id`, periodID, key.AccountID, key.Platform)
	if err != nil {
		return Distribution{}, nil, err
	}
	var items []Item
	for rows.Next() {
		var listing, member, diamonds int64
		var bps int
		if err := rows.Scan(&listing, &member, &bps, &diamonds); err != nil {
			rows.Close()
			return Distribution{}, nil, err
		}
		if n := len(items); n == 0 || items[n-1].ListingID != listing {
			items = append(items, Item{ListingID: listing, Diamonds: diamonds})
		}
		items[len(items)-1].Ratios = append(items[len(items)-1].Ratios, Ratio{MemberID: member, Bps: bps})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Distribution{}, nil, err
	}
	if err := rows.Close(); err != nil {
		return Distribution{}, nil, err
	}
	dist, err := distribute(bank, total, items)
	if err != nil {
		return Distribution{}, nil, err
	}
	if dist.RegisteredDiamonds != registered {
		return Distribution{}, nil, errSnapshotIncomplete(registered, dist.RegisteredDiamonds)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE period_shares SET earned_fen = 0
		 WHERE period_id = ? AND account_id = ? AND platform = ? AND listing_id IS NOT NULL`,
		periodID, key.AccountID, key.Platform); err != nil {
		return Distribution{}, nil, err
	}
	byMember := make(map[int64]int64)
	for _, sh := range dist.Shares {
		if _, err := tx.ExecContext(ctx,
			`UPDATE period_shares SET earned_fen = ? WHERE period_id = ? AND listing_id = ? AND member_id = ?`,
			sh.Fen, periodID, sh.ListingID, sh.MemberID); err != nil {
			return Distribution{}, nil, err
		}
		byMember[sh.MemberID] += sh.Fen
	}
	// 分到的（allotted_fen）跟着改：重新分配只发生在算的时候没用扣除项的期（见 SetBankAmount），没有组件成本，分到的就是应得。
	byListing := ByListing(dist.Shares)
	for _, it := range items {
		if _, err := tx.ExecContext(ctx,
			`UPDATE period_records SET earned_fen = ?1, allotted_fen = CASE WHEN allotted_fen IS NULL THEN NULL ELSE ?1 END
			 WHERE period_id = ?2 AND listing_id = ?3`,
			byListing[it.ListingID], periodID, it.ListingID); err != nil {
			return Distribution{}, nil, err
		}
	}
	return dist, byMember, nil
}
