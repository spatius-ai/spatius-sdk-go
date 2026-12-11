package spatiussdkgo

import "fmt"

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

func (s *sessionCore) validateModel() error {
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
	}
	return nil
}
