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

// TransportConfig selects one V3 motion destination.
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
