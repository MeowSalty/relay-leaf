package adminweb

import (
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"relay-leaf/backend/internal/logging"
)

func Handler() http.Handler {
	files := staticFiles()
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		logger := logging.FromContext(req.Context())
		if files == nil {
			logger.Warn("adminweb.assets_unavailable",
				"path", req.URL.Path,
				"reason", "assets_not_embedded",
			)
			http.Error(w, "management assets were not embedded in this build", http.StatusServiceUnavailable)
			return
		}
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(req.URL.Path, "/admin/")
		if strings.HasPrefix(name, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			http.StripPrefix("/admin/", http.FileServer(http.FS(files))).ServeHTTP(w, req)
			if logger.Enabled(req.Context(), slog.LevelDebug) {
				logger.Debug("adminweb.request.served",
					"method", req.Method,
					"path", req.URL.Path,
				)
			}
			return
		}
		page, err := fs.ReadFile(files, "index.html")
		if err != nil {
			logger.Warn("adminweb.assets_unavailable",
				"path", req.URL.Path,
				"reason", "index_read_failed",
			)
			http.Error(w, "management page is unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		if req.Method != http.MethodHead {
			_, _ = w.Write(page)
		}
		if logger.Enabled(req.Context(), slog.LevelDebug) {
			logger.Debug("adminweb.request.served",
				"method", req.Method,
				"path", req.URL.Path,
			)
		}
	})
}
