package ginhandler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(TraceID, "trace-1")
	})
	return r
}

func decodeJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var got map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got), "body=%q", w.Body.String())
	return got
}

func TestWrapSuccess(t *testing.T) {
	r := newRouter()
	r.GET("/ok", Wrap(func(c *gin.Context) (any, string, error) {
		return gin.H{"id": 7}, "done", nil
	}))

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ok", nil))

	require.Equal(t, http.StatusOK, w.Code)
	got := decodeJSON(t, w)
	require.Equal(t, float64(CodeSuccess), got["code"])
	require.Equal(t, "done", got["message"])
	require.Equal(t, "trace-1", got["trace_id"])
	require.Equal(t, float64(7), got["data"].(map[string]any)["id"])
}

func TestWrapBusinessErrorHidesErrorText(t *testing.T) {
	r := newRouter()
	r.GET("/bad", Wrap(func(c *gin.Context) (any, string, error) {
		return nil, "", InternalError(assertErr("密码=123"))
	}))

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/bad", nil))

	require.Equal(t, http.StatusInternalServerError, w.Code)
	got := decodeJSON(t, w)
	require.Equal(t, float64(CodeUnknownError), got["code"])
	require.Equal(t, "服务器内部错误", got["message"])
	require.Nil(t, got["data"], "错误响应 data 应为 null: %v", got)
	require.Equal(t, "trace-1", got["trace_id"])
}

// 当前实现的行为：普通 error 会原样进 message，可能带出内部地址/连接串。
func TestWrapPlainErrorLeaksRawMessage(t *testing.T) {
	r := newRouter()
	r.GET("/raw", Wrap(func(c *gin.Context) (any, string, error) {
		return nil, "", assertErr("dial tcp 10.0.0.1:3306: refused")
	}))

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/raw", nil))

	require.Equal(t, http.StatusInternalServerError, w.Code)
	got := decodeJSON(t, w)
	require.Equal(t, float64(CodeUnknownError), got["code"])
	require.Equal(t, "dial tcp 10.0.0.1:3306: refused", got["message"])
}

func TestErrorDataConstructors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   int
		wantMsg    string
	}{
		{"ParamError", ParamError(), http.StatusBadRequest, CodeParamError, "参数错误"},
		{"ParamNotLegalError", ParamNotLegalError(), http.StatusBadRequest, CodeInvalidParam, "参数错误"},
		{"LoginAccountError", LoginAccountError(), http.StatusUnauthorized, CodeParamError, "账号或密码错误，请重新输入"},
		{"StatusUnauthorizedError", StatusUnauthorizedError(401001, "token 过期"), http.StatusUnauthorized, 401001, "token 过期"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.err.(ErrorData)
			require.True(t, ok, "类型 = %T, want ErrorData", tc.err)
			require.Equal(t, tc.wantStatus, got.StatusCode)
			require.Equal(t, tc.wantCode, got.ErrorCode)
			require.Equal(t, tc.wantMsg, got.Message)
		})
	}
}

type assertErr string

func (e assertErr) Error() string { return string(e) }
