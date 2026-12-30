package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/toolbox"
)

type runnerFunc func(context.Context, toolbox.Request, toolbox.Fetch) (toolbox.Result, error)

func (f runnerFunc) String() string { return "test-runtime" }

func (f runnerFunc) Run(ctx context.Context, r toolbox.Request, fetch toolbox.Fetch) (toolbox.Result, error) {
	return f(ctx, r, fetch)
}

func allBuiltinTestDeps() Deps {
	return Deps{Toolbox: runnerFunc(func(context.Context, toolbox.Request, toolbox.Fetch) (toolbox.Result, error) {
		panic("unexpected invocation")
	})}
}

func TestToolboxVisibility(t *testing.T) {
	admin := &store.User{ID: 1, IsSuperadmin: true}
	guest := &store.User{ID: 2}
	worker := &store.User{ID: 3, IsWorker: true}
	d := allBuiltinTestDeps()
	check := func(ts []ai.Tool, want ...string) {
		t.Helper()
		for _, name := range []string{"run_code", "browser_action", "browse_web"} {
			found := slices.ContainsFunc(ts, func(v ai.Tool) bool { return v.Name == name })
			if found != slices.Contains(want, name) || !IsBuiltinTool(name) {
				t.Fatalf("visibility for %s=%t, expected %v", name, found, want)
			}
		}
	}
	check(ForUser(Deps{}, admin, nil))
	check(ForUser(d, admin, nil), "run_code", "browser_action", "browse_web")
	check(ForUser(d, guest, nil), "browse_web")
	check(ForUser(d, worker, nil))
	check(StripGroupSensitive(ForUser(d, admin, nil)), "browse_web")
	check(StripApprovalRequired(ForUser(d, admin, nil)), "run_code", "browse_web")
	for _, tool := range toolboxTools(d, admin) {
		if _, err := compileToolSchema(tool.Name, tool.InputSchema); err != nil {
			t.Fatal(err)
		}
		if tool.Effect == ToolEffectUnknown || tool.Domain == CapabilityExtension {
			t.Fatal(tool.Name)
		}
	}
}

func TestToolboxFileAuthorityAndReplay(t *testing.T) {
	ctx := t.Context()
	s := openToolsTestStore(t)
	admin := mkToolsUser(t, s, "admin", true)
	user := mkToolsUser(t, s, "tester", false)
	other := mkToolsUser(t, s, "other", false)
	if err := s.GrantPerm(ctx, store.Grant{Kind: store.KindActive, UserID: user.ID, Action: perm.ActManageWorker, Target: store.TargetAll, GrantedBy: admin.ID}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	d := Deps{Store: s, FileRoot: t.TempDir(), Toolbox: runnerFunc(func(_ context.Context, req toolbox.Request, f toolbox.Fetch) (toolbox.Result, error) {
		calls++
		if req.Mode != "code" || f != nil || len(req.Inputs) != 1 || string(req.Inputs[0].Data) != "source" {
			t.Fatal("bad inputs")
		}
		return toolbox.Result{Stdout: strings.Repeat("&", 23000), Files: []toolbox.File{{Name: "报表.csv", Data: []byte("a,b")}, {Name: "ok.txt", Data: []byte("ok")}}}, nil
	})}
	source, err := saveToolFiles(ctx, d, user, []toolbox.File{{Name: "report.txt", Data: []byte("source")}})
	if err != nil {
		t.Fatal(err)
	}
	private, err := saveToolFiles(ctx, d, other, []toolbox.File{{Name: "private.txt", Data: []byte("private")}})
	if err != nil {
		t.Fatal(err)
	}
	tl := scriptAuditFindTool(t, ForUser(d, user, nil), "run_code")
	call := func(ctx context.Context, id int64) string {
		raw, _ := json.Marshal(codeInput{Language: "python", Code: "print(42)", FileIDs: []int64{id}})
		out, err := tl.Handler(ctx, raw)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := call(ctx, private[0].ID); !ToolResultRejected(out) || !strings.Contains(out, "file_unavailable") || calls != 0 {
		t.Fatal(out)
	}
	run := ai.WithToolInvocationKey(ctx, "sample")
	out := call(run, source[0].ID)
	if replay := call(run, source[0].ID); replay != out || calls != 1 {
		t.Fatalf("calls=%d initial=%.300s replay=%.300s", calls, out, replay)
	}
	var result struct {
		Artifacts []toolFileRef
		Truncated bool
	}
	if json.Unmarshal([]byte(out), &result) != nil || !result.Truncated || len(result.Artifacts) != 2 || utf8.RuneCountInString(out) > toolOutputLimit {
		t.Fatalf("invalid result %.200s", out)
	}
	for _, ref := range result.Artifacts {
		if ok, _ := s.UserCanAccessFile(ctx, other.ID, false, ref.ID); ok {
			t.Fatal("output visible to another user")
		}
		if rows, err := readToolInputs(ctx, d, user, []int64{ref.ID}); err != nil || len(rows) != 1 || rows[0].Name != ref.Name {
			t.Fatal("output not usable as input", err)
		}
	}
	file, _ := s.FileByID(ctx, source[0].ID)
	if err := os.WriteFile(filepath.Join(d.FileRoot, file.StoragePath), []byte("change"), 0600); err != nil {
		t.Fatal(err)
	}
	if out := call(ctx, source[0].ID); !ToolResultRejected(out) || calls != 1 {
		t.Fatal("changed content accepted")
	}
	for _, name := range []string{"../output", "a/b", "a\\b", "a\nb", "a\u202ex", "", ".env", " x", "x:stream"} {
		if validToolFileName(name) {
			t.Errorf("allowed %q", name)
		}
	}
	if _, err := saveToolFiles(ctx, d, user, []toolbox.File{{Name: "a"}, {Name: "a"}}); err == nil {
		t.Fatal("duplicate file names")
	}
	if _, err := s.CreateFiles(ctx, []*store.File{{Source: "toolbox", SHA256: "test", CreatedBy: &user.ID}, nil}); err == nil {
		t.Fatal("accepted partial result")
	}
	if _, err := s.FileByID(ctx, result.Artifacts[1].ID+1); err == nil {
		t.Fatal("partial records were visible")
	}
}

func TestBrowserApprovalBinding(t *testing.T) {
	ctx := t.Context()
	s := openToolsTestStore(t)
	admin := mkToolsUser(t, s, "admin", true)
	calls := 0
	d := Deps{Store: s, Toolbox: runnerFunc(func(ctx context.Context, in toolbox.Request, f toolbox.Fetch) (toolbox.Result, error) {
		calls++
		return toolbox.Result{Page: &toolbox.Page{URL: in.Browser.URL, Status: 200, Title: "approved"}}, nil
	})}
	tl := scriptAuditFindTool(t, ForUser(d, admin, nil), "browser_action")
	call := func(turn int64, selector string) string {
		result, err := tl.Handler(WithApprovalTurn(ctx, 7, turn), fmt.Appendf(nil, `{"url":"https://example.org/","actions":[{"op":"click","selector":%q}]}`, selector))
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if !tl.ApprovalRequired || !strings.Contains(call(3, "button"), "pending_approval") || !strings.Contains(call(3, "button"), "pending_approval") || !strings.Contains(call(4, "a"), "pending_approval") || calls != 0 {
		t.Fatal("executed without matching consent")
	}
	if !strings.Contains(call(4, "button"), "approved") || calls != 1 || !strings.Contains(call(5, "button"), "pending_approval") || calls != 1 {
		t.Fatal("approval was reusable")
	}
}

func sampleBrowserSubmit() browserInput {
	return browserInput{Browser: toolbox.Browser{URL: "https://example.org/", Actions: []toolbox.Action{{Op: "fill", Selector: "#q", Value: "hello"}, {Op: "click", Selector: "button"}}}, Submit: &browserSubmit{URL: "https://example.org/save", ContentType: "application/x-www-form-urlencoded", Body: "q=hello"}}
}

func TestBrowserBroker(t *testing.T) {
	ctx := t.Context()
	for _, op := range []string{"fill", "select", "check", "uncheck"} {
		plan := browserInput{Browser: toolbox.Browser{URL: "http://example.org/", Actions: []toolbox.Action{{Op: op, Selector: "#input"}}}}
		if _, err := plan.validate(true); err == nil {
			t.Fatalf("%s on insecure page", op)
		}
		plan.URL = "https://example.org/"
		if broker, err := plan.validate(true); err != nil || !broker.sameOrigin {
			t.Fatalf("%s must be restricted to the form origin: %v", op, err)
		}
	}
	in := sampleBrowserSubmit()
	b, err := in.validate(true)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	b.transport = searchTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.URL.String() != in.Submit.URL {
			t.Errorf("unexpected broker request %s", r.URL)
		}
		h := http.Header{"Content-Type": {"text/plain"}, "Set-Cookie": {"a=b"}, "X-Private": {"private"}}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	approved := toolbox.HTTPRequest{Method: "POST", URL: in.Submit.URL, Body: []byte(in.Submit.Body), ContentType: in.Submit.ContentType}
	for _, req := range []toolbox.HTTPRequest{
		{URL: "https://other.example.org/save", Method: "GET"},
		{URL: "https://example.org:9000/", Method: "GET"},
		{URL: "https://127.0.0.1/", Method: "GET"},
		{URL: in.Submit.URL, Method: "POST", ContentType: in.Submit.ContentType, Body: []byte("q=changed")},
		{URL: in.Submit.URL, Method: "POST", ContentType: "text/plain", Body: approved.Body},
		{URL: in.Submit.URL + "?other", Method: "POST", ContentType: approved.ContentType, Body: approved.Body},
		{URL: in.Submit.URL, Method: "GET", Body: approved.Body},
		{URL: in.Submit.URL, Method: "DELETE"},
	} {
		if b.fetch(ctx, req).Status != 0 {
			t.Fatal("unauthorized request")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("forwarded a denied request")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			resp := b.fetch(ctx, approved)
			if resp.Status != 0 && (resp.Status != 200 || len(resp.Headers) != 1 || string(resp.Body) != "ok") {
				t.Error(resp)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 || !b.attempted || b.postStatus != 200 {
		t.Fatal(calls.Load())
	}
	ro, _ := (&browserInput{Browser: toolbox.Browser{URL: "https://example.org/"}}).validate(false)
	ro.transport = b.transport
	if ro.fetch(ctx, approved).Status != 0 || calls.Load() != 1 {
		t.Fatal("read-only POST")
	}
	ro.transport = searchTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"http://127.0.0.1/"}}, Body: http.NoBody}, nil
	})
	if ro.fetch(ctx, toolbox.HTTPRequest{URL: in.URL, Method: "GET"}).Status != 0 {
		t.Fatal("private redirect")
	}
	for _, raw := range []string{"http://127.0.0.1/", "https://example.org:9443/", "https://example.org/?token=abcdefabcdef", "https://u:p@example.org", "file:///tmp/file", "data:text/plain,hello"} {
		if _, err := browserURL(raw); err == nil {
			t.Error(raw)
		}
	}
}

func TestBrowserUncertainAndUnexpected(t *testing.T) {
	in := sampleBrowserSubmit()
	transport := searchTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("lost response") })
	for _, attempt := range []bool{false, true} {
		d := Deps{Toolbox: runnerFunc(func(ctx context.Context, inReq toolbox.Request, f toolbox.Fetch) (toolbox.Result, error) {
			if attempt {
				f(ctx, toolbox.HTTPRequest{URL: in.Submit.URL, Method: "POST", Body: []byte(in.Submit.Body), ContentType: in.Submit.ContentType})
				return toolbox.Result{}, errors.New("canceled")
			}
			return toolbox.Result{Page: &toolbox.Page{URL: in.URL, Status: 200}}, nil
		})}
		out, err := browse(t.Context(), d, nil, in, true, transport)
		if err != nil || !ToolResultRejected(out) || attempt != strings.Contains(out, "submission_uncertain") {
			t.Fatal(out, err)
		}
	}
}

func liveToolbox(t *testing.T) *toolbox.Runtime {
	t.Helper()
	engine := os.Getenv("NBCO_TEST_TOOLBOX")
	if engine == "" {
		t.Skip("requires isolated runtime")
	}
	image := os.Getenv("NBCO_TEST_TOOLBOX_IMAGE")
	if image == "" {
		image = "localhost/nbco-toolbox:1"
	}
	r, err := toolbox.New(t.Context(), engine, image)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLivePublicBrowser(t *testing.T) {
	if os.Getenv("NBCO_TEST_PUBLIC_SEARCH") != "1" {
		t.Skip("public network opt-in")
	}
	d := Deps{Toolbox: liveToolbox(t)}
	u := &store.User{ID: 1, Status: store.UserActive}
	for _, name := range []string{"fetch_url", "browse_web"} {
		page := callToolByName(t, ForUser(d, u, nil), name, map[string]any{"url": "https://example.org/"})
		if !strings.Contains(page, "Example Domain") {
			t.Fatal(name, page)
		}
	}
}

func TestLiveToolboxIntegration(t *testing.T) {
	ctx := t.Context()
	r := liveToolbox(t)
	s := openToolsTestStore(t)
	u := mkToolsUser(t, s, "operator", true)
	d := Deps{Store: s, FileRoot: t.TempDir(), Toolbox: r}
	in := sampleBrowserSubmit()
	in.Screenshot = true
	transport := searchTransport(func(req *http.Request) (*http.Response, error) {
		body := `<form action="/save" method="POST"><input id="q" name="q"><button>submit</button></form>`
		if req.Method == "POST" {
			body = "<body>OK</body>"
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	out, err := browse(ctx, d, u, in, true, transport)
	var reply struct{ Artifacts []toolFileRef }
	if err != nil || json.Unmarshal([]byte(out), &reply) != nil || len(reply.Artifacts) != 1 || !strings.Contains(out, "POST 已发送一次") {
		t.Fatal(out, err)
	}
	raw, _ := json.Marshal(codeInput{Language: "python", Code: `import json
from PIL import Image
img=Image.open(json.load(open('files.json'))[0]['path'])
print(img.size)
img.thumbnail((80,80))
img.save('output/mini.png')`, Packages: []string{"pillow"}, FileIDs: []int64{reply.Artifacts[0].ID}})
	tl := scriptAuditFindTool(t, ForUser(d, u, nil), "run_code")
	out, err = tl.Handler(ctx, raw)
	reply.Artifacts = nil
	if err != nil || json.Unmarshal([]byte(out), &reply) != nil || len(reply.Artifacts) != 1 || !strings.Contains(out, "1280, 800") {
		t.Fatal(out, err)
	}
	inputs, err := readToolInputs(ctx, d, u, []int64{reply.Artifacts[0].ID})
	if err != nil || len(inputs) != 1 || !bytes.HasPrefix(inputs[0].Data, []byte("\x89PNG")) {
		t.Fatal("bad output", err)
	}
}
