package llm

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func readAllEvents(t *testing.T, r io.Reader) ([]string, error) {
	t.Helper()
	sr := newSSEReader(r)
	var out []string
	for {
		data, err := sr.next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, string(data))
	}
}

func TestSSEParserRules(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"lf", "data: a\n\ndata: b\n\n", []string{"a", "b"}},
		{"crlf", "data: a\r\n\r\ndata: b\r\n\r\n", []string{"a", "b"}},
		{"lone cr", "data: a\r\rdata: b\r\r", []string{"a", "b"}},
		{"mixed endings", "data: a\r\n\ndata: b\n\r\n", []string{"a", "b"}},
		{"multi data joined", "data: one\ndata: two\ndata:three\n\n", []string{"one\ntwo\nthree"}},
		{"comments and keepalive", ": ping\ndata: x\n: another\n\n: only comment\n\n", []string{"x"}},
		{"ignored fields", "event: message\nid: 7\nretry: 100\ndata: y\n\n", []string{"y"}},
		{"field without colon", "data\n\ndata: z\n\n", []string{"", "z"}},
		{"only one leading space stripped", "data:  two\n\n", []string{" two"}},
		{"bom", "\xEF\xBB\xBFdata: a\n\n", []string{"a"}},
		{"blank lines between", "\n\n\ndata: a\n\n\n\n", []string{"a"}},
		{"unterminated event discarded", "data: a\n\ndata: partial", []string{"a"}},
		{"event without blank line discarded", "data: a\n\ndata: b\n", []string{"a"}},
		{"event with no data field", "event: x\n\ndata: ok\n\n", []string{"ok"}},
		{"utf8 payload", "data: مرحبا 👋\n\n", []string{"مرحبا 👋"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			readers := map[string]io.Reader{
				"whole":    strings.NewReader(tc.in),
				"onebyte":  iotest.OneByteReader(strings.NewReader(tc.in)),
				"dataerr":  iotest.DataErrReader(strings.NewReader(tc.in)),
				"halfread": iotest.HalfReader(strings.NewReader(tc.in)),
			}
			for rname, r := range readers {
				got, err := readAllEvents(t, r)
				if err != nil {
					t.Fatalf("%s: %v", rname, err)
				}
				if strings.Join(got, "|") != strings.Join(tc.want, "|") || len(got) != len(tc.want) {
					t.Fatalf("%s: got %q want %q", rname, got, tc.want)
				}
			}
		})
	}
}

func TestSSEParserLimits(t *testing.T) {
	sr := newSSEReader(strings.NewReader("data: " + strings.Repeat("a", maxSSELineBytes+10) + "\n\n"))
	if _, err := sr.next(); !errors.Is(err, ErrStreamLineTooLong) {
		t.Fatalf("line limit: %v", err)
	}

	// Many short data lines that together exceed the event limit.
	line := "data: " + strings.Repeat("b", 60<<10) + "\n"
	big := strings.Repeat(line, 20) + "\n"
	sr = newSSEReader(strings.NewReader(big))
	if _, err := sr.next(); !errors.Is(err, ErrStreamEventTooLarge) {
		t.Fatalf("event limit: %v", err)
	}

	// A line of exactly the limit is accepted.
	sr = newSSEReader(strings.NewReader("data: " + strings.Repeat("c", maxSSELineBytes-6) + "\n\n"))
	if _, err := sr.next(); err != nil {
		t.Fatalf("line at limit: %v", err)
	}
}

func TestSSEParserPropagatesReadErrors(t *testing.T) {
	boom := errors.New("boom")
	r := io.MultiReader(strings.NewReader("data: a\n\ndata: b"), iotest.ErrReader(boom))
	sr := newSSEReader(r)
	if data, err := sr.next(); err != nil || string(data) != "a" {
		t.Fatalf("first: %q %v", data, err)
	}
	if _, err := sr.next(); !errors.Is(err, boom) {
		t.Fatalf("want boom, got %v", err)
	}

	// A lone CR at the end followed by a read error keeps the error.
	r = io.MultiReader(strings.NewReader("data: a\r"), iotest.ErrReader(boom))
	sr = newSSEReader(r)
	var last error
	for i := 0; i < 3 && last == nil; i++ {
		_, last = sr.next()
	}
	if !errors.Is(last, boom) {
		t.Fatalf("CR then error: %v", last)
	}
}

type countingState struct{ n int }

func (c *countingState) event([]byte) (bool, error) { c.n++; return false, nil }
func (c *countingState) finished() bool             { return false }
func (c *countingState) delivered() bool            { return false }
func (c *countingState) result() (*Response, error) { return nil, nil }

func TestReadEventsCountLimit(t *testing.T) {
	var buf bytes.Buffer
	for i := 0; i < maxStreamEvents+1; i++ {
		buf.WriteString("data: x\n\n")
	}
	w := newStreamWatch(func(error) {}, 1<<40, 1<<40)
	defer w.stop()
	st := &countingState{}
	received, err := readEvents(&buf, w, st)
	if !errors.Is(err, ErrStreamTooManyEvents) || !received {
		t.Fatalf("got received=%v err=%v", received, err)
	}
	if st.n != maxStreamEvents {
		t.Fatalf("processed %d events, want %d", st.n, maxStreamEvents)
	}
}
