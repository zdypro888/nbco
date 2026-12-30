package documentindex

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"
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

func ReceiptText(ctx context.Context, root string, file store.File) (text string, scanned bool, err error) {
	if root == "" {
		return "", false, ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	select {
	case receiptSlots <- struct{}{}:
		defer func() { <-receiptSlots }()
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	var result extraction
	switch strings.ToLower(filepath.Ext(file.OriginalName)) {
	case ".pdf":
		// PDF page dimensions vary widely for ticket rolls. Bound the long
		// edge, and reserve the fifth page as a truncation sentinel.
		result, err = readPDF(ctx, root, file, pdfRender{"-scale-to", "1800", 5, receiptLanguage})
	case ".txt":
		result, err = extractPlain(ctx, root, file)
	case ".jpg", ".jpeg", ".png", ".webp", ".bmp", ".tif", ".tiff":
		// Use the actual image decoder even if the upload provided a text MIME.
		result, err = extractImage(ctx, root, file, receiptLanguage(ctx))
	default:
		return "", false, ErrUnsupported
	}
	if err != nil {
		return "", false, err
	}
	text = strings.TrimSpace(result.Text)
	if result.Truncated || utf8.RuneCountInString(text) > 12000 {
		return "", false, ErrUnsafeInput
	}
	if text == "" {
		return "", false, errors.New("没有可辨认的文字")
	}
	return text, strings.HasSuffix(result.Extractor, "-ocr"), nil
}
