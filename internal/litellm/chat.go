package litellm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// chatTimeout bounds one question: a check reads a few thousand words
// and answers in a few hundred.
const chatTimeout = 90 * time.Second

// Chat asks model one question with key (a check's own key, never the
// manager's) and returns the answer's text. The caller writes both
// messages; nothing of them is logged here.
func (c *Client) Chat(ctx context.Context, key, model, system, user string, maxTokens int) (string, error) {
	if key == "" || model == "" {
		return "", errors.New("chat: a key and a model are required")
	}
	body := map[string]any{"model": model, "max_tokens": maxTokens,
		"messages": []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}}}
	var out struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	asking := &Client{BaseURL: c.BaseURL, Key: key, HTTP: &http.Client{Timeout: chatTimeout}}
	if err := asking.do(ctx, http.MethodPost, "/v1/chat/completions", "", body, &out, []string{key, c.Key}); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("%w: the answer had no choices", ErrGateway)
	}
	return contentText(out.Choices[0].Message.Content)
}

// contentText reads a message's content: a string, or parts of which
// the text ones are joined.
func contentText(raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", fmt.Errorf("%w: the answer's content is neither text nor parts", ErrGateway)
	}
	var b []byte
	for _, p := range parts {
		if p.Type == "text" || p.Type == "" {
			b = append(b, p.Text...)
		}
	}
	return string(b), nil
}
