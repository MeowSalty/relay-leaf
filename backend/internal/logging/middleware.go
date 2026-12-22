package logging

import (
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
)

const maxStackBytes = 4096

type statusRecorder struct {
	http.ResponseWriter
	headerWritten bool
	status        int
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.headerWritten {
		r.headerWritten = true
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if !r.headerWritten {
		r.headerWritten = true
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(p)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// HTTPMiddleware injects a request_id and scoped logger into the request
// context and recovers panics. http.ErrAbortHandler is logged as WARN and
// re-panicked to preserve net/http abort semantics.
func HTTPMiddleware(logger *slog.Logger, component string, next http.Handler) http.Handler {
	base := Ensure(logger).With("component", component)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requestID := RequestIDFromContext(req.Context())
		if requestID == "" {
			requestID = rand.Text()
		}
		reqLogger := base.With("request_id", requestID)
		ctx := WithRequestID(req.Context(), requestID)
		ctx = WithLogger(ctx, reqLogger)
		req = req.WithContext(ctx)

		rec := &statusRecorder{ResponseWriter: w}
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if recovered == http.ErrAbortHandler {
				reqLogger.Warn("http.response_aborted",
					"method", req.Method,
					"path", req.URL.Path,
					"reason", "response_aborted",
				)
				panic(http.ErrAbortHandler)
			}
			stack := string(debug.Stack())
			if len(stack) > maxStackBytes {
				stack = stack[:maxStackBytes]
			}
			reqLogger.Error("http.panic_recovered",
				"method", req.Method,
				"path", req.URL.Path,
				"panic", fmt.Sprint(recovered),
				"stack", stack,
			)
			if !rec.headerWritten {
				if component == "management" {
					rec.Header().Set("Content-Type", "application/problem+json")
					rec.WriteHeader(http.StatusInternalServerError)
					_, _ = rec.Write([]byte(`{"type":"about:blank","title":"Internal Server Error","status":500,"detail":"internal server error","code":"internal_error"}` + "\n"))
				} else {
					rec.Header().Set("Content-Type", "application/json")
					rec.WriteHeader(http.StatusInternalServerError)
					_, _ = rec.Write([]byte(`{"error":{"code":"internal_error","message":"internal server error"}}` + "\n"))
				}
			}
		}()

		next.ServeHTTP(rec, req)
	})
}
