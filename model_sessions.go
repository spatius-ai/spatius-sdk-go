package spatiussdkgo

import (
	"context"
	"time"
)

// PrismSession streams audio using the Prism V2 protocol.
type PrismSession struct{ sessionCore }

// AvatarSession is the original name for PrismSession.
//
// Deprecated: Use PrismSession. AvatarSession will be removed in v2.0.0.
type AvatarSession = PrismSession

// PrismSessionConfig is the configuration used by Prism's functional options.
// Its layout is identical to the v1.1.0 SessionConfig.
type PrismSessionConfig = SessionConfig

// PrismSessionOption configures a Prism session. All SessionOption values,
// including custom functions converted to SessionOption, implement it.
type PrismSessionOption interface {
	applyPrism(*SessionConfig, *modelConfig)
}

func (o SessionOption) applyPrism(cfg *SessionConfig, _ *modelConfig) {
	if o != nil {
		o(cfg)
	}
}

func (c *TRTCTransportConfig) applyPrism(_ *SessionConfig, model *modelConfig) {
	model.Transport = c
}

// WithTRTCEgress publishes Prism output to a TRTC room instead of the WebSocket.
func WithTRTCEgress(c *TRTCTransportConfig) PrismSessionOption { return c }

// NewPrismSession constructs a Prism V2 session.
// Configure LiveKit, Agora, or TRTC egress. Omitting egress selects deprecated
// WebSocket animation output, which will be removed in v2.0.0.
func NewPrismSession(opts ...PrismSessionOption) *PrismSession {
	cfg := defaultSessionConfig()
	m := modelConfig{Model: ModelPrism}
	for _, opt := range opts {
		if opt != nil {
			opt.applyPrism(cfg, &m)
		}
	}
	return &PrismSession{newSessionCore(m, cfg)}
}

// NewAvatarSession constructs a Prism V2 session using the v1.1.0 options.
//
// Deprecated: Use NewPrismSession. NewAvatarSession will be removed in v2.0.0.
func NewAvatarSession(opts ...SessionOption) *AvatarSession {
	cfg := defaultSessionConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return &PrismSession{newSessionCore(modelConfig{Model: ModelPrism}, cfg)}
}

// Keep the nil-receiver behavior of the v1.1.0 lifecycle methods.
func (s *PrismSession) core() *sessionCore {
	if s == nil {
		return nil
	}
	return &s.sessionCore
}

// Init resolves the region and obtains the Prism session token.
func (s *PrismSession) Init(ctx context.Context) error { return s.core().Init(ctx) }

// Start connects to Prism and returns the server's connection ID.
func (s *PrismSession) Start(ctx context.Context) (string, error) { return s.core().Start(ctx) }

// Close closes the connection and releases session resources.
func (s *PrismSession) Close() error { return s.core().Close() }

// SpectrumSession streams audio using the Spectrum V3 protocol.
type SpectrumSession struct{ *sessionCore }

// SpectrumSessionConfig configures a Spectrum V3 session. Zero SampleRate,
// AudioFormat, Region and ExpireAt use the SDK defaults.
type SpectrumSessionConfig struct {
	AvatarID           string
	APIKey             string
	AppID              string
	UseQueryAuth       bool
	ExpireAt           time.Time
	SampleRate         int
	Bitrate            int
	AudioFormat        AudioFormat
	OggOpusEncoder     *OggOpusEncoderConfig
	OnEncodedAudio     func(string, []byte)
	OnError            func(error)
	OnClose            func()
	Region             string
	ConsoleEndpointURL string
	IngressEndpointURL string
	// Transport is required for motion output. Init and Start reject missing
	// or invalid LiveKit, Agora, or TRTC destinations before connecting.
	Transport   TransportConfig
	ExtraParams map[string]string
}

// NewSpectrumSession constructs a Spectrum V3 session. Init also loads the
// avatar's available emotions and default emotion.
func NewSpectrumSession(c SpectrumSessionConfig) *SpectrumSession {
	cfg := defaultSessionConfig()
	cfg.AvatarID, cfg.APIKey, cfg.AppID = c.AvatarID, c.APIKey, c.AppID
	cfg.UseQueryAuth, cfg.ExpireAt = c.UseQueryAuth, c.ExpireAt
	if c.SampleRate != 0 {
		cfg.SampleRate = c.SampleRate
	}
	if c.AudioFormat != "" {
		cfg.AudioFormat = c.AudioFormat
	}
	cfg.Bitrate, cfg.OggOpusEncoder, cfg.OnEncodedAudio = c.Bitrate, c.OggOpusEncoder, c.OnEncodedAudio
	WithOnError(c.OnError)(cfg)
	WithOnClose(c.OnClose)(cfg)
	cfg.Region, cfg.ConsoleEndpointURL, cfg.IngressEndpointURL = c.Region, c.ConsoleEndpointURL, c.IngressEndpointURL
	cfg.ExtraParams = c.ExtraParams
	core := newSessionCore(modelConfig{Model: ModelSpectrum, Transport: c.Transport}, cfg)
	return &SpectrumSession{&core}
}

// Config returns a copy of the effective Spectrum configuration.
func (s *SpectrumSession) Config() SpectrumSessionConfig {
	if s == nil || s.sessionCore == nil || s.config == nil {
		return SpectrumSessionConfig{}
	}
	c := s.config
	return SpectrumSessionConfig{
		AvatarID: c.AvatarID, APIKey: c.APIKey, AppID: c.AppID, UseQueryAuth: c.UseQueryAuth, ExpireAt: c.ExpireAt,
		SampleRate: c.SampleRate, Bitrate: c.Bitrate, AudioFormat: c.AudioFormat, OggOpusEncoder: c.OggOpusEncoder,
		OnEncodedAudio: c.OnEncodedAudio, OnError: c.OnError, OnClose: c.OnClose,
		Region: c.Region, ConsoleEndpointURL: c.ConsoleEndpointURL, IngressEndpointURL: c.IngressEndpointURL,
		Transport: s.modelConfig.Transport, ExtraParams: c.ExtraParams,
	}
}
