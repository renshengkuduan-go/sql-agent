package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sql-agent/internal/llm"
	"sql-agent/internal/telemetry"
	"strings"
	"time"
)

type Client struct {
	URL, Name, Key string
	HTTP           *http.Client
}

type APIError struct {
	Status int
	Code   string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("model returned HTTP %d (%s)", e.Status, e.Code)
	}
	return fmt.Sprintf("model returned HTTP %d", e.Status)
}

func New(baseURL, name, key string, timeout time.Duration) *Client {
	return &Client{URL: strings.TrimRight(baseURL, "/") + "/chat/completions", Name: name, Key: key, HTTP: &http.Client{Timeout: timeout}}
}

func (c *Client) Complete(ctx context.Context, system, input string) (string, error) {
	response, err := c.Chat(ctx, llm.Request{Messages: []llm.Message{{Role: "system", Content: system}, {Role: "user", Content: input}}, MaxTokens: 2048})
	if err != nil {
		return "", err
	}
	if len(response.Message.ToolCalls) != 0 || strings.TrimSpace(response.Message.Content) == "" {
		return "", errors.New("model returned no text completion")
	}
	return response.Message.Content, nil
}

func (c *Client) Chat(ctx context.Context, input llm.Request) (out llm.Response, finalErr error) {
	ctx, span := telemetry.Start(ctx, "model."+c.Name, "llm", map[string]any{"model": c.Name, "message_count": len(input.Messages), "tool_count": len(input.Tools), "max_output_tokens": input.MaxTokens})
	provider := "openai-compatible"
	if strings.Contains(c.URL, "deepseek.com") {
		provider = "deepseek"
	} else if strings.Contains(c.URL, "dashscope") {
		provider = "qwen"
	}
	span.Model(provider, c.Name)
	defer func() {
		span.Usage(out.InputTokens, out.OutputTokens, out.TotalTokens)
		tools := []string{}
		for _, call := range out.Message.ToolCalls {
			tools = append(tools, call.Function.Name)
		}
		span.End(map[string]any{"input_tokens": out.InputTokens, "output_tokens": out.OutputTokens, "total_tokens": out.TotalTokens, "tool_names": tools}, finalErr)
	}()
	payload := map[string]any{"model": c.Name, "stream": false, "messages": input.Messages, "max_tokens": input.MaxTokens}
	if len(input.Tools) > 0 {
		payload["tools"] = input.Tools
		payload["tool_choice"] = "required"
		payload["parallel_tool_calls"] = false
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return llm.Response{}, errors.New("invalid model request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return llm.Response{}, errors.New("invalid model request")
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	response, err := c.HTTP.Do(req)
	if err != nil {
		return llm.Response{}, errors.New("model transport failed")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var upstream struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&upstream)
		code := ""
		switch upstream.Error.Code {
		case "Arrearage", "InvalidApiKey", "InvalidParameter", "insufficient_quota", "invalid_api_key", "model_not_found", "rate_limit_exceeded":
			code = upstream.Error.Code
		}
		return llm.Response{}, &APIError{Status: response.StatusCode, Code: code}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return llm.Response{}, errors.New("model response is unavailable or too large")
	}
	var result struct {
		Choices []struct {
			Message      llm.Message `json:"message"`
			FinishReason string      `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			TotalTokens  int `json:"total_tokens"`
			InputTokens  int `json:"prompt_tokens"`
			OutputTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &result) != nil || len(result.Choices) != 1 {
		return llm.Response{}, llm.ErrIncompleteCompletion
	}
	out = llm.Response{TotalTokens: result.Usage.TotalTokens, InputTokens: result.Usage.InputTokens, OutputTokens: result.Usage.OutputTokens}
	if result.Choices[0].FinishReason == "length" || result.Choices[0].FinishReason == "content_filter" {
		return out, llm.ErrIncompleteCompletion
	}
	message := result.Choices[0].Message
	if len(message.ToolCalls) == 0 && strings.TrimSpace(message.Content) == "" {
		return llm.Response{}, errors.New("model returned no completion")
	}
	message.Role = "assistant"
	out.Message = message
	return out, nil
}
