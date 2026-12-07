package spatiussdkgo

import (
	"errors"
	"fmt"

	message "github.com/spatius-ai/spatius-sdk-go/proto/generated"
	"google.golang.org/protobuf/proto"
)

func (s *AvatarSession) sendPrismConfigureSession() error {
	if s.conn == nil {
		return errors.New("websocket connection is not established")
	}

	clientConfig := &message.ClientConfigureSession{
		SampleRate:           int32(s.config.SampleRate),
		Bitrate:              int32(s.config.Bitrate),
		AudioFormat:          message.AudioFormat(protoAudioFormat(s.config.AudioFormat)),
		TransportCompression: message.TransportCompression_TRANSPORT_COMPRESSION_NONE,
	}

	if len(s.config.ExtraParams) > 0 {
		clientConfig.ExtraParams = s.config.ExtraParams
	}

	// Add LiveKit egress configuration if provided
	if s.config.LiveKitEgress != nil {
		clientConfig.EgressType = message.EgressType_EGRESS_TYPE_LIVEKIT
		clientConfig.LivekitEgress = &message.LiveKitEgressConfig{
			Url:             s.config.LiveKitEgress.URL,
			ApiKey:          s.config.LiveKitEgress.APIKey,
			ApiSecret:       s.config.LiveKitEgress.APISecret,
			ApiToken:        s.config.LiveKitEgress.APIToken,
			RoomName:        s.config.LiveKitEgress.RoomName,
			PublisherId:     s.config.LiveKitEgress.PublisherID,
			ExtraAttributes: s.config.LiveKitEgress.ExtraAttributes,
			IdleTimeout:     s.config.LiveKitEgress.IdleTimeout,
		}
	}

	// Add Agora egress configuration if provided
	if s.config.AgoraEgress != nil {
		clientConfig.EgressType = message.EgressType_EGRESS_TYPE_AGORA
		clientConfig.AgoraEgress = &message.AgoraEgressConfig{
			ChannelName: s.config.AgoraEgress.ChannelName,
			Token:       s.config.AgoraEgress.Token,
			Uid:         s.config.AgoraEgress.UID,
			PublisherId: s.config.AgoraEgress.PublisherID,
		}
	}

	if trtc, ok := s.modelConfig.Transport.(*TRTCTransportConfig); ok {
		clientConfig.EgressType = message.EgressType_EGRESS_TYPE_TRTC
		clientConfig.TrtcEgress = &message.TRTCEgressConfig{
			SdkAppId: trtc.SDKAppID, UserId: trtc.UserID, UserSig: trtc.UserSig,
			RoomId: trtc.RoomID, StrRoomId: trtc.StrRoomID, Role: trtc.Role, Scene: trtc.Scene,
			StreamId: trtc.StreamID, UserDefineRecordId: trtc.UserDefineRecordID,
			PrivateMapKey: trtc.PrivateMapKey, BusinessInfo: trtc.BusinessInfo,
		}
	}

	msg := &message.Message{
		Type: message.MessageType_MESSAGE_CLIENT_CONFIGURE_SESSION,
		Data: &message.Message_ClientConfigureSession{
			ClientConfigureSession: clientConfig,
		},
	}

	if err := s.writeMessage(msg); err != nil {
		return fmt.Errorf("start avatar session: send configure session message: %w", err)
	}
	return nil
}

func (s *AvatarSession) decodePrismConfirm(payload []byte) (string, error) {
	var envelope message.Message
	if err := proto.Unmarshal(payload, &envelope); err != nil {
		return "", NewAvatarSDKError(
			ErrorCodeProtocolError,
			fmt.Sprintf("failed during websocket handshake: invalid protobuf payload: %v", err),
		)
	}

	switch envelope.GetType() {
	case message.MessageType_MESSAGE_SERVER_CONFIRM_SESSION:
		confirm := envelope.GetServerConfirmSession()
		if confirm == nil || confirm.GetConnectionId() == "" {
			return "", NewAvatarSDKError(
				ErrorCodeProtocolError,
				"handshake succeeded but server_confirm_session.connection_id is empty",
			)
		}
		return confirm.GetConnectionId(), nil

	case message.MessageType_MESSAGE_SERVER_ERROR:
		serverErr := envelope.GetServerError()
		if serverErr == nil {
			return "", NewAvatarSDKError(ErrorCodeProtocolError, "server error during handshake: missing payload")
		}
		return "", newServerAvatarSDKError(
			"websocket_handshake",
			serverErr.GetCode(),
			s.redactTRTCDetail(serverErr.GetMessage()),
			serverErr.GetConnectionId(),
			serverErr.GetReqId(),
		)

	default:
		return "", fmt.Errorf("start avatar session: unexpected message during handshake: type=%v", envelope.GetType())
	}
}

func prismAudio(reqID string, payload []byte, end bool, traceContext map[string]string) proto.Message {
	audioInput := &message.ClientAudioInput{
		ReqId: reqID,
		Audio: payload,
		End:   end,
	}
	if traceparent := traceContext["traceparent"]; traceparent != "" || traceContext["tracestate"] != "" {
		audioInput.TraceContext = &message.TraceContext{
			Traceparent: traceparent,
			Tracestate:  traceContext["tracestate"],
		}
	}

	return &message.Message{
		Type: message.MessageType_MESSAGE_CLIENT_AUDIO_INPUT,
		Data: &message.Message_ClientAudioInput{
			ClientAudioInput: audioInput,
		},
	}

}

func prismInterrupt(reqID string) proto.Message {
	return &message.Message{
		Type: message.MessageType_MESSAGE_CLIENT_INTERRUPT,
		Data: &message.Message_ClientInterrupt{
			ClientInterrupt: &message.ClientInterrupt{
				ReqId: reqID,
			},
		},
	}

}

func (s *AvatarSession) handlePrismMessage(payload []byte, callbacks *callbackDispatcher) {
	cfg := s.config
	var envelope message.Message
	if err := proto.Unmarshal(payload, &envelope); err != nil {
		if cfg != nil && cfg.OnError != nil {
			asyncErr := fmt.Errorf("avatar session read loop: decode message: %w", err)
			callbacks.dispatch(func() { cfg.OnError(asyncErr) })
		}
		return
	}

	switch envelope.GetType() {
	case message.MessageType_MESSAGE_SERVER_RESPONSE_ANIMATION:
		anim := envelope.GetServerResponseAnimation()
		last := anim != nil && anim.GetEnd()
		if anim != nil {
			s.recordAnimationTelemetry(anim.GetReqId(), last)
		}
		if cfg != nil && cfg.TransportFrames != nil {
			// payload is a fresh buffer per ReadMessage and proto.Unmarshal
			// does not retain a reference to it, so it is safe to hand to the
			// callback as-is.
			callbacks.dispatch(func() { cfg.TransportFrames(payload, last) })
		}
	case message.MessageType_MESSAGE_SERVER_ERROR:
		serverErr := envelope.GetServerError()
		if serverErr == nil {
			if cfg != nil && cfg.OnError != nil {
				callbackErr := errors.New("avatar session read loop: error message missing payload")
				callbacks.dispatch(func() { cfg.OnError(callbackErr) })
			}
			return
		}
		report := newServerAvatarSDKError(
			"runtime",
			serverErr.GetCode(),
			s.redactTRTCDetail(serverErr.GetMessage()),
			serverErr.GetConnectionId(),
			serverErr.GetReqId(),
		)
		s.finishRequestTelemetry(serverErr.GetReqId(), "server_error", report)
		if cfg != nil && cfg.OnError != nil {
			callbacks.dispatch(func() { cfg.OnError(report) })
		}
	}
}
