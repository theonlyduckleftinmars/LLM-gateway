package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
)

const anthropicVersion = "2026-10-21"

type anthropic struct {
	t    config.Target
	base string
	c    *http.Client
}

type anRequest struct {
	Model     string      `json:"model"`
	System    string      `json:"system"`
	MaxTokens int         `json:"max_tokens"`
	Messages  []oaMessage `json:"messages"`
	Thinking  struct {
		Type string `json:"type"`
	} `json:"thinking"`
}

type anResponse struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      *struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// Call never sends temperature: Haiku 5.5 rejects it with a 400.
func (a *anthropic) Call(ctx context.Context, r Request) (Result, error) {
	body := anRequest{
		Model: a.t.Model, System: r.System, MaxTokens: r.MaxTokens,
		Messages: []oaMessage{{"user", r.User}},
	}
	body.Thinking.Type = "disabled"
	raw, err := post(ctx, a.c, a.base+"/v1/messages", map[string]string{
		"x-api-key":         a.t.Key,
		"anthropic-version": anthropicVersion,
	}, body)
	if err != nil {
		return Result{}, err
	}
	var resp anResponse
	if json.Unmarshal(raw, &resp) != nil {
		return Result{}, &Error{BadResponse, 200}
	}
	var text strings.Builder
	for _, b := range resp.Content {
		if b.Type == "text" {
			text.WriteString(b.Text)
		}
	}
	in, out, known := 0, 0, false
	if u := resp.Usage; u != nil {
		in, out, known = checkedUsage(u.InputTokens, u.OutputTokens)
	}
	trunc := resp.StopReason == "max_tokens" || resp.StopReason == "model_context_window_exceeded"
	return finish(text.String(), in, out, known, trunc, resp.StopReason == "refusal")
}
