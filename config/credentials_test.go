package config

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestCredentialReferencesOneSnapshot(t *testing.T) {
	path := writeConfig(t, `{
		"brand_name":"credential:/not-a-secret-field",
		"public_base_url":"https://nbco.example",
		"postgres_dsn":"credential:/database",
		"telegram_token":"credential:/bot",
		"ai":{"model":"model","api_key":"credential:/keys/0","embed_api_key":"credential:/keys/1","stt_api_key":"credential:/keys/2"},
		"qdrant":{"api_key":"credential:/other/key"},
		"mcp_servers":[{"name":"docs","url":"https://example.test/mcp","headers":{
			"Authorization":"Bearer credential:/other/a~1b~0","X-Key":"credential:/keys/0","X-Info":"value"
		}}]
	}`)
	reads := 0
	c, err := load(path, func() ([]byte, error) {
		reads++
		return []byte(`{"database":"postgres:///nbco","bot":"telegram","keys":["model","embedding","stt"],"other":{"key":"semantic","a/b~":"docs"}}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if reads != 1 || c.PostgresDSN != "postgres:///nbco" || c.AI.APIKey != "model" || c.AI.EmbedAPIKey != "embedding" || c.AI.STTAPIKey != "stt" ||
		c.TelegramToken != "telegram" || c.Qdrant.APIKey != "semantic" || c.TelegramWebhookURL != "https://nbco.example/api/telegram/webhook" {
		t.Fatal("credential fields were not resolved before defaults in a single read")
	}
	h := c.MCPServers[0].Headers
	if h["Authorization"] != "Bearer docs" || h["X-Key"] != "model" || h["X-Info"] != "value" || c.BrandName != "credential:/not-a-secret-field" {
		t.Fatal("unexpected header or non-credential field substitution")
	}
}

func TestCredentialErrorsAreActionableAndRedacted(t *testing.T) {
	for _, tc := range []struct{ path, json string }{
		{"bad", `{}`}, {"/", `{}`}, {"/unknown", `{"other":"should-stay-private"}`},
		{"/a", `{"a":{"x":"should-stay-private"}}`}, {"/a", `{"a":""}`},
		{"/a", `{"a":"should-stay-private\nsecond-line"}`}, {"/a", `{"a":"should-stay-private"`},
		{"/a/00", `{"a":["should-stay-private"]}`}, {"/a/~3", `{"a":{"~3":"should-stay-private"}}`},
		{"/a/-1", `{"a":[]}`}, {"/a", `null`},
	} {
		c := Config{AI: AIConfig{APIKey: "credential:" + tc.path}}
		err := c.resolveCredentials(func() ([]byte, error) { return []byte(tc.json), nil })
		if err == nil || strings.Contains(err.Error(), "should-stay-private") || (!strings.Contains(err.Error(), "ai.api_key") && !strings.Contains(err.Error(), "~/.config/credentials")) {
			t.Fatalf("%s: unexpected error: %v", tc.path, err)
		}
	}
	c := Config{AI: AIConfig{APIKey: "credential:/model"}}
	err := c.resolveCredentials(func() ([]byte, error) { return nil, errors.New("missing") })
	if err == nil || !strings.Contains(err.Error(), "ai.api_key") {
		t.Fatal(err)
	}
}

func TestLegacyConfigDoesNotReadCredentialFile(t *testing.T) {
	c := Config{AI: AIConfig{APIKey: "legacy"}}
	if err := c.resolveCredentials(func() ([]byte, error) { t.Fatal("read credentials for legacy configuration"); return nil, nil }); err != nil || c.AI.APIKey != "legacy" {
		t.Fatal(err)
	}
}

func TestExampleLoadsWithReferences(t *testing.T) {
	_, err := load("../nbco.json.example", func() ([]byte, error) {
		return []byte(`{"nbco":{"telegram_token":"test-bot","ai":{"api_key":"model","embed_api_key":"vectors"},"qdrant":{"api_key":"semantic"}}}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLocalTemplateNeedsOnlyOneModel(t *testing.T) {
	b, err := os.ReadFile("../nbco.local.json.example")
	if err != nil {
		t.Fatal(err)
	}
	read := func() ([]byte, error) { return []byte(`{"nbco":{"ai":{"api_key":"test-model"}}}`), nil }
	if _, err := load("../nbco.local.json.example", read); err == nil || !strings.Contains(err.Error(), "ai.model") {
		t.Fatalf("must ask for an explicit model before the first request: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	doc["ai"].(map[string]any)["model"] = "provider-model"
	b, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := load(writeConfig(t, string(b)), read)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TelegramToken != "" || cfg.Qdrant.Enabled() || cfg.AI.EmbedModel != "" || cfg.AI.APIKey != "test-model" ||
		cfg.FileStorePath != "/files" || cfg.Listen != "0.0.0.0:8900" || cfg.AI.Model != "provider-model" {
		t.Error("unexpected local defaults")
	}
}
