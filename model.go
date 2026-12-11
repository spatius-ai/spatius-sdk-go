package spatiussdkgo

import (
	"fmt"

	message "github.com/spatius-ai/spatius-sdk-go/proto/generated/spectrum"
)

// Model selects the wire protocol for a session.
type Model string

const (
	ModelPrism    Model = "prism"
	ModelSpectrum Model = "spectrum"
)

type modelConfig struct {
	Model     Model
	Transport TransportConfig
}

func (g Model) validate() error {
	if g != ModelPrism && g != ModelSpectrum {
		return fmt.Errorf("unknown avatar model %q", g)
	}
	return nil
}

func (s *sessionCore) validatedTransport() (*message.TransportConfig, error) {
	if err := s.modelConfig.Model.validate(); err != nil {
		return nil, err
	}
	if s.modelConfig.Model == ModelSpectrum {
		switch t := s.modelConfig.Transport.(type) {
		case *LiveKitTransportConfig, *AgoraTransportConfig, *TRTCTransportConfig:
			return t.wireConfig()
		default:
			return nil, fmt.Errorf("Spectrum requires a LiveKit, Agora, or TRTC transport")
		}
	}
	if trtc, ok := s.modelConfig.Transport.(*TRTCTransportConfig); ok {
		if err := trtc.validate(); err != nil {
			return nil, err
		}
		if s.config.LiveKitEgress != nil || s.config.AgoraEgress != nil {
			return nil, fmt.Errorf("TRTC transport cannot be combined with LiveKitEgress or AgoraEgress")
		}
	}
	return nil, nil
}
