package gateway

import (
	"bytes"
	"encoding/json"
)

// tokens are the counts a backend reports for one request. A nil count means the backend did not
// report it, which is different from zero and is logged as absent.
type tokens struct {
	prompt, completion *int
}

// sniffer watches an answer go past and picks out the token counts for the log (the path of a
// request, step 6). It holds the answer in memory only for as long as it takes to find them and
// never passes the text anywhere: request and answer text is never logged.
type sniffer struct {
	// stream is true for a server-sent event stream, where the counts arrive in one event near
	// the end, and false for a single JSON answer, where they are a field of the whole.
	stream bool
	buf    []byte
	// over is set once a single JSON answer has outgrown the limit; its counts are then unknown.
	over bool
	got  tokens
}

// The most of an answer held while looking for counts. A single JSON answer larger than this
// goes unreported; a stream is read a line at a time, so only one line is ever held.
const sniffLimit = 8 << 20

// usageShape is the part of an OpenAI-style answer, or of one stream event, that carries counts.
type usageShape struct {
	Usage *struct {
		Prompt     *int `json:"prompt_tokens"`
		Completion *int `json:"completion_tokens"`
	} `json:"usage"`
}

// Write takes the next piece of the answer. It never fails: the log is not worth an answer.
func (s *sniffer) Write(p []byte) (int, error) {
	if s.over {
		return len(p), nil
	}
	s.buf = append(s.buf, p...)
	if !s.stream {
		if len(s.buf) > sniffLimit {
			s.over, s.buf = true, nil
		}
		return len(p), nil
	}
	for {
		i := bytes.IndexByte(s.buf, '\n')
		if i < 0 {
			// A line longer than the limit is not an event carrying counts; drop it.
			if len(s.buf) > sniffLimit {
				s.buf = nil
			}
			return len(p), nil
		}
		s.line(s.buf[:i])
		s.buf = s.buf[i+1:]
	}
}

// line reads one line of a stream. Only a data line that mentions usage is parsed, so the cost
// for the many lines that carry text is one search.
func (s *sniffer) line(line []byte) {
	data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
	if !ok || !bytes.Contains(data, []byte(`"usage"`)) {
		return
	}
	s.parse(data)
}

func (s *sniffer) parse(data []byte) {
	var u usageShape
	// An event or answer that is not the expected shape simply reports no counts.
	if json.Unmarshal(data, &u) != nil || u.Usage == nil {
		return
	}
	s.got = tokens{prompt: u.Usage.Prompt, completion: u.Usage.Completion}
}

// done returns the counts found once the answer has ended.
func (s *sniffer) done() tokens {
	if !s.stream && !s.over {
		s.parse(s.buf)
	} else if s.stream && len(s.buf) > 0 {
		// A last line with no newline after it.
		s.line(s.buf)
	}
	s.buf = nil
	return s.got
}
