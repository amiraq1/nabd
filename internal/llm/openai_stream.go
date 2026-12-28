package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

type openAIStreamToolDelta struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type openAIStreamChunk struct {
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role      string                  `json:"role"`
			Content   string                  `json:"content"`
			ToolCalls []openAIStreamToolDelta `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
	Error json.RawMessage `json:"error"`
}

type openAIToolSlot struct {
	id, typ, name string
	args          strings.Builder
}

// openAIStream accumulates one OpenAI-compatible streamed reply. Nothing it
// collects is exposed as a tool call until result() has validated the whole
// reply.
type openAIStream struct {
	onDelta   func(Delta)
	secret    string
	text      strings.Builder
	slots     map[int]*openAIToolSlot
	ids       map[string]int
	nextIdx   int
	total     int
	finish    string
	sawFinish bool
	sawDone   bool
	usage     json.RawMessage
	sent      bool
}

func newOpenAIStream(onDelta func(Delta), secret string) *openAIStream {
	return &openAIStream{
		onDelta: onDelta,
		secret:  secret,
		slots:   make(map[int]*openAIToolSlot),
		ids:     make(map[string]int),
	}
}

func (s *openAIStream) finished() bool  { return s.sawFinish }
func (s *openAIStream) delivered() bool { return s.sent }

func (s *openAIStream) event(data []byte) (bool, error) {
	d := bytes.TrimSpace(data)
	if len(d) == 0 {
		return false, nil
	}
	if string(d) == "[DONE]" {
		s.sawDone = true
		return true, nil
	}
	var ch openAIStreamChunk
	if err := json.Unmarshal(d, &ch); err != nil {
		return false, fmt.Errorf("decode stream event: %w", err)
	}
	if len(ch.Error) > 0 && string(ch.Error) != "null" {
		return false, s.providerError(ch.Error)
	}
	if len(ch.Usage) > 0 && string(ch.Usage) != "null" {
		s.usage = ch.Usage
	}
	for _, c := range ch.Choices {
		if c.Index != 0 {
			continue
		}
		if c.Delta.Role != "" && c.Delta.Role != "assistant" {
			return false, fmt.Errorf("response message role must be assistant")
		}
		if t := c.Delta.Content; t != "" {
			if err := s.addBytes(len(t)); err != nil {
				return false, err
			}
			s.text.WriteString(t)
			s.sent = true
			s.onDelta(Delta{Text: t})
		}
		for _, tc := range c.Delta.ToolCalls {
			if err := s.toolDelta(tc); err != nil {
				return false, err
			}
		}
		if c.FinishReason != nil && *c.FinishReason != "" {
			s.finish = *c.FinishReason
			s.sawFinish = true
		}
	}
	return false, nil
}

func (s *openAIStream) addBytes(n int) error {
	s.total += n
	if s.total > maxStreamContent {
		return ErrStreamTooLarge
	}
	return nil
}

func (s *openAIStream) providerError(raw json.RawMessage) error {
	var obj struct {
		Message string `json:"message"`
	}
	msg := ""
	if json.Unmarshal(raw, &obj) == nil && obj.Message != "" {
		msg = obj.Message
	} else {
		var str string
		if json.Unmarshal(raw, &str) == nil {
			msg = str
		} else {
			msg = string(raw)
		}
	}
	if s.secret != "" {
		msg = redactSecret(msg, s.secret)
	}
	return fmt.Errorf("provider error in stream: %s", clipText(msg, 300))
}

func (s *openAIStream) slotIndex(tc openAIStreamToolDelta) (int, error) {
	if tc.Index != nil {
		i := *tc.Index
		if i < 0 || i >= maxToolCalls {
			return 0, fmt.Errorf("tool call index %d out of range (limit %d)", i, maxToolCalls)
		}
		if i >= s.nextIdx {
			s.nextIdx = i + 1
		}
		return i, nil
	}
	if tc.ID == "" {
		return 0, fmt.Errorf("tool call delta has neither index nor id")
	}
	if _, seen := s.ids[tc.ID]; seen {
		return 0, fmt.Errorf("tool call delta without index repeats an id")
	}
	i := s.nextIdx
	if i >= maxToolCalls {
		return 0, fmt.Errorf("too many tool calls in one response (limit %d)", maxToolCalls)
	}
	s.nextIdx = i + 1
	return i, nil
}

func (s *openAIStream) toolDelta(tc openAIStreamToolDelta) error {
	idx, err := s.slotIndex(tc)
	if err != nil {
		return err
	}
	slot := s.slots[idx]
	if slot == nil {
		slot = &openAIToolSlot{}
		s.slots[idx] = slot
	}
	if tc.ID != "" {
		switch {
		case len(tc.ID) > maxIDNameBytes:
			return fmt.Errorf("tool call id exceeds %d bytes", maxIDNameBytes)
		case slot.id == "":
			if prev, dup := s.ids[tc.ID]; dup && prev != idx {
				return fmt.Errorf("response contains duplicate tool call IDs")
			}
			slot.id = tc.ID
			s.ids[tc.ID] = idx
		case slot.id != tc.ID:
			return fmt.Errorf("tool call %d has conflicting ids", idx)
		}
	}
	if tc.Type != "" {
		if tc.Type != "function" {
			return fmt.Errorf("response contains invalid tool call")
		}
		slot.typ = tc.Type
	}
	if n := tc.Function.Name; n != "" {
		switch {
		case len(n) > maxIDNameBytes:
			return fmt.Errorf("tool call name exceeds %d bytes", maxIDNameBytes)
		case slot.name == "":
			slot.name = n
		case slot.name != n:
			return fmt.Errorf("tool call %d has conflicting names", idx)
		}
	}
	if a := tc.Function.Arguments; a != "" {
		if err := s.addBytes(len(a)); err != nil {
			return err
		}
		slot.args.WriteString(a)
	}
	return nil
}

func (s *openAIStream) result() (*Response, error) {
	if !s.sawFinish {
		return nil, ErrStreamIncomplete
	}
	var calls []ToolCall
	for i := 0; i < len(s.slots); i++ {
		slot, ok := s.slots[i]
		if !ok {
			return nil, fmt.Errorf("tool call indexes are not contiguous")
		}
		var tc ToolCall
		tc.ID = slot.id
		tc.Type = slot.typ
		tc.Function.Name = slot.name
		tc.Function.Arguments = slot.args.String()
		calls = append(calls, tc)
	}
	if len(calls) > 0 && (s.finish == "length" || s.finish == "content_filter") {
		return nil, fmt.Errorf("stream stopped with finish_reason %q; tool calls discarded", s.finish)
	}
	if err := normalizeToolCalls(calls); err != nil {
		return nil, err
	}
	return &Response{
		Message:      Message{Role: "assistant", Content: s.text.String(), ToolCalls: calls},
		FinishReason: s.finish,
		Usage:        parseOpenAIUsage(s.usage),
	}, nil
}

// ChatStream streams the reply, calling onDelta with visible text as it
// arrives. See StreamClient for the contract.
func (c *OpenAIClient) ChatStream(ctx context.Context, req Request, onDelta func(Delta)) (*Response, error) {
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

	includeUsage := !c.noUsageOpt.Load()
	dropped := false
	for {
		extra := map[string]any{"stream": true}
		if includeUsage {
			extra["stream_options"] = map[string]any{"include_usage": true}
		}
		body, err := c.encodePayload(req, extra)
		if err != nil {
			return nil, err
		}
		resp, err := c.streamOnce(ctx, body, onDelta)
		var rej *streamRejected
		if errors.As(err, &rej) {
			if includeUsage {
				// Some servers reject stream_options. Nothing was generated, so
				// retry once without it; usage then simply stays unavailable.
				includeUsage = false
				dropped = true
				continue
			}
			return c.downgrade(ctx, req)
		}
		if err == nil && dropped {
			c.noUsageOpt.Store(true)
		}
		return resp, err
	}
}

// downgrade answers a rejected streaming request with one plain Chat call. Only
// if that succeeds is streaming switched off for the rest of the session, so an
// unrelated 400 (for example an over-long prompt) does not disable it.
func (c *OpenAIClient) downgrade(ctx context.Context, req Request) (*Response, error) {
	r, err := c.Chat(ctx, req)
	if err != nil {
		return nil, err
	}
	c.noStream.Store(true)
	r.StreamDowngraded = true
	return r, nil
}

func (c *OpenAIClient) streamOnce(ctx context.Context, body []byte, onDelta func(Delta)) (*Response, error) {
	secret := c.cfg.APIKey.SecretValue()
	return runStream(ctx, streamSpec{
		client:    c.streamHTTP,
		endpoint:  strings.TrimRight(c.cfg.BaseURL, "/") + "/chat/completions",
		wireLimit: maxStreamWireBytes,
		body:      body,
		secret:    secret,
		header: func(r *http.Request) {
			if secret != "" {
				r.Header.Set("Authorization", "Bearer "+secret)
			}
		},
		timeout:      c.cfg.Timeout,
		total:        streamTotal(c.cfg.Timeout, c.streamMaxTotal),
		sleep:        c.sleep,
		backoff:      c.backoff,
		jsonFallback: parseResponse,
	}, newOpenAIStream(onDelta, secret))
}
