package documentindex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestReceiptTextIsBounded(t *testing.T) {
	dir := t.TempDir()
	f := store.File{OriginalName: "receipt.TXT", StoragePath: "f"}
	for _, tc := range []struct {
		text string
		ok   bool
	}{
		{"餐费 123.56", true}, {"  ", false}, {strings.Repeat("价", 12001), false},
	} {
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte(tc.text), 0600); err != nil {
			t.Fatal(err)
		}
		got, ocr, err := ReceiptText(t.Context(), dir, f)
		if (err == nil) != tc.ok || ocr || (tc.ok && got != tc.text) || (!tc.ok && got != "") {
			t.Fatalf("unexpected text len=%d, %v, %v", len(got), ocr, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := ReceiptText(ctx, dir, f); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f.OriginalName = "receipt.zip"
	if _, _, err := ReceiptText(t.Context(), dir, f); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}
