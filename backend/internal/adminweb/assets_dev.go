//go:build !adminweb

package adminweb

import "io/fs"

func staticFiles() fs.FS { return nil }
