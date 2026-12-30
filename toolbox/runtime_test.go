package toolbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestProtocol(t *testing.T) {
	for _, tc := range []struct {
		mode, raw string
		ok        bool
	}{
		{"code", `{"type":"result","result":{"exit_code":0}}`, true},
		{"code", `{"type":"http","request":{"id":1,"url":"https://example.org"}}`, false},
		{"browser", `{"type":"result","result":{}}` + "\n" + `{"type":"result","result":{}}`, false},
		{"browser", `{"type":"http","request":{"id":1}}` + "\n" + `{"type":"http","request":{"id":1}}`, false},
		{"browser", `{"type":"result","result":{"files":[{},{},{},{},{},{},{},{},{}]}}`, false},
		{"code", `{"type":"result"}`, false}, {"code", "", false}, {"browser", "malformed", false},
	} {
		_, err := exchange(t.Context(), Request{Mode: tc.mode}, func(ctx context.Context, req HTTPRequest) HTTPResponse {
			if tc.mode == "code" {
				t.Error("network opened in code mode")
			}
			return HTTPResponse{}
		}, new(bytes.Buffer), strings.NewReader(tc.raw))
		if (err == nil) != tc.ok {
			t.Error(tc, err)
		}
	}
	if _, err := New(t.Context(), "sh", "-c"); err == nil {
		t.Fatal("untrusted runtime")
	}
}

func liveRuntime(t *testing.T) *Runtime {
	t.Helper()
	engine := os.Getenv("NBCO_TEST_TOOLBOX")
	if engine == "" {
		t.Skip("set NBCO_TEST_TOOLBOX=docker or podman and load the image")
	}
	image := os.Getenv("NBCO_TEST_TOOLBOX_IMAGE")
	if image == "" {
		image = "localhost/nbco-toolbox:1"
	}
	r, err := New(t.Context(), engine, image)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLiveCode(t *testing.T) {
	r := liveRuntime(t)
	for _, tc := range []struct {
		lang, code, want string
		bad              bool
	}{
		{"python", `import os, json, socket
from openpyxl import Workbook
from PIL import Image
from docx import Document
from bs4 import BeautifulSoup
import xlsxwriter, pypdf
assert os.getuid()==10001 and not os.access('/opt/toolbox',os.W_OK)
assert not os.path.exists('/var/run/docker.sock') and not os.path.exists('/run/podman/podman.sock')
assert set(os.listdir('/sys/class/net')) <= {'lo'}
assert 'NBCO_HOST_TEST_VALUE' not in os.environ
with open(json.load(open("files.json"))[0]["path"]) as f: print(f.read().upper())
w=Workbook()
w.active['A1']='hello'
w.save("output/test.xlsx")
`, "HELLO", false},
		{"javascript", `console.log(JSON.stringify({type:'http',request:{id:1}})); console.log(6*7)`, "42", false},
		{"shell", `printf '中文'; printf text > output/test.txt`, "中文", false},
		{"shell", `ln -s /etc/os-release output/test`, "", true},
		{"python", `print('A'*50000); raise ValueError('error')`, "", true},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			t.Setenv("NBCO_HOST_TEST_VALUE", "private")
			in := Request{Mode: "code", Language: tc.lang, Code: tc.code, Inputs: []File{{ID: 7, Name: "../../example.txt", Data: []byte("hello")}}}
			if tc.lang == "python" && !tc.bad {
				in.Packages = []string{"openpyxl", "python-docx", "pillow", "beautifulsoup4", "xlsxwriter", "pypdf"}
			}
			out, err := r.Run(t.Context(), in, nil)
			if err != nil || (out.ExitCode != 0) != tc.bad || !strings.Contains(out.Stdout, tc.want) {
				t.Fatalf("error=%v exit=%d stderr=%.500s stdout=%.150s", err, out.ExitCode, out.Stderr, out.Stdout)
			}
			if tc.lang == "python" && ((!tc.bad && (len(out.Files) != 1 || !bytes.HasPrefix(out.Files[0].Data, []byte("PK")))) || (tc.bad && !out.Truncated)) {
				t.Error("unexpected artifact or output limit")
			}
		})
	}
}

func TestLiveBrowser(t *testing.T) {
	r := liveRuntime(t)
	fixture := func(_ context.Context, req HTTPRequest) HTTPResponse {
		h := map[string]string{"Content-Type": "text/html; charset=utf-8"}
		switch req.URL {
		case "https://example.org/controls":
			return HTTPResponse{Status: 200, Headers: h, Body: []byte(strings.Repeat(`<a href="/">导航</a>`, 18) +
				`<form method="post" action="/create"><label>类别<select name="kind"><option value="a">选项</option></select></label><input type="password"><input type="file"></form>`)}
		case "https://example.org/redirect":
			return HTTPResponse{Status: 302, Headers: map[string]string{"location": "/"}}
		case "https://example.org/":
			return HTTPResponse{Status: 200, Headers: h, Body: []byte(`<title>Demo</title><form method="post" action="/save"><input id="name" name="q"><button>submit</button></form><a id="file" href="/report" download="report.csv">下载</a><div id="msg"></div><script>fetch("/data").then(r=>r.text()).then(t=>document.querySelector("#msg").textContent=t)</script>`)}
		case "https://example.org/data":
			return HTTPResponse{Status: 200, Headers: h, Body: []byte("动态页面")}
		case "https://example.org/report":
			h["Content-Disposition"] = "attachment; filename=report.csv"
			h["Content-Type"] = "text/csv"
			return HTTPResponse{Status: 200, Headers: h, Body: []byte("a,b\n")}
		case "https://example.org/save":
			if req.Method != "POST" || string(req.Body) != "q=hello" {
				t.Errorf("invalid form payload: %+v", req)
			}
			return HTTPResponse{Status: 200, Headers: h, Body: []byte("<title>Saved</title>done")}
		}
		return HTTPResponse{}
	}
	for _, tc := range []struct {
		name  string
		plan  Browser
		want  string
		files int
	}{
		{"controls", Browser{URL: "https://example.org/controls"}, "类别", 0},
		{"next", Browser{URL: "https://example.org/controls", ControlOffset: 18}, "类别", 0},
		{"load", Browser{WaitFor: "#msg:not(:empty)", Screenshot: true}, "动态页面", 1},
		{"redirect", Browser{URL: "https://example.org/redirect", WaitFor: "#msg:not(:empty)"}, "动态页面", 0},
		{"submit", Browser{Actions: []Action{{"fill", "#name", "hello"}, {"click", "button", ""}}}, "done", 0},
		{"download", Browser{Actions: []Action{{"download", "#file", ""}}}, "下载", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.plan.URL == "" {
				tc.plan.URL = "https://example.org/"
			}
			res, err := r.Run(t.Context(), Request{Mode: "browser", Browser: &tc.plan}, fixture)
			if err != nil || res.ExitCode != 0 || res.Page == nil || res.Page.Status != http.StatusOK || !strings.Contains(res.Page.Text, tc.want) || len(res.Files) != tc.files {
				res.Files = nil
				b, _ := json.Marshal(res)
				t.Fatal(string(b), err)
			}
			if tc.name == "download" && string(res.Files[0].Data) != "a,b\n" {
				t.Fatal("incorrect download")
			}
			if tc.name == "controls" && (res.Page.NextControlOffset != 18 || len(res.Page.Controls) != 18) {
				t.Fatal("missing control pagination", res.Page)
			}
			if tc.name == "next" {
				controls := res.Page.Controls
				if len(controls) != 1 || controls[0].Name != "kind" || controls[0].FormAction != "https://example.org/create" ||
					controls[0].FormMethod != "POST" || len(controls[0].Options) != 1 || controls[0].Options[0] != (Option{Label: "选项", Value: "a"}) {
					t.Fatal("missing or unsafe form details", controls)
				}
			}
		})
	}
}

func TestLiveCancellation(t *testing.T) {
	r := liveRuntime(t)
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 1200*time.Millisecond)
	defer cancel()
	_, err := r.Run(ctx, Request{Mode: "code", Language: "shell", Code: "sleep 15"}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 8*time.Second {
		t.Fatalf("cleanup outlasted its budget: %v", elapsed)
	}
}
