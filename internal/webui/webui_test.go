package webui

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// The embedded page is whole: index.html is there, every script and stylesheet it names is in
// the binary too, and it has no inline script or style, which the page's policy would block and
// leave the view blank in the browser while every test of the gateway passed.
func TestTheEmbeddedPageIsWholeAndHasNothingInline(t *testing.T) {
	files := Files()
	index, err := fs.ReadFile(files, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	refs := regexp.MustCompile(`(?:src|href)="/([^"]+)"`).FindAllStringSubmatch(string(index), -1)
	if len(refs) < 2 {
		t.Fatalf("index.html names %d files, want its script and its stylesheet:\n%s", len(refs), index)
	}
	for _, r := range refs {
		if _, err := fs.Stat(files, r[1]); err != nil {
			t.Errorf("index.html names %s, which is not embedded", r[1])
		}
	}
	if regexp.MustCompile(`<script(?:\s[^>]*)?>\s*[^<\s]`).Match(index) || strings.Contains(string(index), "<style") || strings.Contains(string(index), "style=") {
		t.Errorf("index.html has inline script or style:\n%s", index)
	}
}
