# ginhandler — Gin 统一响应/错误码

来源：autils `server/ginserver`（`resp.go` + `error.go`）。

用法：

```go
r := gin.New()
r.GET("/users/:id", Wrap(func(c *gin.Context) (any, string, error) {
    u, err := svc.Get(c.Param("id"))
    if err != nil {
        return nil, "", InternalError(err)
    }
    return u, "", nil
}))
```

返回：成功 `200 {"code":0,"message":"","data":...,"trace_id":...}`；
`ErrorData` 按其 `StatusCode/ErrorCode` 返回；普通 error 统一 500 + `CodeUnknownError`，
**消息是 err.Error() 原文**，可能带连接串/内部地址，敏感场景先用 InternalError 包一层。

约定：
- trace id 从 `c.GetString(TraceID)` 取，由中间件写入（提取时未带会打日志的 Boss 中间件）。
- 400 段有 `CodeParamError` / `CodeInvalidParam` 两套码，都返回同一句「参数错误」。
