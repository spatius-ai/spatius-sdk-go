package spatiussdkgo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	message "github.com/spatius-ai/spatius-sdk-go/proto/generated/spectrum"
)

type turnPhase uint8

const (
	turnIdle turnPhase = iota
	turnListening
	turnAwaitingExpression
	turnReplying
)

func (p turnPhase) String() string {
	switch p {
	case turnIdle:
		return "idle"
	case turnListening:
		return "listening"
	case turnAwaitingExpression:
		return "awaiting_expression"
	case turnReplying:
		return "replying"
	default:
		return "unknown"
	}
}

func (s *AvatarSession) turnOrderError(call, expected string) error {
	return fmt.Errorf("%s(): state=%s, req_id=%q; %s", call, s.turnPhase, s.lastReqID, expected)
}

// UserSpeakStart starts a user turn and interrupts any previous reply.
func (s *AvatarSession) UserSpeakStart() (string, error) {
	if err := s.requireSpectrum("UserSpeakStart"); err != nil {
		return "", err
	}
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.conn == nil {
		return "", errors.New("user speak start: websocket connection is not established")
	}
	id, err := GenerateLogID()
	if err != nil {
		return "", err
	}
	if s.turnPhase == turnListening {
		slog.Warn("UserSpeakStart(): restarting listening; check whether ASR reported speech start twice", "req_id", s.lastReqID)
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
	if err := s.requireSpectrum("UserSpeakEnd"); err != nil {
		return "", err
	}
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.turnPhase != turnListening {
		expected := "call UserSpeakStart() before ending speech"
		if s.turnPhase == turnAwaitingExpression {
			expected = "speech already ended; call SetExpression() or SendAudio()"
		}
		return "", s.turnOrderError("UserSpeakEnd", expected)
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

// SetExpression selects one or more emotion labels for a reply, for example
// SetExpression("happy"). The first label drives the reply and RTC clients
// receive all selected labels at strength 1.0. Unsupported labels return an
// error before the reply starts.
func (s *AvatarSession) SetExpression(labels ...string) (string, error) {
	if err := s.requireSpectrum("SetExpression"); err != nil {
		return "", err
	}
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.turnPhase == turnListening {
		return "", s.turnOrderError("SetExpression", "call UserSpeakEnd() first")
	}
	if s.turnPhase == turnReplying {
		return "", s.turnOrderError("SetExpression", "continue the reply with SendAudio()")
	}
	if s.conn == nil {
		return "", errors.New("set expression: websocket connection is not established")
	}
	if len(labels) == 0 {
		return "", errors.New("at least one expression is required")
	}
	seen := make(map[string]bool, len(labels))
	for _, label := range labels {
		if label == "" || seen[label] {
			return "", errors.New("expression labels must be nonempty and unique")
		}
		seen[label] = true
	}
	detail, err := s.GetAvatarDetail(context.Background())
	if err != nil {
		return "", err
	}
	for _, label := range labels {
		if !slices.Contains(detail.AvailableEmotions, label) {
			return "", fmt.Errorf("SetExpression(): unsupported emotion %q for avatar %q; available emotions: %q", label, s.config.AvatarID, detail.AvailableEmotions)
		}
	}
	return s.startReply(labels...)
}

// startReply is called with turnMu held and validated labels.
func (s *AvatarSession) startReply(labels ...string) (string, error) {
	event := &message.ClientSetExpression{}
	for _, label := range labels {
		event.Expressions = append(event.Expressions, &message.Expression{Label: label, Strength: 1.0})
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
