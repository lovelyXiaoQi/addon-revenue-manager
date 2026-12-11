package iam

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/perm"
)

// RoleView 是角色管理里的一个角色（字段名是对前端的约定，见 web/src/types/admin.ts）。
type RoleView struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"` // 标识，小写字母开头
	DisplayName string   `json:"display_name"`
	Description string   `json:"description"`
	IsSystem    bool     `json:"is_system"`   // 系统角色（管理员）不能改、不能删
	Nodes       []string `json:"nodes"`       // 写法，字母序
	Permissions []string `json:"permissions"` // 写法实际放行的节点，字母序
	UserCount   int      `json:"user_count"`  // 持有这个角色的账号数（含停用的）
}

type roleRow struct {
	ID          int64
	Name        string
	DisplayName string
	Description string
	IsSystem    bool
}

func loadRole(ctx context.Context, q db.Querier, id int64) (*roleRow, error) {
	var r roleRow
	err := q.QueryRowContext(ctx, `SELECT id, name, display_name, description, is_system FROM roles WHERE id = ?`, id).
		Scan(&r.ID, &r.Name, &r.DisplayName, &r.Description, &r.IsSystem)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func roleView(ctx context.Context, q db.Querier, id int64) (*RoleView, error) {
	r, err := loadRole(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, apperr.NotFound("角色")
	}
	nodes, err := queryStrings(ctx, q, `SELECT node FROM role_permissions WHERE role_id = ? ORDER BY node`, id)
	if err != nil {
		return nil, err
	}
	v := &RoleView{
		ID: r.ID, Name: r.Name, DisplayName: r.DisplayName, Description: r.Description, IsSystem: r.IsSystem,
		Nodes: nodes, Permissions: perm.Resolve(nodes).Keys(),
	}
	err = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_roles WHERE role_id = ?`, id).Scan(&v.UserCount)
	if err != nil {
		return nil, err
	}
	return v, nil
}

// holder 是持有某个角色的账号。
type holder struct {
	ID       int64
	MemberID *int64
}

func roleHolders(ctx context.Context, q db.Querier, roleID int64) ([]holder, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT u.id, u.member_id FROM user_roles ur JOIN users u ON u.id = ur.user_id WHERE ur.role_id = ? ORDER BY u.id`, roleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []holder
	for rows.Next() {
		var h holder
		var member sql.NullInt64
		if err := rows.Scan(&h.ID, &member); err != nil {
			return nil, err
		}
		h.MemberID = ptrInt(member)
		out = append(out, h)
	}
	return out, rows.Err()
}

// checkHoldersCovered 要求 actor 覆盖每一个持有者现在的权限（含授权组件）。
func checkHoldersCovered(ctx context.Context, q db.Querier, actor *Principal, holders []holder, message string) error {
	for _, h := range holders {
		if err := checkAccountCovered(ctx, q, actor, h.ID, h.MemberID, message); err != nil {
			return err
		}
	}
	return nil
}

func setRoleNodes(ctx context.Context, q db.Querier, roleID int64, nodes []string) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM role_permissions WHERE role_id = ?`, roleID); err != nil {
		return err
	}
	for _, n := range nodes {
		if _, err := q.ExecContext(ctx, `INSERT INTO role_permissions (role_id, node) VALUES (?, ?)`, roleID, n); err != nil {
			return err
		}
	}
	return nil
}

// ListRoles 列出全部角色，系统角色在前，其余按 id。需要 admin.roles 或 admin.users（给账号分配角色时要看）。
func (s *Service) ListRoles(ctx context.Context, actor *Principal) ([]RoleView, error) {
	if err := actor.RequireAny("admin.roles", "admin.users"); err != nil {
		return nil, err
	}
	ids, err := queryIDs(ctx, s.DB, `SELECT id FROM roles ORDER BY is_system DESC, id`)
	if err != nil {
		return nil, err
	}
	out := make([]RoleView, 0, len(ids))
	for _, id := range ids {
		v, err := roleView(ctx, s.DB, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

// CreateRoleInput 是新建角色的请求。
type CreateRoleInput struct {
	Name        string // 去掉首尾空白、转小写后检查
	DisplayName string
	Description string
	Nodes       []string
}

// CreateRole 新建角色。需要 admin.roles；写法放行的节点必须是自己有的。审计 admin.role_created（详情是写法）。
//
// 错误：403（会话/权限）；400 invalid_input；400 bad_role_name；400 role_exists；400 bad_node；
// 403 forbidden「不能授予你自己没有的权限」。
func (s *Service) CreateRole(ctx context.Context, actor *Principal, in CreateRoleInput) (*RoleView, error) {
	if err := actor.Require("admin.roles"); err != nil {
		return nil, err
	}
	displayName, err := cleanDisplayName(in.DisplayName)
	if err != nil {
		return nil, err
	}
	description, err := cleanDescription(in.Description)
	if err != nil {
		return nil, err
	}
	if err := checkNodeLimits(in.Nodes); err != nil {
		return nil, err
	}
	name, err := checkRoleName(in.Name)
	if err != nil {
		return nil, err
	}
	var view *RoleView
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		actor, err := s.liveActor(ctx, tx, actor, "admin.roles")
		if err != nil {
			return err
		}
		taken, err := exists(ctx, tx, `SELECT 1 FROM roles WHERE name = ?`, name)
		if err != nil {
			return err
		}
		if taken {
			return errRoleExists()
		}
		nodes, err := normalizeNodes(in.Nodes)
		if err != nil {
			return err
		}
		if err := denyUnlessCovers(actor, perm.Resolve(nodes), nil, false, msgCannotGrant); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO roles (name, display_name, description, is_system, created_at) VALUES (?, ?, ?, 0, ?)`,
			name, displayName, description, s.Now().Unix())
		if isUniqueViolation(err) {
			return errRoleExists()
		}
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if err := setRoleNodes(ctx, tx, id, nodes); err != nil {
			return err
		}
		var detail fields
		detail.add("nodes", nodes)
		if err := s.recordBy(ctx, tx, actor, "admin.role_created", name, detail); err != nil {
			return err
		}
		view, err = roleView(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// UpdateRoleInput 是修改角色的请求，只改带了的字段。
type UpdateRoleInput struct {
	DisplayName *string
	Description *string
	Nodes       *[]string // nil = 不改；指向空切片 = 清空
}

// UpdateRole 修改角色。需要 admin.roles。系统角色不能改；持有这个角色的账号里只要有一个权限比操作人多，就不能改；
// 改完后的写法、以及每个持有者改完后的权限都必须被操作人覆盖；不能让完整管理员归零。
// 审计 admin.role_updated，详情是显示名和写法的改动（不记描述）。
//
// 错误：403（会话/权限）；400 invalid_input；404 not_found「角色不存在」；400 system_role「系统角色不能修改」；
// 403 forbidden「这个角色分配给了权限比你多的账号，不能修改」；400 bad_node；403 forbidden「不能授予你自己没有的权限」；400 last_admin。
func (s *Service) UpdateRole(ctx context.Context, actor *Principal, roleID int64, in UpdateRoleInput) (*RoleView, error) {
	if err := actor.Require("admin.roles"); err != nil {
		return nil, err
	}
	var displayName, description string
	var err error
	if in.DisplayName != nil {
		if displayName, err = cleanDisplayName(*in.DisplayName); err != nil {
			return nil, err
		}
	}
	if in.Description != nil {
		if description, err = cleanDescription(*in.Description); err != nil {
			return nil, err
		}
	}
	if in.Nodes != nil {
		if err := checkNodeLimits(*in.Nodes); err != nil {
			return nil, err
		}
	}
	var view *RoleView
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		actor, err := s.liveActor(ctx, tx, actor, "admin.roles")
		if err != nil {
			return err
		}
		role, err := loadRole(ctx, tx, roleID)
		if err != nil {
			return err
		}
		if role == nil {
			return apperr.NotFound("角色")
		}
		if role.IsSystem {
			return errSystemRole(msgSystemRoleReadOnly)
		}
		holders, err := roleHolders(ctx, tx, roleID)
		if err != nil {
			return err
		}
		if err := checkHoldersCovered(ctx, tx, actor, holders, msgRoleHolderUpdate); err != nil {
			return err
		}
		before, err := countFullAdmins(ctx, tx)
		if err != nil {
			return err
		}
		// 只改真的变了的；什么都没变就不写审计。
		var changes fields
		changed := false
		if in.DisplayName != nil && displayName != role.DisplayName {
			if _, err := tx.ExecContext(ctx, `UPDATE roles SET display_name = ? WHERE id = ?`, displayName, roleID); err != nil {
				return err
			}
			changes.add("display_name", displayName)
			changed = true
		}
		if in.Description != nil && description != role.Description {
			if _, err := tx.ExecContext(ctx, `UPDATE roles SET description = ? WHERE id = ?`, description, roleID); err != nil {
				return err
			}
			changed = true
		}
		var nodes []string
		if in.Nodes != nil {
			if nodes, err = normalizeNodes(*in.Nodes); err != nil {
				return err
			}
			current, err := queryStrings(ctx, tx, `SELECT node FROM role_permissions WHERE role_id = ? ORDER BY node`, roleID)
			if err != nil {
				return err
			}
			if !slices.Equal(nodes, current) {
				if err := setRoleNodes(ctx, tx, roleID, nodes); err != nil {
					return err
				}
				changes.add("nodes", nodes)
				changed = true
			}
		}
		if err := denyUnlessCovers(actor, perm.Resolve(nodes), nil, false, msgCannotGrant); err != nil {
			return err
		}
		// 去掉角色里的否定写法会让持有者多出权限，所以改完还要再看一遍持有者。
		if err := checkHoldersCovered(ctx, tx, actor, holders, msgCannotGrant); err != nil {
			return err
		}
		if err := ensureFullAdminRemains(ctx, tx, before); err != nil {
			return err
		}
		// 改了权限（写法）才要身份确认；只改显示名、描述不要。
		if changes.has("nodes") {
			if err := s.requireStepUp(ctx, tx, actor); err != nil {
				return err
			}
		}
		if changed {
			if err := s.recordBy(ctx, tx, actor, "admin.role_updated", role.Name, changes); err != nil {
				return err
			}
		}
		view, err = roleView(ctx, tx, roleID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// DeleteRole 删除角色（持有者随之失去它）。需要 admin.roles。规则同 UpdateRole；
// 另外删掉之后每个原持有者的权限也必须被操作人覆盖（角色里的否定写法随角色一起消失时，持有者会多出权限）。
// 审计 admin.role_deleted。
//
// 错误：403（会话/权限）；404 not_found「角色不存在」；400 system_role「系统角色不能删除」；
// 403 forbidden「这个角色分配给了权限比你多的账号，不能删除」；403 forbidden「不能授予你自己没有的权限」；400 last_admin。
func (s *Service) DeleteRole(ctx context.Context, actor *Principal, roleID int64) error {
	if err := actor.Require("admin.roles"); err != nil {
		return err
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		actor, err := s.liveActor(ctx, tx, actor, "admin.roles")
		if err != nil {
			return err
		}
		role, err := loadRole(ctx, tx, roleID)
		if err != nil {
			return err
		}
		if role == nil {
			return apperr.NotFound("角色")
		}
		if role.IsSystem {
			return errSystemRole(msgSystemRoleDelete)
		}
		holders, err := roleHolders(ctx, tx, roleID)
		if err != nil {
			return err
		}
		if err := checkHoldersCovered(ctx, tx, actor, holders, msgRoleHolderDelete); err != nil {
			return err
		}
		before, err := countFullAdmins(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM roles WHERE id = ?`, roleID); err != nil {
			return err
		}
		if err := checkHoldersCovered(ctx, tx, actor, holders, msgCannotGrant); err != nil {
			return err
		}
		if err := ensureFullAdminRemains(ctx, tx, before); err != nil {
			return err
		}
		// 有人持有的角色删掉，持有者的权限跟着变（可能变少，也可能因为否定写法消失而变多）：要身份确认。
		if len(holders) > 0 {
			if err := s.requireStepUp(ctx, tx, actor); err != nil {
				return err
			}
		}
		return s.recordBy(ctx, tx, actor, "admin.role_deleted", role.Name, nil)
	})
}
