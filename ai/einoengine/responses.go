package einoengine

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/buger/jsonparser"
	"github.com/zdypro888/nbco/config"
)

func responsesClient(cfg config.AIConfig) *http.Client {
	if cfg.Provider != config.ProviderOpenAI || cfg.OpenAIAPI != "responses" {
		return nil // Keep the shared runtime's own client for other protocols.
	}
	timeout := time.Duration(cfg.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	return &http.Client{
		Transport:     responsesTransport{http.DefaultTransport},
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// The shared runtime chooses the model and may explicitly disable reasoning
// for a selector or a summary. Normalize the final request once, before it is
// sent. A retry after a provider rejection could duplicate a model call.
type responsesTransport struct{ next http.RoundTripper }

func (t responsesTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/responses") || req.Body == nil {
		return t.next.RoundTrip(req)
	}
	body, err := io.ReadAll(req.Body)
	req.Body.Close()
	if err != nil {
		return nil, err
	}
	effort, _ := jsonparser.GetString(body, "reasoning", "effort")
	if effort != "" {
		model, _ := jsonparser.GetString(body, "model")
		if want := config.OpenAIReasoningEffort(model, effort); want != effort {
			// Preserve the original input items, encrypted reasoning and tool schemas.
			value, _ := json.Marshal(want)
			body, err = jsonparser.Set(body, value, "reasoning", "effort")
			if err != nil {
				return nil, err
			}
		}
	}
	out := req.Clone(req.Context())
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	out.Body, _ = out.GetBody()
	out.ContentLength = int64(len(body))
	return t.next.RoundTrip(out)
}
