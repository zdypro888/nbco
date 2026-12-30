// Package toolbox runs one disposable, offline job per OCI container.
// Only a browser job may ask the caller to resolve individual HTTP requests.
package toolbox

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	MaxFiles    = 8
	MaxBytes    = 8 << 20
	MaxRequests = 80
	maxFrame    = 12 << 20 // base64 payload, bounded output and JSON envelope
)

type Request struct {
	Mode     string   `json:"mode"`
	Language string   `json:"language,omitempty"`
	Code     string   `json:"code,omitempty"`
	ArgsJSON string   `json:"args_json,omitempty"`
	Packages []string `json:"packages,omitempty"`
	Inputs   []File   `json:"inputs,omitempty"`
	Browser  *Browser `json:"browser,omitempty"`
}

type File struct {
	ID   int64  `json:"id,omitempty"`
	Name string `json:"name"`
	Data []byte `json:"data"`
}

type Browser struct {
	URL           string   `json:"url"`
	WaitFor       string   `json:"wait_for,omitempty"`
	Actions       []Action `json:"actions,omitempty"`
	Screenshot    bool     `json:"screenshot,omitempty"`
	Offset        int      `json:"offset,omitempty"`
	ControlOffset int      `json:"control_offset,omitempty"`
}

type Action struct {
	Op       string `json:"op"`
	Selector string `json:"selector"`
	Value    string `json:"value,omitempty"`
}

type Result struct {
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout,omitempty"`
	Stderr    string `json:"stderr,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Page      *Page  `json:"page,omitempty"`
	Files     []File `json:"files,omitempty"`
}

type Page struct {
	Title             string    `json:"title"`
	URL               string    `json:"url"`
	Status            int       `json:"status"`
	Text              string    `json:"text"`
	Offset            int       `json:"offset,omitempty"`
	NextOffset        int       `json:"next_offset,omitempty"`
	Controls          []Control `json:"controls,omitempty"`
	ControlOffset     int       `json:"control_offset,omitempty"`
	NextControlOffset int       `json:"next_control_offset,omitempty"`
	Blocked           int       `json:"blocked,omitempty"`
}

type Control struct {
	Tag        string   `json:"tag"`
	Label      string   `json:"label"`
	Selector   string   `json:"selector"`
	Href       string   `json:"href,omitempty"`
	Name       string   `json:"name,omitempty"`
	Type       string   `json:"type,omitempty"`
	FormAction string   `json:"form_action,omitempty"`
	FormMethod string   `json:"form_method,omitempty"`
	Options    []Option `json:"options,omitempty"`
}

type Option struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type HTTPRequest struct {
	ID          int    `json:"id"`
	URL         string `json:"url"`
	Method      string `json:"method"`
	ContentType string `json:"content_type,omitempty"`
	Body        []byte `json:"body,omitempty"`
}

type HTTPResponse struct {
	ID      int               `json:"id"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    []byte            `json:"body,omitempty"`
}

type Fetch func(context.Context, HTTPRequest) HTTPResponse // status 0 denies the request

type Runtime struct {
	program string
	image   string
	slots   chan struct{}
}

var localImageID = regexp.MustCompile(`^(sha256:)?[0-9a-f]{64}$`)

// New resolves the operator's local image once. A later re-tag cannot switch
// a live server to a different image. There is no automatic pull or host fallback.
func New(ctx context.Context, engine, image string) (*Runtime, error) {
	if (engine != "docker" && engine != "podman") || image == "" || strings.HasPrefix(image, "-") || strings.ContainsAny(image, " \r\n\t") {
		return nil, errors.New("invalid toolbox runtime or local image")
	}
	program, err := exec.LookPath(engine)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, program, "image", "inspect", "--format", "{{.Id}}", image).Output()
	id := strings.TrimSpace(string(out))
	if err != nil || !localImageID.MatchString(id) {
		return nil, errors.New("toolbox image unavailable locally")
	}
	r := &Runtime{program, id, make(chan struct{}, 2)}
	result, err := r.Run(ctx, Request{Mode: "probe"}, nil)
	if err != nil || result.ExitCode != 0 || result.Stdout != "nbco-toolbox/1" {
		return nil, errors.New("toolbox isolation or protocol check failed")
	}
	return r, nil
}

func (r *Runtime) arguments(name string) []string {
	args := []string{"run", "--name", name, "--rm", "--pull=never", "--interactive",
		"--network=none", "--log-driver=none", "--cap-drop=ALL", "--security-opt=no-new-privileges",
		"--read-only", "--user=10001:10001", "--pids-limit=128", "--cpus=1",
		"--memory=768m", "--memory-swap=768m", "--shm-size=128m", "--ulimit=nofile=1024:1024",
		"--tmpfs=/tmp:rw,nodev,nosuid,size=64m,mode=1777"}
	const work = "--tmpfs=/work:rw,nodev,nosuid,exec,size=128m,mode=700"
	// Proxy settings can contain credentials even inside an offline job.
	if filepath.Base(r.program) == "podman" {
		// Podman 4.9 uses U for the container user's ownership of this
		// private tmpfs and rejects Docker's explicit uid/gid options.
		args = append(args, work+",U", "--http-proxy=false", "--no-hosts", "--read-only-tmpfs=false", "--timeout=55")
	} else {
		args = append(args, work+",uid=10001,gid=10001")
		for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "FTP_PROXY", "NO_PROXY", "ALL_PROXY"} {
			args = append(args, "--env="+key+"=", "--env="+strings.ToLower(key)+"=")
		}
	}
	return append(args, r.image)
}

var ErrBusy = errors.New("隔离环境忙，请稍后再试")
var ErrRuntime = errors.New("隔离环境异常、超限或未完整返回结果")

func (r *Runtime) Run(ctx context.Context, in Request, fetch Fetch) (Result, error) {
	switch in.Mode {
	case "probe", "code":
		if fetch != nil || in.Browser != nil {
			return Result{}, ErrRuntime
		}
	case "browser":
		if fetch == nil || in.Browser == nil || in.Code != "" || len(in.Inputs) != 0 {
			return Result{}, ErrRuntime
		}
	default:
		return Result{}, ErrRuntime
	}
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	default:
		return Result{}, ErrBusy
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	name := "nbco-job-" + hex.EncodeToString(nonce[:])
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.program, r.arguments(name)...)
	cmd.WaitDelay = 2 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, ErrRuntime
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, ErrRuntime
	}
	defer stdout.Close()
	if err := cmd.Start(); err != nil {
		return Result{}, ErrRuntime
	}
	result, err := exchange(ctx, in, fetch, stdin, stdout)
	if err != nil {
		_ = cmd.Process.Kill()
	}
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if err != nil || waitErr != nil {
		// Killing the client alone need not kill a container left in a daemon.
		cleanup, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		rm := []string{"rm", "-f"}
		if filepath.Base(r.program) == "podman" {
			// The default ten-second grace period outlives our cleanup
			// context. The task has been cancelled, no output is wanted.
			rm = append(rm, "--time=0")
		}
		_ = exec.CommandContext(cleanup, r.program, append(rm, name)...).Run()
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, ErrRuntime
	}
	return result, nil
}

func exchange(ctx context.Context, in Request, fetch Fetch, w io.Writer, stdout io.Reader) (Result, error) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(in); err != nil {
		return Result{}, err
	}
	scan := bufio.NewScanner(stdout)
	scan.Buffer(make([]byte, 4096), maxFrame)
	ctx, cancel := context.WithCancel(ctx)
	var pending sync.WaitGroup
	var writes sync.Mutex
	defer func() { cancel(); pending.Wait() }()
	slots := make(chan struct{}, 5)
	// Only bounded browser frames can enter the broker. The caller chooses
	// the protocol before starting a job, never from the container output.
	seen := map[int]bool{}
	var result *Result
	for scan.Scan() {
		var msg struct {
			Type    string       `json:"type"`
			Request *HTTPRequest `json:"request"`
			Result  *Result      `json:"result"`
		}
		if result != nil || json.Unmarshal(scan.Bytes(), &msg) != nil {
			return Result{}, ErrRuntime
		}
		if msg.Type == "result" && msg.Result != nil && msg.Request == nil {
			result = msg.Result
			continue
		}
		if in.Mode != "browser" || fetch == nil || msg.Type != "http" || msg.Request == nil || msg.Result != nil || len(scan.Bytes()) > 32768 || len(seen) >= MaxRequests {
			return Result{}, ErrRuntime
		}
		req := *msg.Request
		if req.ID < 1 || seen[req.ID] {
			return Result{}, ErrRuntime
		}
		seen[req.ID] = true
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
		pending.Go(func() {
			defer func() { <-slots }()
			resp := fetch(ctx, req)
			resp.ID = req.ID
			writes.Lock()
			defer writes.Unlock()
			if ctx.Err() == nil {
				_ = enc.Encode(resp)
			}
		})
	}
	if scan.Err() != nil || result == nil || len(result.Files) > MaxFiles {
		return Result{}, ErrRuntime
	}
	total := 0
	for _, file := range result.Files {
		total += len(file.Data)
		if total > MaxBytes {
			return Result{}, ErrRuntime
		}
	}
	return *result, nil
}

func (r *Runtime) String() string { return fmt.Sprintf("toolbox(%s)", r.image) }
