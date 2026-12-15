package provider

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
)

type openAI struct {
	t    config.Target
	base string
	c    *http.Client
}

type oaMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type oaRequest struct {
	Model       string      `json:"model"`
	Messages    []oaMessage `json:"messages"`
	MaxTokens   int         `json:"max_tokens"`
	Temperature *float64    `json:"temperature,omitempty"`
}

type oaResponse struct {
	Choices []struct {
		Message      oaMessage `json:"message"`
		FinishReason string    `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

func (a *openAI) Call(ctx context.Context, r Request) (Result, error) {
	h := map[string]string{}
	if a.t.Key != "" {
		h["Authorization"] = "Bearer " + a.t.Key
	}
	raw, err := post(ctx, a.c, a.base+"/chat/completions", h, oaRequest{
		Model:       a.t.Model,
		Messages:    []oaMessage{{"system", r.System}, {"user", r.User}},
		MaxTokens:   r.MaxTokens,
		Temperature: r.Temperature,
	})
	if err != nil {
		return Result{}, err
	}
	var resp oaResponse
	if json.Unmarshal(raw, &resp) != nil || len(resp.Choices) == 0 {
		return Result{}, &Error{BadResponse, 200}
	}
	in, out, known := 0, 0, false
	if u := resp.Usage; u != nil {
		in, out, known = checkedUsage(u.PromptTokens, u.CompletionTokens)
	}
	ch := resp.Choices[0]
	return finish(ch.Message.Content, in, out, known, ch.FinishReason == "length", false)
}
