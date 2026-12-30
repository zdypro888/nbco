package evalspec

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParsePrivateMultiTurn(t *testing.T) {
	good := json.RawMessage(`{"fixture":"expense","role":"employee","turns":[{"input":"请核对","role":"finance","state":{"posted_minor":4000}},{"input":"继续"}]}`)
	_, steps, err := Parse("api", "示例", good)
	if err != nil || len(steps) != 3 || steps[2].Role != "finance" || steps[1].Channel != "api" {
		t.Fatal(steps, err)
	}
	for _, bad := range []string{`{"role":"pretend"}`, `{"foo":1}`, `{"turns":[{"input":"a@example.org"}]}`, `{"turns":[{"input":"a\u0040example.org"}]}`, `{"fixture":"expense","state":{"tasks":3}}`, `{"turns":[{"input":""}]}`, `{"max_questions":-1}`, `{"fixture":"expense","tool_results":{"record_expense":"ok"}}`, `null`, `[]`} {
		if _, _, err := Parse("api", "示例", json.RawMessage(bad)); err == nil {
			t.Fatal(bad)
		}
	}
	if _, _, err = Parse("api", "员工 13600123456", nil); err == nil {
		t.Fatal("identifier accepted")
	}
	if s := Redact("测试 employee@example.com https://example.com/12345"); strings.Contains(s, "example") {
		t.Fatal(s)
	}
}
