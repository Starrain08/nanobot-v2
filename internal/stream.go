package nb

import (
	"context"
	"fmt"
	"strings"
)

// Stream is an incremental C2C message.
//
// The platform keeps the visible text as "everything sent so far": each chunk
// carries the cumulative content (input_mode=replace), so the prefix may never
// change (error 40007). Chunks share one stream_msg_id returned by the first
// call, and one passive msg_id/msg_seq pair.
type Stream struct {
	bot     *Bot
	userOID string
	msgID   string
	msgSeq  int
	id      string
	index   int
	text    strings.Builder
	sent    string
	closed  bool
}

// StreamSend sends a complete streaming message in one shot (first + final
// chunk collapsed). Useful for "append-only markdown" output such as LLM
// answers where the whole text is already known.
func (b *Bot) StreamSend(ctx context.Context, userOID, text string) error {
	s, err := b.NewStream(ctx, userOID)
	if err != nil {
		return err
	}
	return s.Finish(ctx, text)
}

// NewStream opens a streaming message for a C2C user.
func (b *Bot) NewStream(ctx context.Context, userOID string) (*Stream, error) {
	s := &Stream{bot: b, userOID: userOID}
	if t, ok := b.win.Next(b.selfID, SceneC2C, userOID); ok {
		s.msgID, s.msgSeq = t.MsgID, t.Seq
	} else if !b.caps.Proactive(SceneC2C, userOID) {
		return nil, ErrNoReplyWindow
	}
	// The first chunk of an empty stream only opens the placeholder.
	if err := s.chunk(ctx, 1); err != nil {
		return nil, err
	}
	return s, nil
}

// Append pushes more text; the platform shows the accumulated prefix.
func (s *Stream) Append(ctx context.Context, text string) error {
	if s.closed {
		return fmt.Errorf("stream already closed")
	}
	s.text.WriteString(text)
	return s.chunk(ctx, 1)
}

// Finish sends the final chunk and closes the stream.
func (s *Stream) Finish(ctx context.Context, text string) error {
	if s.closed {
		return nil
	}
	s.text.WriteString(text)
	if err := s.chunk(ctx, 10); err != nil {
		return err
	}
	s.closed = true
	return nil
}

// ID returns the platform stream_msg_id (available after the first chunk).
func (s *Stream) ID() string { return s.id }

// chunk posts the cumulative text.
func (s *Stream) chunk(ctx context.Context, state int) error {
	req := StreamRequest{
		InputMode:   "replace",
		InputState:  state,
		Index:       s.index,
		ContentType: "markdown",
		ContentRaw:  s.text.String(),
		MsgID:       s.msgID,
		MsgSeq:      s.msgSeq,
		StreamMsgID: s.id,
	}
	var out StreamResponse
	if err := s.bot.api.Do(ctx, "POST", "/v2/users/"+s.userOID+"/stream_messages", req, &out); err != nil {
		return err
	}
	if s.id == "" && out.ID != "" {
		s.id = out.ID
	}
	s.sent = s.text.String()
	s.index++
	return nil
}
