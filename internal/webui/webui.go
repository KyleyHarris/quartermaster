// Package webui holds the live view's page, built from ui/ and embedded in the binary, so a
// gateway installed with go install serves its page with no Node on the machine (D-023). The
// built files are committed; the gate checks they match the source.
package webui

import (
	"embed"
	"io/fs"
)

//go:embed dist
var dist embed.FS

// Files returns the page's files, rooted at the page: index.html and assets/.
func Files() fs.FS {
	f, err := fs.Sub(dist, "dist")
	if err != nil {
		// The directory is part of the binary; it cannot be missing at run time.
		panic(err)
	}
	return f
}
