package claudecode

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// stream is one turn's standard input, in stream-json: the prompt, then
// each message the turn's Steering takes in, each a user frame with a
// UUID, which Claude Code's results name the messages they answered by.
type stream struct {
	turn *harness.Steering

	mu      sync.Mutex
	stdin   io.WriteCloser
	session string
	// uuids are the UUIDs of the frames written, each to the ID it was
	// taken in with, in order.
	uuids []written
}

type written struct{ id, uuid string }

// newStream is the stream of a turn writing to stdin, taking messages
// from steering; from a Steering of its own when nil.
func newStream(steering *harness.Steering, stdin io.WriteCloser) *stream {
	if steering == nil {
		steering = &harness.Steering{}
	}
	return &stream{turn: steering, stdin: stdin}
}

// start writes the prompt, and attaches the stream to the turn's Steering.
func (s *stream) start(prompt string) error {
	return s.turn.Attach(s.write, prompt)
}

// write writes one user frame with a new UUID.
func (s *stream) write(id string, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stdin == nil {
		return harness.ErrClosed
	}
	uuid := newUUID()
	if _, err := s.stdin.Write(userFrame(uuid, s.session, text)); err != nil {
		return err
	}
	s.uuids = append(s.uuids, written{id, uuid})
	return nil
}

func (s *stream) setSession(session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.session = session
}

// names returns the IDs of the messages a result names by UUID; all those
// written when it names none at all (an older Claude Code).
func (s *stream) names(uuids *[]string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, w := range s.uuids {
		if uuids == nil || slices.Contains(*uuids, w.uuid) {
			ids = append(ids, w.id)
		}
	}
	return ids
}

// close closes the turn's input, so Claude Code ends once it has answered
// what it read; it then takes no more.
func (s *stream) close() {
	s.turn.Detach()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stdin != nil {
		_ = s.stdin.Close()
		s.stdin = nil
	}
}

// newUUID is a random version 4 UUID, as Claude Code's own message IDs.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// userFrame is one stream-json user message, as the Agent SDK writes it.
func userFrame(uuid string, session string, text string) []byte {
	line, _ := json.Marshal(map[string]any{
		"type":               "user",
		"uuid":               uuid,
		"session_id":         session,
		"parent_tool_use_id": nil,
		"message": map[string]any{
			"role":    "user",
			"content": []map[string]string{{"type": "text", "text": text}},
		},
	})
	return append(line, '\n')
}
