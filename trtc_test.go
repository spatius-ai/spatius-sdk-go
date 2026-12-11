package spatiussdkgo

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTRTCValidationAndRedaction(t *testing.T) {
	valid := &TRTCTransportConfig{SDKAppID: 7, UserID: "publisher", UserSig: "signed-user", RoomID: 42, PrivateMapKey: "private-key", BusinessInfo: "private-metadata"}
	invalid := int32(-1)
	for _, model := range []Model{ModelPrism, ModelSpectrum} {
		t.Run(string(model), func(t *testing.T) {
			newTRTC := func(c *TRTCTransportConfig) *sessionCore {
				if model == ModelPrism {
					return &NewPrismSession(WithTRTCEgress(c)).sessionCore
				}
				return NewSpectrumSession(SpectrumSessionConfig{Transport: c}).sessionCore
			}
			nilTransport := newTRTC(nil)
			if err := nilTransport.Init(context.Background()); err == nil || !strings.Contains(err.Error(), "TRTC") {
				t.Error("nil TRTC config must fail validation")
			}
			for name, invalidate := range map[string]func(*TRTCTransportConfig){
				"missing app":   func(c *TRTCTransportConfig) { c.SDKAppID = 0 },
				"blank user":    func(c *TRTCTransportConfig) { c.UserID = " " },
				"blank sig":     func(c *TRTCTransportConfig) { c.UserSig = " " },
				"no room":       func(c *TRTCTransportConfig) { c.RoomID = 0 },
				"both rooms":    func(c *TRTCTransportConfig) { c.StrRoomID = "42" },
				"unknown role":  func(c *TRTCTransportConfig) { c.Role = &invalid },
				"unknown scene": func(c *TRTCTransportConfig) { c.Scene = &invalid },
			} {
				c := *valid
				invalidate(&c)
				s := newTRTC(&c)
				if err := s.Init(context.Background()); err == nil || !strings.Contains(err.Error(), "TRTC") {
					t.Errorf("%s: expected TRTC validation error", name)
				}
			}
			s := newTRTC(valid)
			cfg := s.modelConfig
			attrs := s.telemetryTraceAttributes()
			encoded, err := json.Marshal(cfg)
			if err != nil || attrs["egress_type"] != "trtc" {
				t.Error("expected TRTC diagnostic output")
			}
			for _, secret := range []string{valid.UserSig, valid.PrivateMapKey, valid.BusinessInfo} {
				if strings.Contains(fmt.Sprintf("%v %+v %#v %s %s", attrs, cfg, cfg, encoded, s.redactTRTCDetail("room rejected: "+secret)), secret) {
					t.Error("TRTC diagnostics must not reveal sensitive fields")
				}
			}
		})
	}
	for _, opt := range []SessionOption{WithLiveKitEgress(&LiveKitEgressConfig{}), WithAgoraEgress(&AgoraEgressConfig{})} {
		err := NewPrismSession(WithTRTCEgress(valid), opt).Init(context.Background())
		if err == nil || !strings.Contains(err.Error(), "cannot be combined") || strings.Contains(err.Error(), valid.UserSig) {
			t.Error("expected credential-free conflicting egress error")
		}
	}
}

func TestTRTCServerErrorClassification(t *testing.T) {
	for _, classify := range []func(string, string) AvatarSDKErrorCode{classifyServerErrorCode, classifySpectrumServerErrorCode} {
		if classify("3", "TRTC option is unsupported by the native backend") != ErrorCodeInvalidEgressConfig {
			t.Error("expected invalid egress configuration")
		}
	}
}
