package modelcatalog

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestProviderModelsPaginationAndAuth(t *testing.T) {
	for _, tc := range []struct{ provider, suffix, cursor string }{
		{"openai", "/v1", "after"}, {"claude", "", "after_id"}, {"claude", "/v1/", "after_id"},
	} {
		t.Run(tc.provider+tc.suffix, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/proxy/ollama/api/ps" {
					if tc.provider == "claude" {
						t.Error("Claude gateways should only receive native model requests")
					}
					http.NotFound(w, r)
					return
				}
				if r.URL.Path != "/proxy/v1/models" {
					t.Errorf("unexpected path: %s", r.URL.Path)
				}
				if tc.provider == "claude" {
					if r.Header.Get("X-API-Key") != "fixture" || r.Header.Get("Anthropic-Version") == "" || r.Header.Get("Authorization") != "" {
						t.Error("wrong Claude headers")
					}
				} else if r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("X-API-Key") != "" {
					t.Error("wrong OpenAI headers")
				}
				if r.URL.RawQuery == "" {
					fmt.Fprint(w, `{"data":[{"id":"z"},{"id":"bad name"}],"has_more":true,"last_id":"x/&+"}`)
					return
				}
				if r.URL.Query().Get(tc.cursor) != "x/&+" {
					t.Error("incorrect page cursor")
				}
				fmt.Fprint(w, `{"data":[{"id":"a"},{"id":"z"}]}`)
			}))
			defer srv.Close()
			list, err := (Client{Provider: tc.provider, BaseURL: srv.URL + "/proxy" + tc.suffix, APIKey: "fixture"}).Discover(t.Context())
			if err != nil || list.Source != Catalog || !slices.Equal(list.Models, []string{"a", "z"}) {
				t.Fatalf("got %+v %v", list, err)
			}
		})
	}
}

func TestAuthoritativeRuntimeList(t *testing.T) {
	for _, code := range []int{200, 401, 429, 503} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/ollama/api/ps" {
				t.Errorf("unexpected fallback: %s", r.URL.Path)
			}
			if code == 200 {
				fmt.Fprint(w, `{"models":[]}`)
				return
			}
			http.Error(w, "upstream-private-content", code)
		}))
		list, err := (Client{Provider: "openai", BaseURL: srv.URL + "/v1"}).Discover(t.Context())
		srv.Close()
		if code == 200 {
			if err != nil || list.Source != Runtime || list.Models == nil || len(list.Models) > 0 {
				t.Fatal(list, err)
			}
		} else if err == nil || strings.Contains(err.Error(), "private-content") {
			t.Fatalf("invalid error %v", err)
		}
	}
}

func TestInvalidCatalogIsNeverPartiallyReturned(t *testing.T) {
	for _, body := range []string{`{}`, `{"data":[{"id":"incomplete"}],"has_more":true,"last_id":"same"}`, `{"data":[`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ollama/api/ps" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, body)
		}))
		list, err := (Client{BaseURL: srv.URL + "/v1"}).Discover(t.Context())
		srv.Close()
		if err == nil || len(list.Models) > 0 {
			t.Fatal(list, err)
		}
	}
}
