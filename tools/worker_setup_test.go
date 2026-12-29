package tools

import (
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestWorkerSetupMessages(t *testing.T) {
	const code = "wbc_example"
	worker := &store.User{ID: 2, Name: "A <B>"}
	for _, text := range []string{
		createWorkerToolResult(Deps{}, worker, code),
		createWorkerToolResult(Deps{PublicBaseURL: "https://nbco.example.org/"}, worker, code),
		workerBindCodeToolResult(code),
	} {
		if strings.Count(text, code) != 1 || !strings.Contains(text, "服务地址 -</pre>") || strings.Contains(text, "<B>") || strings.Contains(text, "/downloads/worker/") {
			t.Fatal("setup should show a single code, a platform-neutral instruction and no code in the shell snippet")
		}
	}
}
