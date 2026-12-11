package iam

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/perm"
)

// 输入的长度和条数上限。放在这里而不是 HTTP 层，
// 网页和命令行就共用同一套。超限时返回 400 invalid_input。
const (
	maxUsernameInput = 64  // 登录时输入的用户名
	maxPasswordInput = 256 // 输入的密码（新密码另有 auth.MaxPasswordLength）
	maxCodeInput     = 32  // 两步验证码或恢复码
	maxDisplayName   = 32  // 显示名去掉首尾空白后
	maxDescription   = 200 // 角色描述去掉首尾空白后
	maxNodes         = 64  // 一个账号或角色上的写法条数
	maxNodeInput     = 64  // 单条写法
	maxRoleIDs       = 32  // 一个账号的角色个数
	maxComponentIDs  = 200 // 一个账号的授权组件个数
)

var (
	usernameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{2,32}$`)
	roleNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)
)

func runeLen(s string) int { return utf8.RuneCountInString(s) }

// checkInput 检查必填的文本输入（用户名、密码、验证码）：不能为空，不能超过 max 个字符。
func checkInput(value string, max int, what string) error {
	if value == "" {
		return invalidInput("请输入" + what)
	}
	if runeLen(value) > max {
		return invalidInput(fmt.Sprintf("%s不能超过 %d 个字符", what, max))
	}
	return nil
}

// cleanDisplayName 去掉首尾空白，要求 1–32 个字符。
func cleanDisplayName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if n := runeLen(name); n < 1 || n > maxDisplayName {
		return "", invalidInput(fmt.Sprintf("显示名应为 1–%d 个字符", maxDisplayName))
	}
	return name, nil
}

// cleanDescription 去掉首尾空白，不超过 200 个字符，可以为空。
func cleanDescription(raw string) (string, error) {
	desc := strings.TrimSpace(raw)
	if runeLen(desc) > maxDescription {
		return "", invalidInput(fmt.Sprintf("描述不能超过 %d 个字符", maxDescription))
	}
	return desc, nil
}

// checkNodeLimits 只检查写法的条数和单条长度；格式和是否认识在 normalizeNodes 里查。
func checkNodeLimits(nodes []string) error {
	if len(nodes) > maxNodes {
		return invalidInput(fmt.Sprintf("权限节点最多 %d 条", maxNodes))
	}
	for _, n := range nodes {
		if runeLen(n) > maxNodeInput {
			return invalidInput(fmt.Sprintf("单条权限节点不能超过 %d 个字符", maxNodeInput))
		}
	}
	return nil
}

func checkIDCount(n, max int, what string) error {
	if n > max {
		return invalidInput(fmt.Sprintf("%s最多 %d 个", what, max))
	}
	return nil
}

// checkUsername 去掉首尾空白后检查用户名格式（新建账号时）。
func checkUsername(raw string) (string, error) {
	username := strings.TrimSpace(raw)
	if !usernameRe.MatchString(username) {
		return "", apperr.BadRequest("bad_username", "用户名只能用 2-32 位字母、数字、下划线、点或短横线")
	}
	return username, nil
}

// checkRoleName 去掉首尾空白、转小写后检查角色标识格式。
func checkRoleName(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if !roleNameRe.MatchString(name) {
		return "", apperr.BadRequest("bad_role_name", "角色标识只能用小写字母开头的 2-32 位小写字母、数字、下划线或短横线")
	}
	return name, nil
}

// normalizeNodes 逐条校验写法（400 bad_node，文案来自 perm.Normalize），去重后按字母序返回。
// 结果总是非 nil，写进审计详情时是 []。
func normalizeNodes(raw []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, r := range raw {
		n, err := perm.Normalize(r)
		if err != nil {
			return nil, apperr.BadRequest("bad_node", err.Error())
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

// uniqueIDs 去重并从小到大排序；结果总是非 nil。
func uniqueIDs(ids []int64) []int64 {
	seen := map[int64]bool{}
	out := []int64{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
