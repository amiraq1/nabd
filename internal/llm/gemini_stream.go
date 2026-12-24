package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

type geminiStreamChunk struct {
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	Candidates []struct {
		Index   *int `json:"index"`
		Content struct {
			Parts []struct {
				Text         string `json:"text"`
				Thought      bool   `json:"thought"`
				FunctionCall *struct {
					Name string         `json:"name"`
					Args map[string]any `json:"args"`
				} `json:"functionCall"`
				ThoughtSignature string `json:"thoughtSignature"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason      string `json:"finishReason"`
		GroundingMetadata *struct {
			GroundingChunks []struct {
				Web struct {
					URI   string `json:"uri"`
					Title string `json:"title"`
				} `json:"web"`
			} `json:"groundingChunks"`
		} `json:"groundingMetadata"`
	} `json:"candidates"`
	UsageMetadata json.RawMessage `json:"usageMetadata"`
	Error         json.RawMessage `json:"error"`
}

// geminiStream accumulates one streamGenerateContent reply (alt=sse). Each SSE
// event is a full GenerateContentResponse carrying the next slice of the first
// candidate. Gemini sends no [DONE]; completion is a finishReason, and a short
// fixed grace wait after it allows a late usage chunk to arrive.
type geminiStream struct {
	onDelta   func(Delta)
	secret    string
	text      strings.Builder
	calls     []ToolCall
	sources   []string
	seenURI   map[string]struct{}
	total     int
	finish    string
	sawFinish bool
	usage     json.RawMessage
	sent      bool
}

func newGeminiStream(onDelta func(Delta), secret string) *geminiStream {
	return &geminiStream{onDelta: onDelta, secret: secret, seenURI: make(map[string]struct{})}
}

func (s *geminiStream) finished() bool  { return s.sawFinish }
func (s *geminiStream) delivered() bool { return s.sent }

func (s *geminiStream) event(data []byte) (bool, error) {
	d := bytes.TrimSpace(data)
	if len(d) == 0 {
		return false, nil
	}
	var ch geminiStreamChunk
	if err := json.Unmarshal(d, &ch); err != nil {
		return false, fmt.Errorf("decode gemini stream event: %w", err)
	}
	if len(ch.Error) > 0 && string(ch.Error) != "null" {
		msg := string(ch.Error)
		if s.secret != "" {
			msg = redactSecret(msg, s.secret)
		}
		return false, fmt.Errorf("provider error in stream: %s", clipText(msg, 300))
	}
	if r := ch.PromptFeedback.BlockReason; r != "" {
		return false, fmt.Errorf("gemini prompt blocked: %s", r)
	}
	if len(ch.UsageMetadata) > 0 && string(ch.UsageMetadata) != "null" {
		s.usage = ch.UsageMetadata
	}
	for _, cand := range ch.Candidates {
		if cand.Index != nil && *cand.Index != 0 {
			continue
		}
		for _, part := range cand.Content.Parts {
			if part.Thought {
				continue
			}
			if part.Text != "" {
				s.total += len(part.Text)
				if s.total > maxStreamContent {
					return false, ErrStreamTooLarge
				}
				s.text.WriteString(part.Text)
				s.sent = true
				s.onDelta(Delta{Text: part.Text})
			}
			if fc := part.FunctionCall; fc != nil {
				if strings.TrimSpace(fc.Name) == "" || len(fc.Name) > maxIDNameBytes {
					return false, fmt.Errorf("gemini response contains invalid tool call")
				}
				if len(s.calls) >= maxToolCalls {
					return false, fmt.Errorf("too many tool calls in one response (limit %d)", maxToolCalls)
				}
				args, err := json.Marshal(fc.Args)
				if err != nil {
					args = []byte("{}")
				}
				s.total += len(args)
				if s.total > maxStreamContent {
					return false, ErrStreamTooLarge
				}
				tc := ToolCall{ID: newCallID(len(s.calls)), Type: "function", ThoughtSignature: part.ThoughtSignature}
				tc.Function.Name = fc.Name
				tc.Function.Arguments = string(args)
				s.calls = append(s.calls, tc)
			}
		}
		if gm := cand.GroundingMetadata; gm != nil {
			for _, gc := range gm.GroundingChunks {
				uri := gc.Web.URI
				if uri == "" || !strings.HasPrefix(uri, "https://") {
					continue
				}
				if _, dup := s.seenURI[uri]; dup {
					continue
				}
				s.seenURI[uri] = struct{}{}
				title := gc.Web.Title
				if title == "" {
					title = uri
				}
				s.sources = append(s.sources, fmt.Sprintf("- [%s](%s)", title, uri))
			}
		}
		if fr := cand.FinishReason; fr != "" && fr != "FINISH_REASON_UNSPECIFIED" {
			switch fr {
			case "SAFETY", "RECITATION", "PROHIBITED_CONTENT", "MALFORMED_FUNCTION_CALL":
				return false, fmt.Errorf("gemini response terminated with %s", fr)
			}
			s.finish = fr
			s.sawFinish = true
		}
	}
	return false, nil
}

func (s *geminiStream) result() (*Response, error) {
	if !s.sawFinish {
		return nil, ErrStreamIncomplete
	}
	content := s.text.String()
	if len(s.sources) > 0 {
		if content != "" {
			content += "\n\n"
		}
		content += "Sources:\n" + strings.Join(s.sources, "\n")
	}
	return &Response{
		Message:      Message{Role: "assistant", Content: content, ToolCalls: s.calls},
		FinishReason: s.finish,
		Usage:        parseGeminiUsage(s.usage),
	}, nil
}

// ChatStream streams the reply via streamGenerateContent?alt=sse. See
// StreamClient for the contract.
func (c *GeminiClient) ChatStream(ctx context.Context, req Request, onDelta func(Delta)) (*Response, error) {
	if onDelta == nil {
		onDelta = func(Delta) {}
	}
	if c.noStream.Load() {
		return c.Chat(ctx, req)
	}
	if err := validateBaseURL(c.cfg.BaseURL); err != nil {
		return nil, &StreamError{Err: err}
	}
	ctx = withSchemeDialPolicy(ctx, c.cfg.BaseURL)

	body, err := c.encode(req)
	if err != nil {
		return nil, err
	}
	modelName := strings.TrimPrefix(c.cfg.Model, "models/")
	endpoint := fmt.Sprintf("%s/models/%s:streamGenerateContent?alt=sse", strings.TrimRight(c.cfg.BaseURL, "/"), url.PathEscape(modelName))
	secret := c.cfg.APIKey.SecretValue()

	resp, err := runStream(ctx, streamSpec{
		client:    c.streamHTTP,
		endpoint:  endpoint,
		wireLimit: maxStreamWireBytes,
		body:      body,
		secret:    secret,
		header: func(r *http.Request) {
			if secret != "" {
				r.Header.Set("x-goog-api-key", secret)
			}
		},
		timeout: c.cfg.Timeout,
		total:   streamTotal(c.cfg.Timeout, c.streamMaxTotal),
		sleep:   c.sleep,
		backoff: c.backoff,
		authBody: func(status int, raw string) bool {
			return status == http.StatusBadRequest && strings.Contains(raw, "API_KEY_INVALID")
		},
	}, newGeminiStream(onDelta, secret))

	var rej *streamRejected
	if errors.As(err, &rej) {
		r, cerr := c.Chat(ctx, req)
		if cerr != nil {
			return nil, cerr
		}
		c.noStream.Store(true)
		r.StreamDowngraded = true
		return r, nil
	}
	return resp, err
}
