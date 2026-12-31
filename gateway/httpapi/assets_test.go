package httpapi

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zdypro888/ihtml"
)

func TestEmbeddedIHTMLVersion(t *testing.T) {
	source := string(controlCenter().files["assistant.js"].raw)
	if strings.Contains(source, "__IHTML_VERSION__") || !strings.Contains(source, `const sdkVersion = "`+ihtml.UIVersion+`"`) {
		t.Fatal("assistant must use the embedded SDK asset version")
	}
}

func TestEmbeddedControlCenterAssets(t *testing.T) {
	h := (&Server{}).Handler()
	get := func(path, encoding, etag string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Accept-Encoding", encoding)
		r.Header.Set("If-None-Match", etag)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	index := get("/", "", "")
	b := controlCenter()
	prefix := b.prefix
	html := index.Body.String()
	if index.Header().Get("Cache-Control") != "no-store" || !strings.Contains(html, prefix+"app.js") ||
		!strings.Contains(html, prefix+"app.css") || !strings.Contains(html, prefix+"shell.css") ||
		!strings.Contains(html, prefix+"workspace.css") || !strings.Contains(html, prefix+"mark.svg") || !strings.Contains(html, `data-assets="`+prefix+`"`) ||
		strings.Contains(html, "{{ASSET_PREFIX}}") || strings.Contains(html, "/ui/ihtml.") {
		t.Fatal("incorrect Web entry point")
	}
	// Verify every relative dependency in the actual embed.FS, including
	// imports of imported modules. A missing asset prevents login altogether.
	imports := regexp.MustCompile(`(?:from\s+["']|import\(\s*["']|url\(\s*["']?)\./([^"')?#]+)`)
	var raw, transfer int
	for name, file := range b.files {
		if strings.HasSuffix(name, ".test.js") {
			t.Fatal("unexpected test asset")
		}
		if strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".css") {
			for _, match := range imports.FindAllSubmatch(file.raw, -1) {
				if _, ok := b.files[string(match[1])]; !ok {
					t.Errorf("missing %s imported by %s", match[1], name)
				}
			}
		}
		uri := prefix + name
		plain := get(uri, "gzip;q=0, br", "")
		compressed := get(uri, "br, gzip, deflate", "")
		raw += plain.Body.Len()
		transfer += compressed.Body.Len()
		if plain.Code != 200 || !bytes.Equal(plain.Body.Bytes(), file.raw) || plain.Header().Get("Content-Encoding") != "" ||
			!strings.Contains(plain.Header().Get("Cache-Control"), "immutable") || compressed.Code != 200 ||
			compressed.Header().Get("Vary") != "Accept-Encoding" || plain.Header().Get("Content-Type") != compressed.Header().Get("Content-Type") {
			t.Fatalf("bad response for %s", name)
		}
		if strings.HasSuffix(name, ".webp") {
			if plain.Header().Get("Content-Type") != "image/webp" || compressed.Header().Get("Content-Encoding") != "" ||
				!bytes.Equal(compressed.Body.Bytes(), file.raw) || len(file.raw) < 12 || string(file.raw[8:12]) != "WEBP" {
				t.Fatalf("invalid WebP response for %s", name)
			}
		}
		if compressed.Header().Get("Content-Encoding") == "gzip" {
			zip, err := gzip.NewReader(compressed.Body)
			if err != nil {
				t.Fatal(err)
			}
			content, err := io.ReadAll(zip)
			if err != nil || !bytes.Equal(content, file.raw) {
				t.Fatalf("invalid compressed asset %s", name)
			}
			if err := zip.Close(); err != nil {
				t.Fatal(err)
			}
			if compressed.Header().Get("ETag") == plain.Header().Get("ETag") {
				t.Fatal("non-distinct representations")
			}
		}
		if w := get(uri, "gzip", compressed.Header().Get("ETag")); w.Code != 304 || w.Body.Len() != 0 {
			t.Fatalf("ETag miss %s", name)
		}
	}
	t.Logf("all control center assets: %d plain bytes, %d gzip bytes", raw, transfer)
	if transfer >= raw || raw == 0 {
		t.Fatal("no compression")
	}
	if w := get("/assets/app.js?v=work-2", "", ""); w.Code != 200 || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatal("flat URL no longer works")
	}
	for _, p := range []string{"/assets/", "/assets/app.test.js", prefix + "app.test.js", prefix + "index.html"} {
		if w := get(p, "", ""); w.Code != 404 {
			t.Fatal("unexpected asset", p, w.Code)
		}
	}
}

func TestWebBundleVersionIncludesNestedDependencies(t *testing.T) {
	files := fstest.MapFS{"a.js": {Data: []byte(`import {b} from "./b.js";`)}, "b.js": {Data: []byte("export const b=1;")}}
	first := buildWebBundle(files)
	if first.prefix != buildWebBundle(files).prefix {
		t.Fatal("unstable prefix")
	}
	files["b.js"].Data = []byte("export const b=2;")
	if first.prefix == buildWebBundle(files).prefix {
		t.Fatal("changed module didn't invalidate the bundle")
	}
}
