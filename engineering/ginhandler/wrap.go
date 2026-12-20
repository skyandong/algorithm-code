package ginhandler

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// TraceID 上下文里存 trace id 的 key。
const TraceID = "traceID"

// Response 统一响应结构。
type Response struct {
	Code    int         `json:"code"`     // 状态码
	Message string      `json:"message"`  // 消息
	Data    interface{} `json:"data"`     // 数据
	TraceID string      `json:"trace_id"` // 跟踪 ID
}

// HandlerFunc 业务处理器：返回 data、message、err。
type HandlerFunc func(*gin.Context) (data interface{}, message string, err error)

// Wrap 把返回 (data, message, err) 的处理器包装成 gin.HandlerFunc：
// ErrorData 按自带状态码/错误码返回；其他 error 一律 500 并直接暴露 err.Error()。
func Wrap(handler HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		traceID := c.GetString(TraceID)
		data, message, err := handler(c)
		if err != nil {
			v, ok := err.(ErrorData)
			if !ok {
				c.AbortWithStatusJSON(http.StatusInternalServerError, &Response{
					Code:    CodeUnknownError,
					Message: err.Error(),
					TraceID: traceID,
				})
				return
			}

			c.AbortWithStatusJSON(v.StatusCode, &Response{
				Code:    v.ErrorCode,
				Message: v.Message,
				TraceID: traceID,
			})
			return
		}

		c.JSON(http.StatusOK, &Response{
			Code:    CodeSuccess,
			Message: message,
			Data:    data,
			TraceID: traceID,
		})
	}
}
