package spatiussdkgo_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	sdk "github.com/spatius-ai/spatius-sdk-go"
	prism "github.com/spatius-ai/spatius-sdk-go/proto/generated"
	spectrum "github.com/spatius-ai/spatius-sdk-go/proto/generated/spectrum"
	"google.golang.org/protobuf/proto"
)

// Compile an external client's positional literals against the published 1.1.0 layout.
var _ = sdk.SessionConfig{"", "", "", false, time.Time{}, 0, 0, "", nil, nil, nil, nil, nil, "", "", "", nil, nil, nil}
var _ = sdk.AvatarSDKError{"", "", "", "", "", ""}
var _ func(...sdk.SessionOption) *sdk.PrismSession = sdk.NewAvatarSession
var _ func(*sdk.AvatarSession) sdk.SessionConfig = (*sdk.PrismSession).Config

type audioSession interface {
	Init(context.Context) error
	Start(context.Context) (string, error)
	SendAudio([]byte, bool) (string, error)
	Interrupt() (string, error)
	Close() error
}

func ExampleTRTCTransportConfig() {
	scene := sdk.TRTCSceneVideoCall // Explicit zero; omit Scene to use the backend default.
	transport := &sdk.TRTCTransportConfig{
		SDKAppID: 12345, UserID: "avatar-publisher", UserSig: "<signed-user-credential>",
		StrRoomID: "demo-room", Scene: &scene, // Or use RoomID for a numeric room.
	}
	_ = sdk.NewSpectrumSession(sdk.SpectrumSessionConfig{Transport: transport})
	_ = sdk.NewPrismSession(sdk.WithTRTCEgress(transport))
}

func TestModelIsolation(t *testing.T) {
	for _, mode := range []string{"websocket", "livekit", "agora", "trtc/numeric", "trtc/string"} {
		t.Run(mode, func(t *testing.T) {
			var trtc *sdk.TRTCTransportConfig
			var wantTRTC string // Independent backend wire fixture; all credentials are synthetic.
			if strings.HasPrefix(mode, "trtc/") {
				trtc = &sdk.TRTCTransportConfig{SDKAppID: 7, UserID: "u", UserSig: " sig "}
				wantTRTC = "\x10\x07\x1a\x01u\x22\x05 sig "
				if mode == "trtc/numeric" {
					trtc.RoomID = 42
					wantTRTC += "\x28\x2a"
				} else {
					role, scene := sdk.TRTCRoleAnchor, sdk.TRTCSceneVideoCall
					trtc.StrRoomID, trtc.Role, trtc.Scene = "r", &role, &scene
					trtc.StreamID, trtc.UserDefineRecordID = "s", "d"
					trtc.PrivateMapKey, trtc.BusinessInfo = "k", "b"
					wantTRTC += "\x32\x01r\x38\x14\x42\x01s\x4a\x01d\x52\x01k\x5a\x01b\x60\x00"
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var lookups atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("/session-tokens", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"sessionToken":"token"}`) })
			mux.HandleFunc("/v3/avatar/avatar", func(w http.ResponseWriter, r *http.Request) {
				lookups.Add(1)
				fmt.Fprint(w, `{"availableEmotions":["calm"],"defaultEmotion":"calm"}`)
			})
			type packet struct {
				version int
				kind    int32
				id      string
			}
			packets := make(chan packet, 32)
			// Both protocols' minimal confirm, and an end frame with an unknown field
			// that must survive the raw callback byte-for-byte.
			confirm := []byte{8, 2, 26, 3, 10, 1, 'c'}
			frame := []byte{8, 5, 50, 2, 24, 1, 120, 1}
			for _, version := range []int{2, 3} {
				mux.HandleFunc(fmt.Sprintf("/v%d/driveningress/websocket", version), func(w http.ResponseWriter, r *http.Request) {
					up := websocket.Upgrader{}
					c, err := up.Upgrade(w, r, nil)
					if err != nil {
						return
					}
					defer c.Close()
					for {
						_, b, err := c.ReadMessage()
						if err != nil {
							return
						}
						var kind int32
						var id string
						if version == 2 {
							var m prism.Message
							if err := proto.Unmarshal(b, &m); err != nil {
								t.Error(err)
								return
							}
							kind = int32(m.Type)
							if cfg := m.GetClientConfigureSession(); cfg != nil {
								if cfg.GetSampleRate() != 16000 || (cfg.GetLivekitEgress() != nil) != (mode == "livekit") || (cfg.GetAgoraEgress() != nil) != (mode == "agora") {
									t.Errorf("unexpected V2 %s handshake", mode)
								}
								if trtc != nil {
									// Backend: sample_rate=16000, egress_type(5)=3, trtc_egress(9).
									wire, err := proto.Marshal(cfg)
									if err != nil || string(wire) != "\x08\x80\x7d\x28\x03\x4a"+string(byte(len(wantTRTC)))+wantTRTC {
										t.Error("incorrect Prism TRTC configure wire fields")
									}
								}
							}
							if a := m.GetClientAudioInput(); a != nil {
								id = a.ReqId
							}
							if i := m.GetClientInterrupt(); i != nil {
								id = i.ReqId
							}
						} else {
							var m spectrum.Message
							if err := proto.Unmarshal(b, &m); err != nil {
								t.Error(err)
								return
							}
							kind = int32(m.Type)
							if cfg := m.GetClientConfigureSession(); cfg != nil {
								tr := cfg.GetTransport()
								if cfg.GetAudioSampleRate() != 16000 || (tr.GetLivekit() != nil) != (mode == "livekit") || (tr.GetAgora() != nil) != (mode == "agora") {
									t.Errorf("unexpected V3 %s handshake", mode)
								}
								if trtc != nil {
									// Backend: destination oneof trtc(4).
									wire, err := proto.Marshal(tr)
									if err != nil || string(wire) != "\x22"+string(byte(len(wantTRTC)))+wantTRTC {
										t.Error("incorrect Spectrum TRTC transport wire fields")
									}
								}
							}
							if x := m.GetClientSetExpression(); x != nil {
								id = x.ReqId
								if x.Expressions[0].Label != "calm" {
									t.Error(x)
								}
							}
							if a := m.GetClientAudioInput(); a != nil {
								id = a.ReqId
							}
							if i := m.GetClientInterrupt(); i != nil {
								id = i.ReqId
							}
						}
						packets <- packet{version, kind, id}
						switch kind {
						case 1:
							err = c.WriteMessage(websocket.BinaryMessage, confirm)
						case 3:
							if mode == "websocket" {
								err = c.WriteMessage(websocket.BinaryMessage, frame)
							}
						}
						if err != nil {
							return
						}
					}
				})
			}
			srv := httptest.NewServer(mux)
			defer srv.Close()
			receive := func(want packet) {
				t.Helper()
				select {
				case m := <-packets:
					if m != want {
						t.Fatalf("received %v, want %v", m, want)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			var sessions []audioSession
			output := make(chan []byte, 2)
			for _, v := range []int{2, 3} {
				if v == 3 && mode == "websocket" {
					continue // Only Prism 1.x supports WebSocket frame delivery.
				}
				ingress := fmt.Sprintf("%s/v%d/driveningress", srv.URL, v)
				frames := func(b []byte, last bool) {
					if last {
						output <- b
					}
				}
				var session audioSession
				if v == 2 {
					opts := []sdk.PrismSessionOption{sdk.WithAppID("app"), sdk.WithAPIKey("key"), sdk.WithAvatarID("avatar"), sdk.WithConsoleEndpointURL(srv.URL), sdk.WithIngressEndpointURL(ingress), sdk.WithTransportFrames(frames)}
					if trtc != nil {
						opts = append(opts, sdk.WithTRTCEgress(trtc))
					}
					switch mode {
					case "livekit":
						opts = append(opts, sdk.WithLiveKitEgress(&sdk.LiveKitEgressConfig{APIToken: "token", RoomName: "room"}))
					case "agora":
						opts = append(opts, sdk.WithAgoraEgress(&sdk.AgoraEgressConfig{ChannelName: "room", UID: 0}))
					}
					session = sdk.NewPrismSession(opts...)
				} else {
					g := sdk.SpectrumSessionConfig{AppID: "app", APIKey: "key", AvatarID: "avatar", ConsoleEndpointURL: srv.URL, IngressEndpointURL: ingress}
					if trtc != nil {
						g.Transport = trtc
					}
					switch mode {
					case "livekit":
						g.Transport = &sdk.LiveKitTransportConfig{URL: "wss://rtc.example", Token: "token"}
					case "agora":
						g.Transport = &sdk.AgoraTransportConfig{ChannelName: "room", UID: 1, Token: "token"}
					}
					session = sdk.NewSpectrumSession(g)
				}
				if err := session.Init(ctx); err != nil {
					t.Fatal(err)
				}
				if got := lookups.Load(); got != int32(v-2) {
					t.Fatalf("v%d Init: %d detail requests", v, got)
				}
				if _, err := session.Start(ctx); err != nil {
					t.Fatal(err)
				}
				defer session.Close()
				sessions = append(sessions, session)
				receive(packet{v, 1, ""})
			}
			for round := 0; round < 2; round++ {
				for i, s := range sessions {
					v := i + 2
					id, err := s.SendAudio([]byte{1, 0}, true)
					if err != nil {
						t.Fatal(err)
					}
					if v == 3 {
						receive(packet{3, 10, id})
					}
					receive(packet{v, 3, id})
					if mode == "websocket" {
						select {
						case raw := <-output:
							if !bytes.Equal(raw, frame) {
								t.Fatal("raw frame changed")
							}
						case <-ctx.Done():
							t.Fatal(ctx.Err())
						}
					}
					if _, err := s.Interrupt(); err != nil {
						t.Fatal(err)
					}
					receive(packet{v, int32(9 - v), id})
				}
			}
			if lookups.Load() != int32(len(sessions)-1) {
				t.Fatal("unexpected avatar detail request")
			}
		})
	}
}

func TestPublicModelAPI(t *testing.T) {
	var region sdk.SessionOption = func(c *sdk.SessionConfig) { c.Region = "us-west" }
	legacy := sdk.NewAvatarSession([]sdk.SessionOption{nil, region}...)
	prism := sdk.NewPrismSession(region)
	spectrum := sdk.NewSpectrumSession(sdk.SpectrumSessionConfig{Region: "us-west"})
	if got := prism.Config().IngressEndpointURL; got != legacy.Config().IngressEndpointURL || !strings.HasSuffix(got, "/v2/driveningress") {
		t.Fatalf("Prism endpoint = %q", got)
	}
	if !strings.HasSuffix(spectrum.Config().IngressEndpointURL, "/v3/driveningress") {
		t.Fatal("expected Spectrum V3 endpoint")
	}
	for _, name := range []string{"GetAvatarDetail", "UserSpeakStart", "UserSpeakEnd", "BeginReply", "SetExpression"} {
		if _, ok := reflect.TypeOf(prism).MethodByName(name); ok {
			t.Errorf("Prism unexpectedly has %s", name)
		}
		if _, ok := reflect.TypeOf(spectrum).MethodByName(name); ok != (name != "SetExpression") {
			t.Errorf("unexpected Spectrum method set for %s", name)
		}
	}
}
