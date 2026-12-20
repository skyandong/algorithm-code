package ginhandler

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInternalErrorLogsCauseReturnsFixedMessage(t *testing.T) {
	cause := assertErr("密码=123")
	got := InternalError(cause)

	ed, ok := got.(ErrorData)
	require.True(t, ok)
	require.Equal(t, 500, ed.StatusCode)
	require.Equal(t, CodeUnknownError, ed.ErrorCode)
	require.Equal(t, "服务器内部错误", ed.Message)
	require.False(t, strings.Contains(got.Error(), "密码"))
}
