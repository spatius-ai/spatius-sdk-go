package spatiussdkgo

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTRTCValidationAndRedaction(t *testing.T) {
	const credential = "opaque-test-credential"
	for _, model := range []Model{ModelPrism, ModelSpectrum} {
		t.Run(string(model), func(t *testing.T) {
			for _, transport := range []*TRTCTransportConfig{nil, {}, {RoomSession: " \t"}} {
				s := NewAvatarSessionForModel(ModelConfig{model, transport})
				if err := s.Init(context.Background()); err == nil || !strings.Contains(err.Error(), "room session") {
					t.Error("invalid room session not rejected before initialization")
				}
			}
			cfg := ModelConfig{model, &TRTCTransportConfig{RoomSession: credential}}
			for _, opt := range []SessionOption{WithLiveKitEgress(&LiveKitEgressConfig{}), WithAgoraEgress(&AgoraEgressConfig{})} {
				err := NewAvatarSessionForModel(cfg, opt).Init(context.Background())
				if err == nil || !strings.Contains(err.Error(), "cannot be combined") || strings.Contains(err.Error(), credential) {
					t.Error("expected credential-free conflicting egress error")
				}
			}
			s := NewAvatarSessionForModel(cfg)
			if s.redactRoomSession("room rejected: "+credential) != "room rejected: [redacted]" {
				t.Error("server diagnostics must not echo room_session")
			}
			attrs := s.telemetryTraceAttributes()
			encoded, err := json.Marshal(cfg)
			if err != nil || attrs["egress_type"] != "trtc" || strings.Contains(fmt.Sprintf("%v %+v %#v %s", attrs, cfg, cfg, encoded), credential) {
				t.Error("TRTC diagnostic output must identify the provider without revealing room_session")
			}
		})
	}
}

func TestTRTCServerErrorClassification(t *testing.T) {
	for _, classify := range []func(string, string) AvatarSDKErrorCode{classifyServerErrorCode, classifySpectrumServerErrorCode} {
		if classify("3", "TRTC requires a room_session") != ErrorCodeInvalidEgressConfig {
			t.Error("expected invalid egress configuration")
		}
	}
}
