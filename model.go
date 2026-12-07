package spatiussdkgo

import "fmt"

// Model selects the wire protocol for a session.
type Model string

const (
	ModelPrism    Model = "prism"
	ModelSpectrum Model = "spectrum"
)

// ModelConfig selects the avatar model and optional output destination.
// An omitted Model selects Prism.
type ModelConfig struct {
	Model     Model
	Transport TransportConfig
}

func (g Model) validate() error {
	if g != ModelPrism && g != ModelSpectrum {
		return fmt.Errorf("unknown avatar model %q", g)
	}
	return nil
}

func (s *AvatarSession) validateModel() error {
	if err := s.modelConfig.Model.validate(); err != nil {
		return err
	}
	if trtc, ok := s.modelConfig.Transport.(*TRTCTransportConfig); ok {
		if err := trtc.validate(); err != nil {
			return err
		}
		if s.config.LiveKitEgress != nil || s.config.AgoraEgress != nil {
			return fmt.Errorf("TRTC transport cannot be combined with LiveKitEgress or AgoraEgress")
		}
	} else if s.modelConfig.Model == ModelPrism && s.modelConfig.Transport != nil {
		return fmt.Errorf("transport requires Spectrum model")
	}
	if s.modelConfig.Model == ModelSpectrum && (s.config.LiveKitEgress != nil || s.config.AgoraEgress != nil) {
		return fmt.Errorf("LiveKitEgress and AgoraEgress require Prism model")
	}
	return nil
}

func (s *AvatarSession) requireSpectrum(operation string) error {
	if s == nil || s.modelConfig.Model != ModelSpectrum {
		return fmt.Errorf("%s requires Spectrum model", operation)
	}
	return nil
}
