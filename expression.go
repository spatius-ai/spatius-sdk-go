package spatiussdkgo

import (
	"errors"
	"math"

	message "github.com/spatius-ai/spatius-sdk-go/proto/generated"
)

type turnPhase uint8

const (
	turnIdle turnPhase = iota
	turnListening
	turnAwaitingExpression
	turnReplying
)

// UserSpeakStart starts a user turn and interrupts any previous reply.
func (s *AvatarSession) UserSpeakStart() (string, error) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.conn == nil {
		return "", errors.New("user speak start: websocket connection is not established")
	}
	id, err := GenerateLogID()
	if err != nil {
		return "", err
	}
	err = s.writeMessage(&message.Message{
		Type: message.MessageType_MESSAGE_CLIENT_USER_SPEAK_START,
		Data: &message.Message_ClientUserSpeakStart{ClientUserSpeakStart: &message.ClientUserSpeakStart{ReqId: id}},
	})
	if err != nil {
		return "", err
	}
	s.finishRequestTelemetry(s.lastReqID, "superseded", nil)
	s.lastReqID = id
	s.turnPhase = turnListening
	s.audioEncoder = nil
	return id, nil
}

// UserSpeakEnd ends the user's speech. The expression and audio share its turn ID.
func (s *AvatarSession) UserSpeakEnd() (string, error) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.turnPhase != turnListening {
		return "", errors.New("UserSpeakEnd must follow UserSpeakStart")
	}
	err := s.writeMessage(&message.Message{
		Type: message.MessageType_MESSAGE_CLIENT_USER_SPEAK_END,
		Data: &message.Message_ClientUserSpeakEnd{ClientUserSpeakEnd: &message.ClientUserSpeakEnd{ReqId: s.lastReqID}},
	})
	if err != nil {
		return "", err
	}
	s.turnPhase = turnAwaitingExpression
	return s.lastReqID, nil
}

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
	if s.turnPhase == turnListening {
		return "", errors.New("call UserSpeakEnd before SetExpression")
	}
	if s.turnPhase == turnReplying {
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
	id := s.lastReqID
	if s.turnPhase != turnAwaitingExpression {
		var err error
		id, err = GenerateLogID()
		if err != nil {
			return "", err
		}
	}
	event.ReqId = id
	err := s.writeMessage(&message.Message{
		Type: message.MessageType_MESSAGE_CLIENT_SET_EXPRESSION,
		Data: &message.Message_ClientSetExpression{ClientSetExpression: event},
	})
	if err != nil {
		return "", err
	}
	s.turnPhase = turnReplying
	s.lastReqID = id
	return id, nil
}
