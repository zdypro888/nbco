package documentindex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestReceiptCrossCheckIsBoundedAndOptional(t *testing.T) {
	dir := t.TempDir()
	writeTestCommand(t, dir, "pdftotext", "#!/bin/sh\nprintf '%s' \"$LAYER\"\n")
	writeTestCommand(t, dir, "pdftoppm", `#!/bin/sh
for arg in "$@"; do prefix="$arg"; done
printf stub > "${prefix}-1.png"
`)
	writeTestCommand(t, dir, "tesseract", `#!/bin/sh
case "$4" in
  chi_sim)
    printf 'x' >> "$MARK"
    case "$ALT" in
      fail) exit 1;;
      slow) exec /bin/sleep 10;;
    esac
    printf '%s' "$ALT";;
  *) printf '%s' "$PRIMARY";;
esac
`)
	t.Setenv("PATH", dir)
	mark := filepath.Join(dir, "mark")
	t.Setenv("MARK", mark)
	if err := os.WriteFile(filepath.Join(dir, "scan"), []byte("stub"), 0600); err != nil {
		t.Fatal(err)
	}
	setLang := func(v extractorCapabilities, at time.Time) {
		extractorCapabilityCache.Lock()
		defer extractorCapabilityCache.Unlock()
		extractorCapabilityCache.at, extractorCapabilityCache.value = at, v
	}
	extractorCapabilityCache.Lock()
	old, when := extractorCapabilityCache.value, extractorCapabilityCache.at
	extractorCapabilityCache.Unlock()
	defer setLang(old, when)
	const mixed = "矿泉水 24 Hh 20.00"
	const clean = "矿泉水 24 瓶 20.00"
	for _, tc := range []struct {
		name, ext, text, alt      string
		scanned, retry, different bool
	}{
		{"photo", "png", mixed, clean, true, true, true},
		{"scanned PDF", "pdf", mixed, clean, true, true, true},
		{"text layer", "pdf", mixed, clean, false, false, false},
		{"all Latin", "png", "Receipt 24 USD", clean, true, false, false},
		{"all Chinese", "png", clean, mixed, true, false, false},
		{"identical", "png", mixed, mixed, true, true, false},
		{"error", "png", mixed, "fail", true, true, false},
		{"timeout", "png", mixed, "slow", true, true, false},
		{"one language", "png", mixed, clean, true, false, false},
		{"short deadline", "png", mixed, clean, true, false, false},
		{"large primary", "png", mixed + strings.Repeat("纸", 6000), clean, true, false, false},
		{"long alternative", "png", mixed, strings.Repeat("X", 12000), true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lang := "chi_sim+eng"
			if tc.name == "one language" {
				lang = "eng"
			}
			setLang(extractorCapabilities{tesseractLanguage: lang}, time.Now())
			t.Setenv("LAYER", "")
			if !tc.scanned {
				t.Setenv("LAYER", tc.text)
			}
			t.Setenv("PRIMARY", tc.text)
			t.Setenv("ALT", tc.alt)
			if err := os.WriteFile(mark, nil, 0600); err != nil {
				t.Fatal(err)
			}
			f := store.File{OriginalName: "a." + tc.ext, StoragePath: "scan"}
			ctx := t.Context()
			if tc.name == "short deadline" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
			}
			r, err := ReadReceipt(ctx, dir, f)
			hits, e := os.ReadFile(mark)
			want := ReceiptReading{Text: tc.text, Scanned: tc.scanned}
			if tc.different {
				want.Alternate = tc.alt
			}
			if err != nil || r != want || e != nil || len(hits) > 1 || (len(hits) == 1) != tc.retry {
				t.Fatalf("primary=%d alternate=%d scanned=%t calls=%q err=%v", len(r.Text), len(r.Alternate), r.Scanned, hits, err)
			}
		})
	}
}
