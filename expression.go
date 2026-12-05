package spatiussdkgo

import (
	"errors"
	"math"

	message "github.com/spatius-ai/spatius-sdk-go/proto/generated"
)

// Expression selects one of the avatar's emotion labels with a strength from 0 to 1.
type Expression struct {
	Label    string
	Strength float32
}

// SetExpression opens a reply with an explicit expression list. The first
// entry drives the reply and RTC clients receive the full list.
func (s *AvatarSession) SetExpression(expressions []Expression) (string, error) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.currentReqID != "" {
		return "", errors.New("the current reply already has an expression")
	}
	return s.startReply(expressions)
}

// startReply is called with turnMu held. Commit the request ID only after the write succeeds.
func (s *AvatarSession) startReply(expressions []Expression) (string, error) {
	if s.conn == nil {
		return "", errors.New("set expression: websocket connection is not established")
	}
	if len(expressions) == 0 {
		return "", errors.New("at least one expression is required")
	}
	event := &message.ClientSetExpression{}
	seen := make(map[string]bool, len(expressions))
	for _, e := range expressions {
		if e.Label == "" || seen[e.Label] {
			return "", errors.New("expression labels must be nonempty and unique")
		}
		if e.Strength < 0 || e.Strength > 1 || math.IsNaN(float64(e.Strength)) {
			return "", errors.New("expression strength must be finite and between 0 and 1")
		}
		seen[e.Label] = true
		event.Expressions = append(event.Expressions, &message.Expression{Label: e.Label, Strength: e.Strength})
	}
	id, err := GenerateLogID()
	if err != nil {
		return "", err
	}
	event.ReqId = id
	err = s.writeMessage(&message.Message{
		Type: message.MessageType_MESSAGE_CLIENT_SET_EXPRESSION,
		Data: &message.Message_ClientSetExpression{ClientSetExpression: event},
	})
	if err != nil {
		return "", err
	}
	s.currentReqID = id
	s.lastReqID = id
	return id, nil
}
