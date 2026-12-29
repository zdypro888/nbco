package httpapi

import (
	"context"
	"strings"
	"sync"
	"testing"

	ihtml "github.com/zdypro888/ihtml"

	"github.com/zdypro888/nbco/chat"
)

func TestIHTMLBackendPublishesRuntimeModelOnly(t *testing.T) {
	backend := &ihtmlChatBackend{
		orch: &chat.Orchestrator{}, provider: "openai", timeoutMS: 1234,
		model: func(context.Context) string { return "runtime/model" },
	}
	models, err := backend.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !models.ModelReady || models.CurrentModel != "runtime/model" || len(models.Models) != 1 || models.ModelSelect || len(models.AgentModes) != 1 || models.AgentModes[0] != "deep" {
		t.Fatalf("models = %+v", models)
	}
}

func TestNilIHTMLBackendReportsUnavailableModel(t *testing.T) {
	var backend *ihtmlChatBackend
	models, err := backend.Models(context.Background())
	if err != nil || models.ModelReady || models.Provider != "" || models.RequestTimeoutMS != 0 {
		t.Fatalf("nil backend models = %+v, err=%v", models, err)
	}
}

func TestIHTMLEmitterOwnsMonotonicEventIdentity(t *testing.T) {
	var mu sync.Mutex
	events := make([]ihtml.ChatStreamEvent, 0, 32)
	emit := newIHTMLEmitter("run-1", func(event ihtml.ChatStreamEvent) error {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
		return nil
	})
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := emit(ihtml.ChatStreamEvent{Type: ihtml.ChatStreamAssistantStatus}); err != nil {
				t.Errorf("emit: %v", err)
			}
		}()
	}
	wg.Wait()
	if len(events) != 32 {
		t.Fatalf("events = %d", len(events))
	}
	for index, event := range events {
		if event.RunID != "run-1" || event.TurnID != "run-1_turn" || event.Seq != int64(index+1) {
			t.Fatalf("event[%d] = %+v", index, event)
		}
	}
}

func TestIHTMLTurnUsesLatestUserMessageAndBoundsBrowserContext(t *testing.T) {
	text, err := lastIHTMLUserMessage([]ihtml.ChatMessage{
		{Role: "user", Content: "old"}, {Role: "assistant", Content: "answer"}, {Role: "user", Content: "  latest  "},
	})
	if err != nil || text != "latest" {
		t.Fatalf("latest message = %q, %v", text, err)
	}
	system := ihtmlTurnSystem("Oncoin", []ihtml.APISpec{{Name: "overview", Method: "GET", Path: "/api/overview"}})
	if !strings.Contains(system, `"Oncoin" 控制中心`) || !strings.Contains(system, "同一个公司运营 Agent") || !strings.Contains(system, "ui_list_state") ||
		!strings.Contains(system, `"path":"/api/overview"`) || !strings.Contains(system, "ihtml.http(path, options)") ||
		!strings.Contains(system, "ui_publish_page") || !strings.Contains(system, "workspace_url") ||
		!strings.Contains(system, "ihtml-view") || !strings.Contains(system, "ihtml.createView") ||
		!strings.Contains(system, "ui-page") || !strings.Contains(system, "design_review.verdict=revise") {
		t.Fatalf("unexpected host system prompt length/content: %d", len([]rune(system)))
	}
	if strings.Contains(crossChannelIHTMLSystem(), "ihtml-view") {
		t.Error("non-web clients cannot render interactive chat reports")
	}
	browser := ihtmlBrowserContext(ihtml.ChatClientContext{Page: ihtml.ChatClientPage{VisibleText: strings.Repeat("x", 5000)}})
	if len([]rune(browser)) > 2500 || !strings.Contains(browser, `"visible_text"`) {
		t.Fatalf("unexpected browser context length/content: %d", len([]rune(browser)))
	}
}

func TestIHTMLHTTPContractStaysAlignedAcrossAgentSurfaces(t *testing.T) {
	const callable = "ihtml.http(path, options)"
	if system := crossChannelIHTMLSystem(); !strings.Contains(system, callable) {
		t.Fatalf("cross-channel contract does not document callable HTTP: %q", system)
	}
	for _, item := range ihtmlAgentTools(nil, ihtmlAgentToolOptions{}) {
		if item.Name != "ui_list_host_apis" {
			continue
		}
		if !strings.Contains(item.Description, callable) {
			t.Fatalf("host API tool does not document callable HTTP: %q", item.Description)
		}
		return
	}
	t.Fatal("ui_list_host_apis tool is missing")
}

func TestCrossChannelIHTMLPublishesVerifiablePageLinks(t *testing.T) {
	system := crossChannelIHTMLSystem()
	for _, expected := range []string{"ui_put_data", "ui_publish_page", "ui_inspect_page", "workspace_url", "ihtml.kv.get(key)", "ui-table-wrap", "design_review.verdict=revise"} {
		if !strings.Contains(system, expected) {
			t.Fatalf("cross-channel ihtml contract is missing %q: %s", expected, system)
		}
	}
	if strings.Contains(system, "https://nbco.example/?view=workspace") {
		t.Fatalf("cross-channel contract retained a generic workspace link: %s", system)
	}
}

func TestIHTMLUsersAPIDocumentsItsResponseContract(t *testing.T) {
	for _, spec := range nbcoIHTMLAPIs() {
		if spec.Name != "nbco_users" {
			continue
		}
		for _, expected := range []string{"user_id", "is_worker", "info", "{users:["} {
			if !strings.Contains(spec.Description, expected) {
				t.Fatalf("users API description is missing %q: %s", expected, spec.Description)
			}
		}
		return
	}
	t.Fatal("nbco_users API is missing")
}
