package main

import (
	"slices"
	"testing"
)

func TestAvailableToolsReportOnlyExecutableEvidence(t *testing.T) {
	var lookedUp []string
	found := map[string]bool{"python3": true, "git": true, "custom-converter": true}
	exists := func(name string) bool {
		lookedUp = append(lookedUp, name)
		return found[name]
	}
	extra := []string{"custom-converter", "absent", "/home/a/bin/tool", "C:\\bin\\tool", "tool --flag", "--option", "a;b", ""}
	got := availableTools(extra, exists)
	if !slices.Equal(got, []string{"python", "git", "tool:custom-converter"}) {
		t.Fatalf("interpreter was treated as document support, or tool not discovered: %v", got)
	}
	for _, invalid := range extra[2:] {
		if slices.Contains(lookedUp, invalid) {
			t.Fatalf("looked up an argument or path %q", invalid)
		}
	}
	found["pdftotext"], found["tesseract"] = true, true
	delete(found, "python3")
	got = availableTools(nil, exists)
	if !slices.Equal(got, []string{"git", "pdftotext", "tesseract"}) {
		t.Fatalf("missing native document tools: %v", got)
	}
}
