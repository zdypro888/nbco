package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/zdypro888/nbco/workerproto"
)

func (r *Run) hasResearchTool(name string) bool {
	if !workerproto.IsResearchTool(name) {
		return false
	}
	for _, item := range r.Research {
		if item.Name == name {
			return true
		}
	}
	return false
}

// Fixed hub path. The model only supplies the arguments of an advertised
// read-only tool. A failed read is never retried as a workspace command.
func (c *Client) research(ctx context.Context, run *Run, call toolCallFunc) string {
	const failed = "本次公开查询没有取得有效结果，请核对来源或选择其他可用方法。"
	if !run.hasResearchTool(call.Name) || len(call.Arguments) > 32768 {
		return failed
	}
	body, err := json.Marshal(workerproto.ResearchRequest{RunID: run.ID, ClaimID: run.ClaimID, Name: call.Name, Args: json.RawMessage(call.Arguments)})
	if err != nil {
		return failed
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/worker/research", bytes.NewReader(body))
	if err != nil {
		return failed
	}
	c.auth(req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.files.Do(req)
	if err != nil {
		return failed
	}
	defer resp.Body.Close()
	var out struct {
		Result string `json:"result"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 128<<10)).Decode(&out) != nil || out.Result == "" {
		return failed
	}
	return out.Result
}
