package spatiussdkgo

import (
	"encoding/json"
	"fmt"
	"strings"
)

// AvatarSDKErrorCode represents stable error codes surfaced by the SDK.
type AvatarSDKErrorCode string

const (
	ErrorCodeAppIDMismatch           AvatarSDKErrorCode = "appIDMismatch"
	ErrorCodeBillingRequired         AvatarSDKErrorCode = "billingRequired"
	ErrorCodeCreditsExhausted        AvatarSDKErrorCode = "creditsExhausted"
	ErrorCodeSessionDurationExceeded AvatarSDKErrorCode = "sessionDurationExceeded"
	ErrorCodeUnsupportedSampleRate   AvatarSDKErrorCode = "unsupportedSampleRate"
	ErrorCodeIdleTimeout             AvatarSDKErrorCode = "idleTimeout"
	ErrorCodeUpstreamError           AvatarSDKErrorCode = "upstreamError"
	ErrorCodeConnectionClosed        AvatarSDKErrorCode = "connectionClosed"
	ErrorCodeAvatarNotFound          AvatarSDKErrorCode = "avatarNotFound"
	ErrorCodeAvatarVersionMismatch   AvatarSDKErrorCode = "avatarVersionMismatch"
	ErrorCodeServerError             AvatarSDKErrorCode = "serverError"
	// ErrorCodeSessionTokenExpired indicates the session token has expired.
	ErrorCodeSessionTokenExpired AvatarSDKErrorCode = "sessionTokenExpired"
	// ErrorCodeSessionTokenInvalid indicates the session token is invalid.
	ErrorCodeSessionTokenInvalid AvatarSDKErrorCode = "sessionTokenInvalid"
	// ErrorCodeAppIDUnrecognized indicates the app ID is not recognized.
	ErrorCodeAppIDUnrecognized AvatarSDKErrorCode = "appIDUnrecognized"
	// ErrorCodeInvalidRequest indicates the request payload is invalid.
	ErrorCodeInvalidRequest AvatarSDKErrorCode = "invalidRequest"
	// ErrorCodeInvalidEgressConfig indicates the egress configuration is invalid.
	ErrorCodeInvalidEgressConfig AvatarSDKErrorCode = "invalidEgressConfig"
	// ErrorCodeEgressUnavailable indicates the egress service is unavailable.
	ErrorCodeEgressUnavailable AvatarSDKErrorCode = "egressUnavailable"
	// ErrorCodeProtocolError indicates the websocket protocol exchange was invalid.
	ErrorCodeProtocolError AvatarSDKErrorCode = "protocolError"
	// ErrorCodeConnectionFailed indicates a connection attempt failed or timed out.
	ErrorCodeConnectionFailed AvatarSDKErrorCode = "connectionFailed"
	// ErrorCodeUnknown indicates an unknown error.
	ErrorCodeUnknown AvatarSDKErrorCode = "unknown"
)

// AvatarSDKError is an SDK error with a stable error code.
type AvatarSDKError struct {
	Code         AvatarSDKErrorCode
	Message      string
	Phase        string
	ServerCode   string
	ConnectionID string
	ReqID        string
}

// SpectrumError includes V3 transport diagnostics and unwraps to the common SDK error.
type SpectrumError struct {
	*AvatarSDKError
	HTTPStatus   int
	ServerDetail string
	CloseCode    int
	CloseReason  string
}

func (e *SpectrumError) Unwrap() error { return e.AvatarSDKError }

// Error implements the error interface.
func (e *AvatarSDKError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// NewAvatarSDKError creates a new AvatarSDKError.
func NewAvatarSDKError(code AvatarSDKErrorCode, message string) *AvatarSDKError {
	return &AvatarSDKError{
		Code:    code,
		Message: message,
	}
}

// mapWSConnectErrorToCode maps websocket HTTP upgrade failures to stable SDK error codes.
// - 401 -> sessionTokenExpired
// - 400 -> sessionTokenInvalid
// - 404 -> appIDUnrecognized
func mapWSConnectErrorToCode(statusCode int) *AvatarSDKErrorCode {
	switch statusCode {
	case 401:
		code := ErrorCodeSessionTokenExpired
		return &code
	case 400:
		code := ErrorCodeSessionTokenInvalid
		return &code
	case 404:
		code := ErrorCodeAppIDUnrecognized
		return &code
	default:
		return nil
	}
}

func classifySpectrumServerErrorCode(serverCode string, detail string) AvatarSDKErrorCode {
	detailText := normalizeErrorText(serverCode, detail)

	switch serverCode {
	case "4001":
		return ErrorCodeCreditsExhausted
	case "4002":
		return ErrorCodeSessionDurationExceeded
	case "4012":
		return ErrorCodeAvatarVersionMismatch
	case "3", "INVALID_ARGUMENT":
		if strings.Contains(detailText, "livekit") || strings.Contains(detailText, "agora") || strings.Contains(detailText, "trtc") || strings.Contains(detailText, "egress") {
			return ErrorCodeInvalidEgressConfig
		}
		return ErrorCodeInvalidRequest
	case "14", "UNAVAILABLE":
		return ErrorCodeEgressUnavailable
	case "16", "UNAUTHENTICATED":
		return ErrorCodeInvalidEgressConfig
	}

	switch {
	case strings.Contains(detailText, "credits exhausted"):
		return ErrorCodeCreditsExhausted
	case strings.Contains(detailText, "session time limit reached"), strings.Contains(detailText, "maximum session duration"):
		return ErrorCodeSessionDurationExceeded
	case strings.Contains(detailText, "session denied"):
		return ErrorCodeBillingRequired
	case strings.Contains(detailText, "invalid session token"), strings.Contains(detailText, "empty token"):
		return ErrorCodeSessionTokenInvalid
	case strings.Contains(detailText, "token is expired"), strings.Contains(detailText, "session token expired"):
		return ErrorCodeSessionTokenExpired
	case strings.Contains(detailText, "app id mismatch"):
		return ErrorCodeAppIDMismatch
	case strings.Contains(detailText, "app id unrecognized"), strings.Contains(detailText, "appidunrecognized"):
		return ErrorCodeAppIDUnrecognized
	case strings.Contains(detailText, "avatar not found"):
		return ErrorCodeAvatarNotFound
	case strings.Contains(detailText, "unsupported sample rate"):
		return ErrorCodeUnsupportedSampleRate
	case strings.Contains(detailText, "livekit silence timeout"), strings.Contains(detailText, "no audio input for"):
		return ErrorCodeIdleTimeout
	case strings.Contains(detailText, "driven server returned non-200 status code"), strings.Contains(detailText, "driven server request failed"):
		return ErrorCodeUpstreamError
	case strings.Contains(detailText, "expected clientconfiguresession message"), strings.Contains(detailText, "unexpected message type"), strings.Contains(detailText, "failed to unmarshal initial message"), strings.Contains(detailText, "clientconfiguresession message is nil"):
		return ErrorCodeProtocolError
	}

	if strings.Contains(detailText, "livekit_egress") || strings.Contains(detailText, "agora_egress") || strings.Contains(detailText, "trtc_egress") {
		return ErrorCodeInvalidEgressConfig
	}
	if strings.Contains(detailText, "missing livekit credentials") ||
		strings.Contains(detailText, "provide api_token or both api_key and api_secret") ||
		strings.Contains(detailText, "unauthorized") {
		return ErrorCodeInvalidEgressConfig
	}
	if strings.Contains(detailText, "egress client is not configured on server") ||
		strings.Contains(detailText, "failed to create egress connection") {
		return ErrorCodeEgressUnavailable
	}

	return ErrorCodeUnknown
}

func classifyServerErrorCode(serverCode string, detail string) AvatarSDKErrorCode {
	detailText := normalizeErrorText(serverCode, detail)

	switch serverCode {
	case "4012":
		return ErrorCodeAvatarVersionMismatch
	case "3", "400":
		if strings.Contains(detailText, "livekit") || strings.Contains(detailText, "agora") || strings.Contains(detailText, "trtc") || strings.Contains(detailText, "egress") {
			return ErrorCodeInvalidEgressConfig
		}
		return ErrorCodeInvalidRequest
	case "14":
		return ErrorCodeEgressUnavailable
	case "16":
		return ErrorCodeInvalidEgressConfig
	}

	if strings.Contains(detailText, "livekit_egress") || strings.Contains(detailText, "agora_egress") || strings.Contains(detailText, "trtc_egress") {
		return ErrorCodeInvalidEgressConfig
	}
	if strings.Contains(detailText, "missing livekit credentials") ||
		strings.Contains(detailText, "provide api_token or both api_key and api_secret") ||
		strings.Contains(detailText, "unauthorized") {
		return ErrorCodeInvalidEgressConfig
	}
	if strings.Contains(detailText, "egress client is not configured on server") ||
		strings.Contains(detailText, "failed to create egress connection") {
		return ErrorCodeEgressUnavailable
	}

	return ErrorCodeUnknown
}

func newServerAvatarSDKError(phase string, serverCode int32, detail string, connectionID string, reqID string) *AvatarSDKError {
	code := classifyServerErrorCode(fmt.Sprintf("%d", serverCode), detail)
	if code == ErrorCodeUnknown {
		code = ErrorCodeUnknown
	}

	return &AvatarSDKError{
		Code:         code,
		Message:      detail,
		Phase:        phase,
		ServerCode:   fmt.Sprintf("%d", serverCode),
		ConnectionID: connectionID,
		ReqID:        reqID,
	}
}

func newSpectrumServerError(phase string, serverCode int32, detail string, connectionID string, reqID string) *SpectrumError {
	code := classifySpectrumServerErrorCode(fmt.Sprintf("%d", serverCode), detail)
	if code == ErrorCodeUnknown {
		code = ErrorCodeServerError
	}

	return &SpectrumError{AvatarSDKError: &AvatarSDKError{
		Code:         code,
		Message:      detail,
		Phase:        phase,
		ServerCode:   fmt.Sprintf("%d", serverCode),
		ConnectionID: connectionID,
		ReqID:        reqID,
	}, ServerDetail: detail}
}

// wsUpgradeError recognizes both a JSON API error and a plain HTTP rejection.
func wsUpgradeError(status int, body []byte) *SpectrumError {
	var payload struct {
		Code    json.RawMessage
		Message string
		Detail  string
		Title   string
		Errors  []struct {
			Code          json.RawMessage
			Title, Detail string
		}
	}
	detail := strings.TrimSpace(string(body))
	serverCode := ""
	if json.Unmarshal(body, &payload) == nil {
		if len(payload.Errors) > 0 {
			payload.Code = payload.Errors[0].Code
			payload.Title = payload.Errors[0].Title
			payload.Detail = payload.Errors[0].Detail
		}
		serverCode = strings.Trim(string(payload.Code), `"`)
		detail = payload.Detail
		if detail == "" {
			detail = payload.Message
		}
		if detail == "" {
			detail = payload.Title
		}
	}
	code := classifySpectrumServerErrorCode(serverCode, detail)
	if code == ErrorCodeUnknown {
		if mapped := mapWSConnectErrorToCode(status); mapped != nil {
			code = *mapped
		} else if status == 402 {
			code = ErrorCodeBillingRequired
		} else if status >= 500 {
			code = ErrorCodeServerError
		} else {
			code = ErrorCodeInvalidRequest
		}
	}
	return &SpectrumError{AvatarSDKError: &AvatarSDKError{Code: code, Phase: "websocket_connect", ServerCode: serverCode, Message: fmt.Sprintf("WebSocket connection rejected (HTTP %d): %s", status, detail)}, HTTPStatus: status, ServerDetail: detail}
}

func normalizeErrorText(values ...string) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(strings.ToLower(value))
		if trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, " | ")
}
