package qqai

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"arris/internal/apperr"
	"arris/internal/audit"
	"arris/internal/db"
)

// ───────────────────────── 配置 ─────────────────────────

// Config 是给设置页看的配置：API 密钥只说设没设。
type Config struct {
	Configured     bool // 保存过
	Revision       int64
	Enabled        bool
	BaseURL        string // 规整后的基础地址；没填时为空
	Model          string
	Thinking       string // ThinkingDefault、ThinkingDeepSeekOff
	TokenParam     string // TokenParamMaxTokens、TokenParamMaxCompletionTokens
	MaxTokens      int
	TimeoutSeconds int
	HasAPIKey      bool // 设了、解得开、对得上现在的地址
	// Tested：当前这份模型配置有一次测试连接通过（可以启用）。
	Tested    bool
	UpdatedAt int64
	LastTest  *TestRecord // 最近一次测试连接；没测过为 nil
}

// TestRecord 是最近一次测试连接的结果。
type TestRecord struct {
	At             int64
	OK             bool
	Code           string // Code* 之一
	UpstreamStatus int    // 上游的 HTTP 状态码；0 = 没拿到
	ElapsedMS      int64
	Revision       int64 // 测的是哪个版本的配置
	Current        bool  // 测的就是现在这份模型配置
}

// Input 是保存配置的参数。指针为 nil 的项不改（第一次保存时取默认：停用、服务默认、max_tokens、96、4 秒）。
// APIKey 和 ClearAPIKey 互斥；改了服务地址（而原来有密钥）时必须二选一。
type Input struct {
	ExpectedRevision int64 // 看到的版本号；还没保存过时是 0
	Enabled          *bool
	BaseURL          *string
	Model            *string
	Thinking         *string
	TokenParam       *string
	MaxTokens        *int
	TimeoutSeconds   *int
	APIKey           *string
	ClearAPIKey      bool
}

// keyState 是库里的密钥的样子。
type keyState int

const (
	keyNone       keyState = iota // 没有
	keySet                        // 解得开，封着的地址就是现在的地址
	keyUnreadable                 // 有密文，解不开（服务器密钥换过）或者封着的地址对不上
)

// record 是 qq_ai 的一行。
type record struct {
	exists     bool
	revision   int64
	profile    int64
	enabled    bool
	base       string
	model      string
	thinking   string
	tokenParam string
	maxTokens  int
	timeout    int
	keyEnc     sql.NullString
	testAt     sql.NullInt64
	testOK     sql.NullBool
	testCode   sql.NullString
	testStatus sql.NullInt64
	testMS     sql.NullInt64
	testRev    sql.NullInt64
	testProf   sql.NullInt64
	passed     sql.NullInt64
	updatedAt  int64
}

// defaults 是还没保存过时的样子。
func defaults() *record {
	return &record{thinking: ThinkingDefault, tokenParam: TokenParamMaxTokens, maxTokens: DefaultMaxTokens, timeout: DefaultTimeout}
}

func load(ctx context.Context, q db.Querier) (*record, error) {
	r := defaults()
	err := q.QueryRowContext(ctx, `SELECT revision, profile, enabled, base_url, model, thinking, token_param, max_tokens, timeout_seconds,
		key_enc, test_at, test_ok, test_code, test_status, test_elapsed_ms, test_revision, test_profile, passed_profile, updated_at
		FROM qq_ai WHERE id = 1`).Scan(&r.revision, &r.profile, &r.enabled, &r.base, &r.model, &r.thinking, &r.tokenParam, &r.maxTokens,
		&r.timeout, &r.keyEnc, &r.testAt, &r.testOK, &r.testCode, &r.testStatus, &r.testMS, &r.testRev, &r.testProf, &r.passed, &r.updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	r.exists = true
	return r, nil
}

// sealed 是密文里封着的东西：规整后的基础地址和密钥。
type sealed struct {
	BaseURL string `json:"base_url"`
	Key     string `json:"api_key"`
}

func (s *Service) seal(base, key string) (string, error) {
	raw, err := json.Marshal(sealed{BaseURL: base, Key: key})
	if err != nil {
		return "", err
	}
	return s.box.Encrypt(raw, PurposeKey)
}

// key 解开密钥：封着的地址和现在的地址对不上时当作没有（密文被错配到别的地址上）。
func (s *Service) key(r *record) (string, keyState) {
	if !r.keyEnc.Valid {
		return "", keyNone
	}
	raw, err := s.box.Decrypt(r.keyEnc.String, PurposeKey)
	if err != nil {
		return "", keyUnreadable
	}
	var v sealed
	if json.Unmarshal(raw, &v) != nil || v.Key == "" || v.BaseURL != r.base {
		return "", keyUnreadable
	}
	return v.Key, keySet
}

// tested：当前这份模型配置有一次测试连接通过。
func (r *record) tested() bool { return r.passed.Valid && r.passed.Int64 == r.profile }

func (s *Service) config(r *record) Config {
	_, ks := s.key(r)
	c := Config{Configured: r.exists, Revision: r.revision, Enabled: r.enabled, BaseURL: r.base, Model: r.model, Thinking: r.thinking,
		TokenParam: r.tokenParam, MaxTokens: r.maxTokens, TimeoutSeconds: r.timeout, HasAPIKey: ks == keySet, Tested: r.tested(),
		UpdatedAt: r.updatedAt}
	if r.testAt.Valid {
		c.LastTest = &TestRecord{At: r.testAt.Int64, OK: r.testOK.Valid && r.testOK.Bool, Code: r.testCode.String,
			UpstreamStatus: int(r.testStatus.Int64), ElapsedMS: r.testMS.Int64, Revision: r.testRev.Int64,
			Current: r.testProf.Valid && r.testProf.Int64 == r.profile}
	}
	return c
}

// Status 是设置页要看的全部：配置、此刻的运行状态、这次运行以来的计数。
type Status struct {
	Config
	Runtime Runtime
	Counts  Counts
}

// Status 读配置和运行状态。
func (s *Service) Status(ctx context.Context) (*Status, error) {
	r, err := load(ctx, s.db)
	if err != nil {
		return nil, err
	}
	_, ks := s.key(r)
	st := &Status{Config: s.config(r)}
	st.Runtime, st.Counts = s.runtime(r.profile, r.usable(ks), s.Now())
	return st, nil
}

// usable：识别器此刻能用这份配置（启用了、齐了、当前配置测过）。
func (r *record) usable(ks keyState) bool {
	return r.exists && r.enabled && r.base != "" && r.model != "" && ks == keySet && r.tested()
}

// ───────────────────────── 输入的检查 ─────────────────────────

func errBaseURL(reason string) *apperr.Error { return apperr.BadRequest("bad_base_url", reason) }

// reservedTLDs 是不会是公网服务的顶级域：本机、内网、测试用的名字。
var reservedTLDs = map[string]bool{"localhost": true, "local": true, "internal": true, "intranet": true, "lan": true, "home": true,
	"corp": true, "private": true, "invalid": true, "test": true, "example": true, "onion": true, "arpa": true, "localdomain": true}

var (
	labelRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	segmentRe = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
	modelRe   = regexp.MustCompile(`^[A-Za-z0-9._/:-]+$`)
)

// CanonicalBaseURL 检查管理员填的基础地址并规整：https、公网域名（不是 IP、不是单段的名字、不是 localhost、.internal 这类）、
// 不带端口或端口是 443、不带用户名密码、查询串、片段、转义字符；路径由普通的段组成（没有 . 和 ..、没有空段），去掉末尾的 /；
// 不能是完整的操作路径（结尾是 /chat/completions）。调用时只在后面附加一次 /chat/completions，不猜别的路径、版本、域名。
func CanonicalBaseURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	switch {
	case s == "":
		return "", errBaseURL("服务地址为空")
	case len(s) > MaxBaseURLLen:
		return "", errBaseURL("服务地址超过 512 个字符")
	case strings.ContainsAny(s, "?#"):
		return "", errBaseURL("服务地址不能带 ? 或 #")
	case strings.Contains(s, "@"):
		return "", errBaseURL("服务地址不能含用户名或密码")
	case strings.ContainsAny(s, "%\\") || strings.IndexFunc(s, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0:
		return "", errBaseURL("服务地址格式不对")
	}
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" {
		return "", errBaseURL("服务地址格式不对")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", errBaseURL("服务地址须为 https")
	}
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); (port != "" && port != "443") || strings.HasSuffix(u.Host, ":") {
		return "", errBaseURL("服务地址只能用 443 端口")
	}
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil || strings.Contains(host, ":") {
		return "", errBaseURL("服务地址的主机须为域名")
	}
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 || reservedTLDs[labels[len(labels)-1]] || strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return "", errBaseURL("服务地址的主机须为公网域名")
	}
	for _, l := range labels {
		if !labelRe.MatchString(l) {
			return "", errBaseURL("服务地址的主机须为公网域名")
		}
	}
	path := strings.TrimRight(u.Path, "/")
	if path != "" {
		for _, seg := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
			if seg == "." || seg == ".." || !segmentRe.MatchString(seg) {
				return "", errBaseURL("服务地址的路径不对")
			}
		}
	}
	if strings.HasSuffix(strings.ToLower(path), "/chat/completions") {
		return "", errBaseURL("填基础地址，不带 /chat/completions")
	}
	return "https://" + host + path, nil
}

func checkModel(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > MaxModelLen || !modelRe.MatchString(s) {
		return "", apperr.BadRequest("bad_model", "模型 ID 应为 1–160 个字母、数字或 . _ - / :")
	}
	return s, nil
}

func checkKey(raw string) (string, error) {
	if raw == "" || len(raw) > MaxKeyLen || strings.IndexFunc(raw, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0 {
		return "", apperr.BadRequest("bad_api_key", "API 密钥应为 1–2048 个可见 ASCII 字符")
	}
	return raw, nil
}

func errConflict(what string) error {
	return apperr.New(http.StatusConflict, "qq_ai_revision_conflict", "配置已有变化，"+what)
}

func errIncomplete() error {
	return apperr.New(http.StatusConflict, "qq_ai_incomplete", "服务地址、API 密钥或模型未填写")
}

func errUntested() error {
	return apperr.New(http.StatusConflict, "qq_ai_untested", "当前配置未通过测试连接")
}

// ───────────────────────── 保存 ─────────────────────────

// profileFields 是改了就要重新测试的配置项（另有密钥）。顺序就是审计里 fields 的顺序。
var profileFields = []string{"base_url", "model", "thinking", "token_param", "max_tokens", "timeout_seconds"}

// Save 保存配置。单纯保存不出网。
//
//   - expected_revision 对不上：409 qq_ai_revision_conflict，什么都没改；
//   - 改了服务地址、原来有密钥：必须同时给新密钥或者清掉（400 qq_ai_key_required）——旧密钥不跟着去新地址；
//   - 改了模型配置（地址、密钥、模型、思考模式、输出上限、超时）：要重新测试；原来启用着的自动停用；
//   - 启用：地址、密钥、模型齐（409 qq_ai_incomplete），并且当前这份模型配置有一次测试通过（409 qq_ai_untested）；
//   - 什么都没变时不写库、不写审计。
//
// 审计（同一个事务）：改了哪些配置项（字段名）、换密钥、清密钥、启用、停用，各一行。
func (s *Service) Save(ctx context.Context, in Input, actor Actor) error {
	var base, model, key *string
	if in.BaseURL != nil {
		v, err := CanonicalBaseURL(*in.BaseURL)
		if err != nil {
			return err
		}
		base = &v
	}
	if in.Model != nil {
		v, err := checkModel(*in.Model)
		if err != nil {
			return err
		}
		model = &v
	}
	if in.Thinking != nil && *in.Thinking != ThinkingDefault && *in.Thinking != ThinkingDeepSeekOff {
		return apperr.BadRequest("bad_thinking", "思考模式只能是 default 或 deepseek_disabled")
	}
	if in.TokenParam != nil && *in.TokenParam != TokenParamMaxTokens && *in.TokenParam != TokenParamMaxCompletionTokens {
		return apperr.BadRequest("bad_token_param", "输出上限的参数只能是 max_tokens 或 max_completion_tokens")
	}
	if in.MaxTokens != nil && (*in.MaxTokens < MinMaxTokens || *in.MaxTokens > MaxMaxTokens) {
		return apperr.BadRequest("bad_max_tokens", "输出上限应为 64–256")
	}
	if in.TimeoutSeconds != nil && (*in.TimeoutSeconds < MinTimeout || *in.TimeoutSeconds > MaxTimeout) {
		return apperr.BadRequest("bad_timeout", "超时应为 1–8 秒")
	}
	if in.APIKey != nil {
		if in.ClearAPIKey {
			return apperr.BadRequest("bad_api_key", "api_key 和 clear_api_key 不能同时给")
		}
		v, err := checkKey(*in.APIKey)
		if err != nil {
			return err
		}
		key = &v
	}
	now := s.Now()
	changedProfile := false
	err := db.Tx(ctx, s.db, func(tx *sql.Tx) error {
		old, err := load(ctx, tx)
		if err != nil {
			return err
		}
		if in.ExpectedRevision != old.revision {
			return errConflict("未保存")
		}
		next := *old
		var fields []string
		set := func(name string, changed bool) {
			if changed {
				fields = append(fields, name)
			}
		}
		if base != nil {
			set("base_url", *base != old.base)
			next.base = *base
		}
		if model != nil {
			set("model", *model != old.model)
			next.model = *model
		}
		if in.Thinking != nil {
			set("thinking", *in.Thinking != old.thinking)
			next.thinking = *in.Thinking
		}
		if in.TokenParam != nil {
			set("token_param", *in.TokenParam != old.tokenParam)
			next.tokenParam = *in.TokenParam
		}
		if in.MaxTokens != nil {
			set("max_tokens", *in.MaxTokens != old.maxTokens)
			next.maxTokens = *in.MaxTokens
		}
		if in.TimeoutSeconds != nil {
			set("timeout_seconds", *in.TimeoutSeconds != old.timeout)
			next.timeout = *in.TimeoutSeconds
		}
		baseChanged := next.base != old.base
		oldKey, oldKS := s.key(old)
		keyReplaced, keyCleared := false, false
		switch {
		case key != nil:
			if next.base == "" {
				return errBaseURL("须填写服务地址")
			}
			if baseChanged || oldKS != keySet || *key != oldKey {
				sealedKey, err := s.seal(next.base, *key)
				if err != nil {
					return err
				}
				next.keyEnc = sql.NullString{String: sealedKey, Valid: true}
				keyReplaced = true
			}
		case in.ClearAPIKey:
			if old.keyEnc.Valid {
				next.keyEnc = sql.NullString{}
				keyCleared = true
			}
		case baseChanged && old.keyEnc.Valid:
			return apperr.BadRequest("qq_ai_key_required", "改服务地址须重新填写 API 密钥")
		}
		_, nextKS := s.key(&next)
		profileChanged := len(fields) > 0 || keyReplaced || keyCleared
		if profileChanged || !old.exists {
			next.profile = old.profile + 1
		}
		enabled, reason := old.enabled, ""
		if in.Enabled != nil {
			enabled = *in.Enabled
			if !enabled {
				reason = "manual"
			}
		}
		if enabled && (in.Enabled != nil || !profileChanged) {
			if next.base == "" || next.model == "" || nextKS != keySet {
				return errIncomplete()
			}
			if !next.tested() {
				return errUntested()
			}
		}
		if enabled && profileChanged && in.Enabled == nil {
			enabled, reason = false, "config_changed" // 原来启用着、模型配置变了：要重新测试
		}
		next.enabled = enabled
		if old.exists && len(fields) == 0 && !keyReplaced && !keyCleared && enabled == old.enabled {
			return nil
		}
		next.revision = old.revision + 1
		changedProfile = next.profile != old.profile
		if _, err := tx.ExecContext(ctx, `INSERT INTO qq_ai (id, revision, profile, enabled, base_url, model, thinking, token_param, max_tokens,
				timeout_seconds, key_enc, updated_at, updated_by) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET revision = excluded.revision, profile = excluded.profile, enabled = excluded.enabled,
				base_url = excluded.base_url, model = excluded.model, thinking = excluded.thinking, token_param = excluded.token_param,
				max_tokens = excluded.max_tokens, timeout_seconds = excluded.timeout_seconds, key_enc = excluded.key_enc,
				updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			next.revision, next.profile, next.enabled, next.base, next.model, next.thinking, next.tokenParam, next.maxTokens, next.timeout,
			next.keyEnc, now.Unix(), nullUser(actor.UserID)); err != nil {
			return err
		}
		rec := func(action string, detail map[string]any) error {
			detail["revision"] = next.revision
			return audit.Record(ctx, tx, audit.Entry{UserID: nullable(actor.UserID), Username: actor.Username, Action: action,
				Detail: detail, IP: actor.IP, At: now})
		}
		if len(fields) > 0 || !old.exists {
			detail := map[string]any{"fields": orderFields(fields)}
			if !old.exists {
				detail["created"] = true
			}
			if err := rec(ActionUpdated, detail); err != nil {
				return err
			}
		}
		if keyReplaced {
			if err := rec(ActionKeyReplaced, map[string]any{}); err != nil {
				return err
			}
		}
		if keyCleared {
			if err := rec(ActionKeyCleared, map[string]any{}); err != nil {
				return err
			}
		}
		switch {
		case enabled && !old.enabled:
			return rec(ActionEnabled, map[string]any{})
		case !enabled && old.enabled:
			return rec(ActionDisabled, map[string]any{"reason": reason})
		}
		return nil
	})
	if err != nil {
		return err
	}
	if changedProfile {
		s.dropTransport() // 换代：旧配置的空闲连接关掉
	}
	return nil
}

// orderFields 按 profileFields 的顺序排，结果总是一个数组（没有时是 []）。
func orderFields(fields []string) []string {
	out := []string{}
	for _, f := range profileFields {
		for _, g := range fields {
			if f == g {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

func nullUser(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: id != 0} }

func nullable(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}
