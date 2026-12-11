// Package apperr 定义"可以原样告诉前端"的错误：HTTP 状态码、供代码判断的稳定代号、给人看的中文说明。
// 业务包返回 *apperr.Error，HTTP 层统一转成 {"code": ..., "detail": ...}。
package apperr

import (
	"errors"
	"net/http"
)

type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func New(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// BadRequest 用于输入不合规则，例如比例合计不是 100%。
func BadRequest(code, message string) *Error {
	return New(http.StatusBadRequest, code, message)
}

// NotFound 的 what 是对象的中文名，例如 NotFound("成员") → "成员不存在"。
func NotFound(what string) *Error {
	return New(http.StatusNotFound, "not_found", what+"不存在")
}

func Forbidden() *Error {
	return New(http.StatusForbidden, "forbidden", "没有权限执行此操作")
}

// As 取出错误链里的 *Error。
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// IsNotFound 判断是否是 NotFound 产生的错误。
func IsNotFound(err error) bool {
	e, ok := As(err)
	return ok && e.Status == http.StatusNotFound
}

// ReasonsError 是带着机器可读原因的错误（如 409 member_in_use 的 shares、earned、payments）：HTTP 层把 Reasons 放进错误体的
// reasons，前端按代号显示，不用解析说明。错误链里是那个 *Error。
type ReasonsError struct {
	Err     *Error
	Reasons []string
}

func (e *ReasonsError) Error() string { return e.Err.Error() }
func (e *ReasonsError) Unwrap() error { return e.Err }

// ErrorReasons 是原因代号（总是非 nil）。
func (e *ReasonsError) ErrorReasons() []string {
	if e.Reasons == nil {
		return []string{}
	}
	return e.Reasons
}

// WithReasons 给 err 带上原因代号。
func WithReasons(err *Error, reasons ...string) error {
	return &ReasonsError{Err: err, Reasons: reasons}
}
