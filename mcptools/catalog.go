package mcptools

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/config"
)

// Catalog never waits for a network operation on the conversation path.
// Each service publishes a complete list or no tools. Sessions are owned by
// the refresh loop, and transport failures never replay an application call.
type Catalog struct {
	sources []*source
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

type source struct {
	server  config.MCPServer
	changed chan struct{}
	current atomic.Pointer[snapshot]
}

type snapshot struct {
	session  *mcp.ClientSession
	tools    []ai.Tool
	bindings map[string]string
	scope    string
}

func Watch(parent context.Context, servers []config.MCPServer) *Catalog {
	ctx, cancel := context.WithCancel(parent)
	c := &Catalog{cancel: cancel}
	for _, srv := range servers {
		if srv.Tools != nil && len(srv.Tools) == 0 {
			continue
		}
		s := &source{server: srv, changed: make(chan struct{}, 1)}
		c.sources = append(c.sources, s)
		c.wg.Go(func() { s.watch(ctx, 2*time.Minute, 15*time.Second) })
	}
	return c
}

func (c *Catalog) Tools() []ai.Tool {
	var out []ai.Tool
	for _, s := range c.sources {
		if set := s.current.Load(); set != nil {
			out = append(out, set.tools...)
		}
	}
	return out
}

// Accounts also includes temporarily offline services so an employee can
// withdraw permission without waiting for a successful network connection.
func (c *Catalog) Accounts() []ai.ToolConnection {
	out := make([]ai.ToolConnection, 0, len(c.sources))
	for _, s := range c.sources {
		out = append(out, s.account())
	}
	return out
}

func (s *source) account() ai.ToolConnection {
	srv := s.server
	required := strings.TrimSpace(srv.RequiredAction)
	if required == "" {
		required = "superadmin"
	}
	return ai.ToolConnection{Service: srv.Name, Label: srv.AccountLabel, Access: srv.AccessDescription, UserID: srv.UserID, RequiredAction: required}
}

func (c *Catalog) Close() { c.cancel(); c.wg.Wait() }

func (s *source) notify() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

func (s *source) watch(ctx context.Context, interval, retry time.Duration) {
	defer s.disconnect()
	timer := time.NewTimer(0)
	defer timer.Stop()
	failed := false
	refreshPending := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			refreshPending = false
		case <-s.changed:
			// A burst must neither cause a request per event nor postpone
			// refresh indefinitely. Keep the first scheduled refresh.
			if !refreshPending && !failed {
				timer.Reset(150 * time.Millisecond)
				refreshPending = true
			}
			continue
		}
		prev := s.current.Load()
		loadCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := s.refresh(loadCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.disconnect()
			if !failed {
				// Do not log upstream errors, which can contain addresses or credentials.
				slog.Warn("外接 MCP 工具目录暂不可用，将重试", "server", s.server.Name, "err", err)
			}
			failed = true
			timer.Reset(retry)
			continue
		}
		if prev == nil || len(prev.tools) != len(s.current.Load().tools) {
			slog.Info("外接 MCP 工具目录已更新", "server", s.server.Name, "tools", len(s.current.Load().tools))
		}
		failed = false
		timer.Reset(interval)
	}
}

func (s *source) disconnect() {
	if set := s.current.Swap(nil); set != nil {
		_ = set.session.Close()
	}
}

func (s *source) refresh(ctx context.Context) error {
	prev := s.current.Load()
	var session *mcp.ClientSession
	if prev != nil {
		session = prev.session
	} else {
		srv := s.server
		transport := &mcp.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{
			Transport:     &headerTransport{headers: srv.Headers},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
		options := &mcp.ClientOptions{}
		if s.changed != nil {
			options.ToolListChangedHandler = func(context.Context, *mcp.ToolListChangedRequest) { s.notify() }
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "nbco", Version: "1"}, options)
		var err error
		session, err = client.Connect(ctx, transport, nil)
		if err != nil {
			return errConnect
		}
	}
	next, err := s.list(ctx, session)
	if err != nil {
		if prev == nil {
			_ = session.Close()
		}
		return err
	}
	s.current.Store(next)
	return nil
}
