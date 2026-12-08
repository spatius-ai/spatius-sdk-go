package spatiussdkgo

import (
	"errors"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	message "github.com/spatius-ai/spatius-sdk-go/proto/generated/spectrum"
)

// TransportConfig selects a motion destination. TRTC is available for both models;
// the other transport configs require Spectrum.
type TransportConfig interface {
	wireConfig() (*message.TransportConfig, error)
}

// WebSocketTransportConfig delivers motion to the TransportFrames callback.
type WebSocketTransportConfig struct{}

func (*WebSocketTransportConfig) wireConfig() (*message.TransportConfig, error) {
	return &message.TransportConfig{Destination: &message.TransportConfig_Websocket{Websocket: &message.WebSocketTransportConfig{}}}, nil
}

// LiveKitTransportConfig publishes to the room and publisher identity in Token.
type LiveKitTransportConfig struct {
	URL             string
	Token           string
	IdleTimeout     int32
	AgentIdentity   string
	ExtraAttributes map[string]string
}

func (c *LiveKitTransportConfig) wireConfig() (*message.TransportConfig, error) {
	if c == nil || c.Token == "" || c.IdleTimeout < 0 {
		return nil, errors.New("LiveKit transport requires a token and nonnegative idle timeout")
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Hostname() == "" || strings.IndexFunc(c.URL, unicode.IsSpace) >= 0 ||
		!slices.Contains([]string{"ws", "wss", "http", "https"}, u.Scheme) {
		return nil, errors.New("LiveKit transport requires an absolute ws, wss, http or https URL")
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return nil, errors.New("invalid LiveKit URL port")
		}
	}
	livekit := &message.LiveKitTransportConfig{
		Url: c.URL, Token: c.Token, IdleTimeout: c.IdleTimeout,
		AgentIdentity: c.AgentIdentity, ExtraAttributes: maps.Clone(c.ExtraAttributes),
	}
	return &message.TransportConfig{Destination: &message.TransportConfig_Livekit{Livekit: livekit}}, nil
}

// AgoraTransportConfig publishes to ChannelName using the nonzero UID authorized by Token.
type AgoraTransportConfig struct {
	ChannelName string
	Token       string
	UID         uint32
}

func (c *AgoraTransportConfig) wireConfig() (*message.TransportConfig, error) {
	if c == nil || c.ChannelName == "" || c.Token == "" || c.UID == 0 {
		return nil, errors.New("Agora transport requires a channel, token and nonzero UID")
	}
	agora := &message.AgoraTransportConfig{ChannelName: c.ChannelName, Token: c.Token, Uid: c.UID}
	return &message.TransportConfig{Destination: &message.TransportConfig_Agora{Agora: agora}}, nil
}

// TRTC roles and scenes use the public TRTC SDK values.
const (
	TRTCRoleAnchor         int32 = 20
	TRTCRoleAudience       int32 = 21
	TRTCSceneVideoCall     int32 = 0
	TRTCSceneLive          int32 = 1
	TRTCSceneAudioCall     int32 = 2
	TRTCSceneVoiceChatRoom int32 = 3
)

// TRTCTransportConfig publishes to a TRTC room with either Prism or Spectrum.
// SDKAppID, UserID, UserSig and exactly one of RoomID or StrRoomID are required.
// Nil Role and Scene leave the choice to the backend. All supplied options are
// sent to the backend, which is responsible for rejecting unsupported options.
type TRTCTransportConfig struct {
	SDKAppID           uint32
	UserID             string
	UserSig            string `json:"-"`
	RoomID             uint32
	StrRoomID          string
	Role               *int32
	StreamID           string
	UserDefineRecordID string
	PrivateMapKey      string `json:"-"`
	BusinessInfo       string `json:"-"`
	Scene              *int32
}

func (TRTCTransportConfig) String() string     { return "TRTCTransportConfig{[redacted]}" }
func (c TRTCTransportConfig) GoString() string { return c.String() }

func (c *TRTCTransportConfig) validate() error {
	if c == nil || c.SDKAppID == 0 || strings.TrimSpace(c.UserID) == "" || strings.TrimSpace(c.UserSig) == "" {
		return errors.New("TRTC transport requires a nonzero SDKAppID, UserID and UserSig")
	}
	if (c.RoomID != 0) == (c.StrRoomID != "") {
		return errors.New("TRTC transport requires exactly one of RoomID or StrRoomID")
	}
	if c.Role != nil && *c.Role != TRTCRoleAnchor && *c.Role != TRTCRoleAudience {
		return errors.New("TRTC role must be anchor (20) or audience (21)")
	}
	if c.Scene != nil && (*c.Scene < TRTCSceneVideoCall || *c.Scene > TRTCSceneVoiceChatRoom) {
		return errors.New("TRTC scene must be in the range 0..3")
	}
	return nil
}

func (c *TRTCTransportConfig) wireConfig() (*message.TransportConfig, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	trtc := &message.TRTCTransportConfig{
		SdkAppId: c.SDKAppID, UserId: c.UserID, UserSig: c.UserSig,
		RoomId: c.RoomID, StrRoomId: c.StrRoomID, Role: c.Role, Scene: c.Scene,
		StreamId: c.StreamID, UserDefineRecordId: c.UserDefineRecordID,
		PrivateMapKey: c.PrivateMapKey, BusinessInfo: c.BusinessInfo,
	}
	return &message.TransportConfig{Destination: &message.TransportConfig_Trtc{Trtc: trtc}}, nil
}

// Server errors reach callbacks and span events. Drop a diagnostic that echoes
// credentials or private metadata rather than risk partially redacting it.
func (s *AvatarSession) redactTRTCDetail(detail string) string {
	if c, ok := s.modelConfig.Transport.(*TRTCTransportConfig); ok && c != nil {
		for _, sensitive := range []string{c.UserSig, c.PrivateMapKey, c.BusinessInfo} {
			if sensitive != "" && strings.Contains(detail, sensitive) {
				return "TRTC server error (details redacted)"
			}
		}
	}
	return detail
}
