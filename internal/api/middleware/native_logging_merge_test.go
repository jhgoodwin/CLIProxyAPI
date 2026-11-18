package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
)

func TestNativeLoggingWaitsForAuthenticationAfterLoggingSetup(t *testing.T) {
	for _, authenticated := range []bool{false, true} {
		t.Run(map[bool]string{false: "rejected", true: "accepted"}[authenticated], func(t *testing.T) {
			spy := &spyRequestLogger{underlying: logging.NewFileRequestLogger(true, t.TempDir(), "", 10)}
			router := gin.New()
			router.Use(logging.GinLogrusLogger())
			router.Use(func(c *gin.Context) {
				c.Set(NativeRouteLoggingContextKey, true)
				c.Next()
			})
			router.Use(RequestLoggingMiddleware(spy))
			router.Use(func(c *gin.Context) {
				if !authenticated {
					c.AbortWithStatus(http.StatusUnauthorized)
					return
				}
				c.Request = c.Request.WithContext(WithNativeRouteAuthenticated(c.Request.Context()))
				CaptureAuthenticatedRequestBody(c)
				c.Next()
			})
			router.NoRoute(func(c *gin.Context) { c.Status(http.StatusNotFound) })

			body := &countingNativeLoggingBody{Reader: strings.NewReader("payload")}
			req := httptest.NewRequest(http.MethodPost, "/v1/native", body)
			req.ContentLength = -1
			router.ServeHTTP(httptest.NewRecorder(), req)
			if authenticated {
				if body.read == 0 || spy.lastLogRequestID == "" {
					t.Fatal("authenticated native 404 must capture body and log request")
				}
			} else if body.read != 0 || spy.lastLogRequestID != "" {
				t.Fatal("rejected native request must not read body or produce request log")
			}
		})
	}
}

type countingNativeLoggingBody struct {
	*strings.Reader
	read int
}

func (b *countingNativeLoggingBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.read += n
	return n, err
}

func (b *countingNativeLoggingBody) Close() error { return nil }
