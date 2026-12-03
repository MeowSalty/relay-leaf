//go:build adminweb

package adminweb

import (
	"embed"
	"io/fs"
)

//go:embed dist
var bundled embed.FS

func staticFiles() fs.FS {
	files, err := fs.Sub(bundled, "dist")
	if err != nil {
		panic(err)
	}
	return files
}
