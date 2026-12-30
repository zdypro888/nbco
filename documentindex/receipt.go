package documentindex

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zdypro888/nbco/store"
)

// Interactive recognition does not enqueue indexing or retain an OCR copy.
// The caller verifies ownership first. Never send a partial receipt to a model.
var receiptSlots = make(chan struct{}, 2)

// For number-heavy lines, trying Latin characters first helps keep adjacent
// Chinese units distinct from digits. Keep the single-language fallback.
func receiptLanguage(ctx context.Context) string {
	lang := preferredTesseractLanguage(ctx)
	if lang == "chi_sim+eng" {
		return "eng+chi_sim"
	}
	return lang
}

// ReceiptReading keeps two local readings of one immutable receipt separate.
type ReceiptReading struct {
	Text      string
	Scanned   bool
	Alternate string
}

func ReceiptText(ctx context.Context, root string, file store.File) (string, bool, error) {
	r, err := readReceipt(ctx, root, file, false)
	return r.Text, r.Scanned, err
}

// ReadReceipt can also recover Chinese names and units misread as Latin letters.
func ReadReceipt(ctx context.Context, root string, file store.File) (ReceiptReading, error) {
	return readReceipt(ctx, root, file, true)
}

func mixedReceiptScripts(text string) bool {
	var han, latin bool
	for _, c := range text {
		han = han || unicode.Is(unicode.Han, c)
		latin = latin || unicode.Is(unicode.Latin, c)
		if han && latin {
			return true
		}
	}
	return false
}

func readReceipt(ctx context.Context, root string, file store.File, crossCheck bool) (ReceiptReading, error) {
	if root == "" {
		return ReceiptReading{}, ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	select {
	case receiptSlots <- struct{}{}:
		defer func() { <-receiptSlots }()
	case <-ctx.Done():
		return ReceiptReading{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return ReceiptReading{}, err
	}
	var result extraction
	var err error
	render := pdfRender{"-scale-to", "1800", 5, receiptLanguage}
	switch strings.ToLower(filepath.Ext(file.OriginalName)) {
	case ".pdf":
		// PDF page dimensions vary widely for ticket rolls. Bound the long
		// edge, and reserve the fifth page as a truncation sentinel.
		result, err = readPDF(ctx, root, file, render)
	case ".txt":
		result, err = extractPlain(ctx, root, file)
	case ".jpg", ".jpeg", ".png", ".webp", ".bmp", ".tif", ".tiff":
		// Use the actual image decoder even if the upload provided a text MIME.
		result, err = extractImage(ctx, root, file, receiptLanguage(ctx))
	default:
		return ReceiptReading{}, ErrUnsupported
	}
	if err != nil {
		return ReceiptReading{}, err
	}
	text := strings.TrimSpace(result.Text)
	const maxReceiptRunes = 12000
	n := utf8.RuneCountInString(text)
	if result.Truncated || n > maxReceiptRunes {
		return ReceiptReading{}, ErrUnsafeInput
	}
	if text == "" {
		return ReceiptReading{}, errors.New("没有可辨认的文字")
	}
	r := ReceiptReading{Text: text, Scanned: strings.HasSuffix(result.Extractor, "-ocr")}
	if !crossCheck || !r.Scanned || n > maxReceiptRunes/2 || !mixedReceiptScripts(text) || receiptLanguage(ctx) != "eng+chi_sim" {
		return r, nil
	}
	// Keep the original slot, deadline and combined text budget. An optional
	// reading must never displace a complete primary scan.
	const retryLimit = 4 * time.Second
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= retryLimit {
		return r, nil
	}
	retry, stop := context.WithTimeout(ctx, retryLimit)
	defer stop()
	var alt extraction
	if result.Extractor == "pdf-ocr" {
		render.language = func(context.Context) string { return "chi_sim" }
		alt, err = extractPDFOCR(retry, root, file, render)
	} else {
		alt, err = extractImage(retry, root, file, "chi_sim")
	}
	if ctx.Err() != nil {
		return ReceiptReading{}, ctx.Err()
	}
	if err == nil && !alt.Truncated && alt.Text != text && n+utf8.RuneCountInString(alt.Text) <= maxReceiptRunes {
		r.Alternate = alt.Text
	}
	return r, nil
}
