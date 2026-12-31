package httpapi

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/zdypro888/ihtml"
)

// All modules in a release share a directory. Relative ES imports resolve
// under that directory without rewriting source or versioning each import.
type webBundle struct {
	prefix string
	files  map[string]webFile
}

type webFile struct {
	raw, compressed []byte
}

var controlCenter = sync.OnceValue(func() *webBundle {
	return buildWebBundle(mustWebAssetFS())
})

func buildWebBundle(files fs.FS) *webBundle {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		panic(err)
	}
	result := &webBundle{files: make(map[string]webFile, len(entries))}
	version := sha256.New()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasSuffix(name, ".test.js") {
			continue
		}
		raw, err := fs.ReadFile(files, name)
		if err != nil {
			panic(err)
		}
		if name == "assistant.js" {
			raw = bytes.ReplaceAll(raw, []byte("__IHTML_VERSION__"), []byte(ihtml.UIVersion))
		}
		fmt.Fprintf(version, "%s:%x\n", name, sha256.Sum256(raw))
		// WebP is already compressed. Avoid spending startup time and a
		// second copy of the wallpaper on a gzip representation.
		if path.Ext(name) == ".webp" {
			result.files[name] = webFile{raw: raw}
			continue
		}
		var buf bytes.Buffer
		zip := gzip.NewWriter(&buf)
		if _, err := zip.Write(raw); err != nil {
			panic(err)
		}
		if err := zip.Close(); err != nil {
			panic(err)
		}
		result.files[name] = webFile{raw: raw, compressed: buf.Bytes()}
	}
	result.prefix = fmt.Sprintf("/assets/%x/", version.Sum(nil)[:12])
	return result
}

// Only versioned URLs get long-lived caching. Also serve the older flat
// URLs with revalidation, including requests from a previously opened tab.
func (b *webBundle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, versioned := strings.CutPrefix(r.URL.Path, b.prefix)
	if !versioned {
		name = strings.TrimPrefix(r.URL.Path, "/assets/")
	}
	asset, ok := b.files[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	headers := w.Header()
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("Vary", "Accept-Encoding")
	if versioned {
		headers.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		headers.Set("Cache-Control", "no-cache")
	}
	switch path.Ext(name) {
	case ".js":
		headers.Set("Content-Type", "text/javascript; charset=utf-8")
	case ".css":
		headers.Set("Content-Type", "text/css; charset=utf-8")
	case ".webp":
		headers.Set("Content-Type", "image/webp")
	case ".svg":
		headers.Set("Content-Type", "image/svg+xml")
	}
	body := asset.raw
	for coding := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		if strings.EqualFold(strings.TrimSpace(coding), "gzip") && len(asset.compressed) > 0 && len(asset.compressed) < len(body) {
			body = asset.compressed
			headers.Set("Content-Encoding", "gzip")
			break
		}
	}
	headers.Set("ETag", fmt.Sprintf(`"%s-%s-%s"`, b.prefix, name, headers.Get("Content-Encoding")))
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
}
