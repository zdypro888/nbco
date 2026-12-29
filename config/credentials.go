package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const credentialPrefix = "credential:"

var pointerEscapes = strings.NewReplacer("~1", "", "~0", "")

func readCredentials() ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(home, ".config", "credentials"))
}

// Resolve explicit references only in credential fields. This never scans
// arbitrary prompt text, URLs or paths, and never rewrites the source JSON.
// One load sees one snapshot, even if several services share a credential.
func (c *Config) resolveCredentials(read func() ([]byte, error)) error {
	var root map[string]any
	resolve := func(field string, value *string, header bool) error {
		ref := strings.TrimSpace(*value)
		prefix := ""
		if header && strings.HasPrefix(ref, "Bearer "+credentialPrefix) {
			ref = strings.TrimPrefix(ref, "Bearer ")
			prefix = "Bearer "
		}
		path, ok := strings.CutPrefix(ref, credentialPrefix)
		if !ok {
			return nil
		}
		if !strings.HasPrefix(path, "/") || path == "/" {
			return fmt.Errorf("%s 的凭据引用应为 credential:/路径", field)
		}
		if root == nil {
			data, err := read()
			if err != nil {
				return fmt.Errorf("%s 无法读取 ~/.config/credentials: %w", field, err)
			}
			if err = json.Unmarshal(data, &root); err != nil || root == nil {
				return errors.New("~/.config/credentials 应为 JSON 对象")
			}
		}
		secret, ok := credentialAt(root, path)
		if !ok {
			return fmt.Errorf("%s 在 ~/.config/credentials 中未找到有效的单行字符串", field)
		}
		*value = prefix + secret
		return nil
	}
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"ai.api_key", &c.AI.APIKey},
		{"ai.embed_api_key", &c.AI.EmbedAPIKey},
		{"ai.stt_api_key", &c.AI.STTAPIKey},
		{"telegram_token", &c.TelegramToken},
		{"postgres_dsn", &c.PostgresDSN},
		{"qdrant.api_key", &c.Qdrant.APIKey},
	} {
		if err := resolve(field.name, field.value, false); err != nil {
			return err
		}
	}
	for i, server := range c.MCPServers {
		for key, value := range server.Headers {
			if err := resolve(fmt.Sprintf("mcp_servers[%d].headers.%s", i, key), &value, true); err != nil {
				return err
			}
			server.Headers[key] = value
		}
	}
	return nil
}

// Follow JSON Pointer tokens through an object or array. Do not evaluate a
// value that happens to look like another reference.
func credentialAt(root map[string]any, path string) (string, bool) {
	var node any = root
	for _, raw := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if strings.Contains(pointerEscapes.Replace(raw), "~") {
			return "", false
		}
		key := strings.ReplaceAll(strings.ReplaceAll(raw, "~1", "/"), "~0", "~")
		switch v := node.(type) {
		case map[string]any:
			node = v[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(v) || strconv.Itoa(i) != key {
				return "", false
			}
			node = v[i]
		default:
			return "", false
		}
	}
	secret, ok := node.(string)
	return secret, ok && strings.TrimSpace(secret) != "" && !strings.ContainsAny(secret, "\r\n\x00")
}
