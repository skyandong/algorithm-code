// 从 autils server/ginserver 提取：统一响应码、错误数据、Wrap 适配器。

package ginhandler

import (
	"fmt"
	"net/http"

	"github.com/sirupsen/logrus"
)

const (
	CodeSuccess      = 0
	CodeUnknownError = 100010001

	CodeParamError   = 100010002
	CodeInvalidParam = 100010003
)

// ErrorData 业务错误：状态码、错误码、给用户看的消息。
type ErrorData struct {
	StatusCode int    // 状态码
	ErrorCode  int    // 错误码
	Message    string // 错误消息
}

func (e ErrorData) Error() string {
	return fmt.Sprintf("status: %d, code: %d, message: %s", e.StatusCode, e.ErrorCode, e.Message)
}

// ParamNotLegalError 参数不合法。
func ParamNotLegalError() error {
	return ErrorData{
		StatusCode: http.StatusBadRequest,
		ErrorCode:  CodeInvalidParam,
		Message:    "参数错误",
	}
}

// ParamError 参数错误。
func ParamError() error {
	return ErrorData{
		StatusCode: http.StatusBadRequest,
		ErrorCode:  CodeParamError,
		Message:    "参数错误",
	}
}

// InternalError 服务器内部错误：只记日志，不把 err 内容返回给调用方。
func InternalError(err error) error {
	logrus.Error(err)
	return ErrorData{
		StatusCode: http.StatusInternalServerError,
		ErrorCode:  CodeUnknownError,
		Message:    "服务器内部错误",
	}
}

// LoginAccountError 登录账号或密码错误。
func LoginAccountError() error {
	return ErrorData{
		StatusCode: http.StatusUnauthorized,
		ErrorCode:  CodeParamError,
		Message:    "账号或密码错误，请重新输入",
	}
}

// StatusUnauthorizedError 自定义 401。
func StatusUnauthorizedError(code int, message string) error {
	return ErrorData{
		StatusCode: http.StatusUnauthorized,
		ErrorCode:  code,
		Message:    message,
	}
}
