package spatiussdkgo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	message "github.com/spatius-ai/spatius-sdk-go/proto/generated/spectrum"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
)

const (
	sessionTokenPath     = "/session-tokens"
	ingressWebSocketPath = "/websocket"
)

// handshakeTimeout bounds the wait for the server's handshake response
// (ServerConfirmSession or ServerError) after the WebSocket is connected and
// the configuration is sent, so Start cannot hang forever when the server
// accepts the WebSocket but never replies. It is a variable so tests can
// shrink it.
var handshakeTimeout = 10 * time.Second

// requestTelemetry tracks per-request telemetry state for one req_id.
type requestTelemetry struct {
	span                trace.Span
	startedAt           time.Time
	audioBytes          int64
	firstAnimationAt    time.Time
	animationFrameCount int64
}

// AvatarSession represents an active avatar session configured via SessionOptions.
type AvatarSession struct {
	modelConfig   ModelConfig
	turnMu        sync.Mutex
	detailMu      sync.Mutex
	detail        *AvatarDetail
	detailLoading chan struct{}
	config        *SessionConfig
	sessionToken  string
	conn          *websocket.Conn
	turnPhase     turnPhase
	lastReqID     string // tracks the most recent request ID for interrupt
	connectionID  string
	audioEncoder  *OggOpusStreamEncoder

	telemetryMu              sync.Mutex
	requestTelemetry         map[string]*requestTelemetry
	sessionStartedAt         time.Time
	sessionTelemetryFinished bool
}

// NewAvatarSession creates a new AvatarSession using the provided SessionOptions.
func NewAvatarSession(opts ...SessionOption) *AvatarSession {
	return NewAvatarSessionForModel(ModelConfig{}, opts...)
}

// NewAvatarSessionForModel fixes the protocol for the lifetime of the session.
// Invalid settings are reported by Init or Start before network I/O.
func NewAvatarSessionForModel(modelConfig ModelConfig, opts ...SessionOption) *AvatarSession {
	cfg := defaultSessionConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	if modelConfig.Model == "" {
		modelConfig.Model = ModelPrism
	}
	cfg.applyEndpointDefaults(modelConfig.Model)
	if cfg.ExpireAt.IsZero() {
		// Default session-token lifetime applied when the caller does not set
		// WithExpireAt.
		cfg.ExpireAt = time.Now().Add(DefaultSessionTokenTTL)
	}
	return &AvatarSession{config: cfg, modelConfig: modelConfig}
}

// Config returns a copy of the session configuration.
func (s *AvatarSession) Config() SessionConfig {
	if s == nil || s.config == nil {
		return SessionConfig{}
	}
	return *s.config
}

// Init obtains a session token and caches metadata for the configured avatar.
// It first resolves the ingress region (when set to "auto") via the global
// bootstrap API and composes the endpoint URLs from the result.
func (s *AvatarSession) Init(ctx context.Context) error {
	if s == nil {
		return errors.New("init avatar session: session is nil")
	}
	if s.config == nil {
		return errors.New("init avatar session: session config is nil")
	}

	if err := s.validateModel(); err != nil {
		return err
	}
	startedAt := time.Now()
	regionCacheHit := s.ensureRegionResolved(ctx)
	setResourceContext(s.config.AppID, s.config.Region)

	span := startSpan("avatar.session.init", s.telemetryTraceAttributes())
	tokenCacheHit, err := s.init(ctx)
	s.finishInitTelemetry(span, startedAt, regionCacheHit, tokenCacheHit, err)
	return err
}

// finishInitTelemetry records the avatar.session.init.duration histogram and
// ends the init span, tagging both with region_cache_hit / token_cache_hit
// when applicable so warm vs cold dispatches are distinguishable without
// relying on near-zero durations alone.
func (s *AvatarSession) finishInitTelemetry(span trace.Span, startedAt time.Time, regionCacheHit, tokenCacheHit *bool, err error) {
	spanAttributes := map[string]any{"region": s.config.Region}
	metricAttributes := s.telemetryMetricAttributes(boolPtr(err == nil))
	if regionCacheHit != nil {
		spanAttributes["region_cache_hit"] = *regionCacheHit
		metricAttributes["region_cache_hit"] = *regionCacheHit
	}
	if tokenCacheHit != nil {
		spanAttributes["token_cache_hit"] = *tokenCacheHit
		metricAttributes["token_cache_hit"] = *tokenCacheHit
	}
	recordMetric("avatar.session.init.duration",
		float64(time.Since(startedAt).Milliseconds()), metricAttributes)
	finishSpan(span, spanAttributes, err)
}

// init exchanges configuration credentials for a session token from the
// console API, reusing a token prefetched by Prewarm when one is cached. The
// returned indicator is true when the token came from the warm cache, false
// when it was fetched, and nil when token acquisition failed.
func (s *AvatarSession) init(ctx context.Context) (*bool, error) {
	cfg := s.config
	if cfg.APIKey == "" {
		return nil, errors.New("init avatar session: missing API key")
	}
	if cfg.ConsoleEndpointURL == "" {
		return nil, errors.New("init avatar session: missing console endpoint URL")
	}
	if cfg.ExpireAt.IsZero() {
		return nil, errors.New("init avatar session: missing expireAt")
	}

	token := cachedSessionTokenFor(cfg.APIKey, cfg.AppID, cfg.ConsoleEndpointURL)
	cacheHit := token != ""
	if !cacheHit {
		var err error
		token, err = fetchSessionToken(ctx, cfg)
		if err != nil {
			return nil, err
		}
	}
	if s.modelConfig.Model == ModelSpectrum && cfg.AvatarID != "" {
		if _, err := s.loadAvatarDetail(ctx, token); err != nil {
			return &cacheHit, err
		}
	}
	s.sessionToken = token
	return &cacheHit, nil
}

// fetchSessionToken exchanges configuration credentials for a session token
// from the console API. Used by AvatarSession.Init and by Prewarm to fetch a
// token ahead of dispatch.
func fetchSessionToken(ctx context.Context, cfg *SessionConfig) (string, error) {
	endpoint := strings.TrimRight(cfg.ConsoleEndpointURL, "/") + sessionTokenPath

	payload := sessionTokenRequest{
		ExpireAt: cfg.ExpireAt.UTC().Unix(),
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("init avatar session: encode request: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, sessionTokenTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("init avatar session: create request: %w", err)
	}
	req.Header.Set("X-Api-Key", cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")

	requestStartedAt := time.Now()
	serverAddress := ""
	if parsed, parseErr := url.Parse(endpoint); parseErr == nil {
		serverAddress = parsed.Hostname()
	}

	resp, err := sharedHTTPClient.Do(req)
	if err != nil {
		recordHTTPClientDuration(sessionTokenPath, http.MethodPost,
			float64(time.Since(requestStartedAt).Milliseconds()), 0, serverAddress)
		return "", fmt.Errorf("init avatar session: request session token: %w", err)
	}
	defer resp.Body.Close() // nolint:errcheck

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		recordHTTPClientDuration(sessionTokenPath, http.MethodPost,
			float64(time.Since(requestStartedAt).Milliseconds()), resp.StatusCode, serverAddress)
		return "", fmt.Errorf("init avatar session: read response: %w", err)
	}
	recordHTTPClientDuration(sessionTokenPath, http.MethodPost,
		float64(time.Since(requestStartedAt).Milliseconds()), resp.StatusCode, serverAddress)

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("init avatar session: request failed with status %d", resp.StatusCode)
	}

	var tokenResp sessionTokenResponse
	if err := json.Unmarshal(respBody, &tokenResp); err != nil {
		return "", fmt.Errorf("init avatar session: decode response: %w", err)
	}
	if len(tokenResp.Errors) > 0 {
		return "", fmt.Errorf("init avatar session: %s", formatSessionTokenError(resp.StatusCode, &tokenResp))
	}
	if tokenResp.SessionToken == "" {
		return "", errors.New("init avatar session: empty session token in response")
	}

	return tokenResp.SessionToken, nil
}

// Start establishes WebSocket connection to the ingress endpoint and performs v3 handshake.
// Returns the connection ID for tracking this session.
func (s *AvatarSession) Start(ctx context.Context) (string, error) {
	if s == nil {
		return "", errors.New("start avatar session: session is nil")
	}
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	span := startSpan("avatar.session.start", s.telemetryTraceAttributes())
	startedAt := time.Now()

	connectionID, err := s.start(ctx, injectTraceContext(span))
	if err != nil {
		recordMetric("avatar.session.start.duration",
			float64(time.Since(startedAt).Milliseconds()),
			s.telemetryMetricAttributes(boolPtr(false)))
		finishSpan(span, nil, err)
		return "", err
	}

	s.sessionStartedAt = time.Now()
	s.sessionTelemetryFinished = false
	recordMetric("avatar.session.start.duration",
		float64(time.Since(startedAt).Milliseconds()),
		s.telemetryMetricAttributes(boolPtr(true)))
	finishSpan(span, map[string]any{"connection_id": connectionID}, nil)
	return connectionID, nil
}

func (s *AvatarSession) start(ctx context.Context, traceContext map[string]string) (string, error) {
	if s == nil {
		return "", errors.New("start avatar session: session is nil")
	}
	if s.config == nil {
		return "", errors.New("start avatar session: session config is nil")
	}
	if err := s.validateModel(); err != nil {
		return "", err
	}
	if s.conn != nil {
		return "", errors.New("start avatar session: session already started")
	}
	if s.sessionToken == "" {
		return "", errors.New("start avatar session: session not initialized")
	}

	cfg := s.config
	if cfg.IngressEndpointURL == "" {
		return "", errors.New("start avatar session: missing ingress endpoint URL")
	}
	if cfg.AvatarID == "" {
		return "", errors.New("start avatar session: missing avatar ID")
	}
	if cfg.AppID == "" {
		return "", errors.New("start avatar session: missing app ID")
	}

	var transport *message.TransportConfig
	var err error
	if s.modelConfig.Model == ModelSpectrum && s.modelConfig.Transport != nil {
		transport, err = s.modelConfig.Transport.wireConfig()
		if err != nil {
			return "", err
		}
	}
	if s.modelConfig.Model == ModelSpectrum && cfg.AudioFormat != "" && cfg.AudioFormat != AudioFormatPCMS16LE && cfg.AudioFormat != AudioFormatOggOpus {
		return "", errors.New("unsupported audio format")
	}
	u, err := url.Parse(cfg.IngressEndpointURL)
	if err != nil {
		return "", fmt.Errorf("start avatar session: parse ingress endpoint: %w", err)
	}
	u = u.JoinPath(ingressWebSocketPath)

	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
		// already websocket scheme
	case "":
		return "", errors.New("start avatar session: ingress endpoint scheme missing")
	default:
		return "", fmt.Errorf("start avatar session: unsupported scheme %q", u.Scheme)
	}

	q := u.Query()
	q.Set("id", cfg.AvatarID)

	// v3 auth: mobile uses headers; web uses query params.
	headers := http.Header{}
	if cfg.UseQueryAuth {
		q.Set("appId", cfg.AppID)
		q.Set("sessionKey", s.sessionToken)
	} else {
		headers.Set("X-App-ID", cfg.AppID)
		headers.Set("X-Session-Key", s.sessionToken)
	}

	u.RawQuery = q.Encode()

	conn, resp, err := websocketDialer.DialContext(ctx, u.String(), headers)
	if err != nil {
		if resp != nil {
			var body []byte
			if resp.Body != nil {
				defer resp.Body.Close()
				body, _ = io.ReadAll(io.LimitReader(resp.Body, 4096))
			}
			if s.modelConfig.Model == ModelPrism {
				if code := mapWSConnectErrorToCode(resp.StatusCode); code != nil {
					return "", NewAvatarSDKError(*code, fmt.Sprintf("WebSocket auth failed (HTTP %d)", resp.StatusCode))
				}
				if len(body) > 0 {
					return "", fmt.Errorf("start avatar session: dial websocket failed with code %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
				}
				return "", fmt.Errorf("start avatar session: dial websocket: %w", err)
			}
			return "", wsUpgradeError(resp.StatusCode, body)
		}
		if s.modelConfig.Model == ModelPrism {
			return "", fmt.Errorf("start avatar session: dial websocket: %w", err)
		}
		return "", &AvatarSDKError{Code: ErrorCodeConnectionFailed, Phase: "websocket_connect", Message: fmt.Sprintf("failed to connect to websocket: %v", err)}
	}

	s.conn = conn

	// v3 handshake:
	// 1) client sends ClientConfigureSession
	// 2) server responds with ServerConfirmSession (connection_id) OR ServerError
	if err := s.sendClientConfigureSession(transport, traceContext); err != nil {
		_ = conn.Close()
		s.conn = nil
		return "", err
	}

	connectionID, err := s.awaitServerConfirmSession(ctx)
	if err != nil {
		_ = conn.Close()
		s.conn = nil
		return "", err
	}

	s.connectionID = connectionID

	// Start read loop in background
	go s.readLoop(ctx, conn)

	return connectionID, nil
}

// sendClientConfigureSession sends the configuration for the selected protocol.
func (s *AvatarSession) sendClientConfigureSession(transport *message.TransportConfig, traceContext map[string]string) error {
	if s.modelConfig.Model == ModelPrism {
		return s.sendPrismConfigureSession()
	}
	if s.conn == nil {
		return errors.New("websocket connection is not established")
	}

	clientConfig := &message.ClientConfigureSession{
		AudioSampleRate: int32(s.config.SampleRate), AudioFormat: protoAudioFormat(s.config.AudioFormat),
		Transport: transport, ExtraParams: s.config.ExtraParams,
	}
	if traceContext["traceparent"] != "" || traceContext["tracestate"] != "" {
		clientConfig.TraceContext = &message.TraceContext{Traceparent: traceContext["traceparent"], Tracestate: traceContext["tracestate"]}
	}
	msg := &message.Message{
		Type: message.MessageType_MESSAGE_CLIENT_CONFIGURE_SESSION,
		Data: &message.Message_ClientConfigureSession{
			ClientConfigureSession: clientConfig,
		},
	}

	if err := s.writeMessage(msg); err != nil {
		return fmt.Errorf("start avatar session: send configure session message: %w", err)
	}

	return nil
}

// awaitServerConfirmSession waits for the server's handshake response.
func (s *AvatarSession) awaitServerConfirmSession(ctx context.Context) (string, error) {
	if s.conn == nil {
		return "", errors.New("websocket connection is not established")
	}

	// Bound the wait with handshakeTimeout so Start cannot hang forever when
	// the server accepts the WebSocket but never replies; an earlier caller
	// deadline still wins.
	deadline := time.Now().Add(handshakeTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := s.conn.SetReadDeadline(deadline); err != nil {
		return "", fmt.Errorf("start avatar session: set read deadline: %w", err)
	}
	defer s.conn.SetReadDeadline(time.Time{}) // nolint:errcheck

	messageType, payload, err := s.conn.ReadMessage()
	if err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return "", &AvatarSDKError{
				Code:  ErrorCodeConnectionFailed,
				Phase: "websocket_handshake",
				Message: fmt.Sprintf(
					"failed during websocket handshake: timed out waiting for server response after %gs",
					handshakeTimeout.Seconds(),
				),
			}
		}
		return "", fmt.Errorf("start avatar session: failed during websocket handshake: %w", err)
	}

	if messageType != websocket.BinaryMessage {
		return "", NewAvatarSDKError(
			ErrorCodeProtocolError,
			"failed during websocket handshake: expected binary protobuf message",
		)
	}

	if s.modelConfig.Model == ModelPrism {
		return s.decodePrismConfirm(payload)
	}
	var envelope message.Message
	if err := proto.Unmarshal(payload, &envelope); err != nil {
		return "", NewAvatarSDKError(
			ErrorCodeProtocolError,
			fmt.Sprintf("failed during websocket handshake: invalid protobuf payload: %v", err),
		)
	}

	switch envelope.GetType() {
	case message.MessageType_MESSAGE_SERVER_CONFIRM_SESSION:
		confirm := envelope.GetServerConfirmSession()
		if confirm == nil || confirm.GetConnectionId() == "" {
			return "", NewAvatarSDKError(
				ErrorCodeProtocolError,
				"handshake succeeded but server_confirm_session.connection_id is empty",
			)
		}
		return confirm.GetConnectionId(), nil

	case message.MessageType_MESSAGE_SERVER_ERROR:
		serverErr := envelope.GetServerError()
		if serverErr == nil {
			return "", NewAvatarSDKError(ErrorCodeProtocolError, "server error during handshake: missing payload")
		}
		return "", newSpectrumServerError(
			"websocket_handshake",
			serverErr.GetCode(),
			s.redactRoomSession(serverErr.GetMessage()),
			serverErr.GetConnectionId(),
			serverErr.GetReqId(),
		)

	default:
		return "", fmt.Errorf("start avatar session: unexpected message during handshake: type=%v", envelope.GetType())
	}
}

func (s *AvatarSession) writeMessage(msg proto.Message) error {
	data, err := proto.Marshal(msg)
	if err != nil {
		return err
	}
	return s.conn.WriteMessage(websocket.BinaryMessage, data)
}

// SendAudio sends audio data to the server.
// Each Spectrum reply opens with the avatar's default expression at strength 1 unless
// SetExpression has already opened it. Set end on the final chunk.
func (s *AvatarSession) SendAudio(audio []byte, end bool) (string, error) {
	s.turnMu.Lock()
	reqID, encoded, err := s.sendAudioLocked(audio, end)
	s.turnMu.Unlock()
	if err == nil && len(encoded) > 0 {
		s.notifyEncodedAudio(reqID, encoded)
	}
	return reqID, err
}

func (s *AvatarSession) sendAudioLocked(audio []byte, end bool) (string, []byte, error) {
	var encodedStream []byte
	if s.conn == nil {
		return "", nil, errors.New("send audio: websocket connection is not established")
	}
	if s.turnPhase == turnListening {
		return "", nil, s.turnOrderError("SendAudio", "call UserSpeakEnd() first")
	}
	if s.turnPhase != turnReplying {
		if s.modelConfig.Model == ModelSpectrum {
			d, err := s.GetAvatarDetail(context.Background())
			if err != nil {
				return "", nil, err
			}
			if _, err = s.startReply(d.DefaultEmotion); err != nil {
				return "", nil, err
			}
		} else {
			id, err := GenerateLogID()
			if err != nil {
				return "", nil, err
			}
			s.lastReqID, s.turnPhase = id, turnReplying
		}
	}
	reqID := s.lastReqID
	payload := audio

	useInternalEncoder := s.usesInternalOggOpusEncoder()
	if useInternalEncoder {
		encoder, err := s.getOrCreateAudioEncoder()
		if err != nil {
			return "", nil, fmt.Errorf("send audio: %w", err)
		}

		encodedChunk, err := encoder.Encode(audio, end)
		if err != nil {
			return "", nil, fmt.Errorf("send audio: %w", err)
		}

		payload = encodedChunk.Payload
		encodedStream = encodedChunk.CompletedStream
	}

	if useInternalEncoder && len(payload) == 0 && !end {
		return reqID, nil, nil
	}

	traceContext := s.startRequestTelemetry(reqID)
	var msg proto.Message
	if s.modelConfig.Model == ModelPrism {
		msg = prismAudio(reqID, payload, end, traceContext)
	} else {
		msg = spectrumAudio(reqID, payload, end)
	}
	if err := s.writeMessage(msg); err != nil {
		sendErr := fmt.Errorf("send audio: write message: %w", err)
		s.finishRequestTelemetry(reqID, "send_error", sendErr)
		return "", nil, sendErr
	}

	s.recordAudioSentTelemetry(reqID, int64(len(payload)), end)

	if end {
		s.turnPhase = turnIdle
		s.audioEncoder = nil
	}

	return reqID, encodedStream, nil
}

// Interrupt sends an interrupt signal to stop the current audio processing.
// Returns the latest reply ID, including after its final audio chunk.
func (s *AvatarSession) Interrupt() (string, error) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.conn == nil {
		return "", errors.New("interrupt: websocket connection is not established")
	}

	// Use lastReqID which tracks the most recent request, even after end=true
	reqID := s.lastReqID
	if reqID == "" {
		return "", errors.New("interrupt: no request to interrupt")
	}

	var msg proto.Message
	if s.modelConfig.Model == ModelPrism {
		msg = prismInterrupt(reqID)
	} else {
		msg = &message.Message{
			Type: message.MessageType_MESSAGE_CLIENT_INTERRUPT,
			Data: &message.Message_ClientInterrupt{
				ClientInterrupt: &message.ClientInterrupt{
					ReqId: reqID,
				},
			},
		}

	}
	if err := s.writeMessage(msg); err != nil {
		interruptErr := fmt.Errorf("interrupt: write message: %w", err)
		s.finishRequestTelemetry(reqID, "interrupt_error", interruptErr)
		return "", interruptErr
	}

	s.finishRequestTelemetry(reqID, "interrupted", nil)

	// The next reply opens a new turn.
	s.turnPhase = turnIdle
	s.audioEncoder = nil

	return reqID, nil
}

// Close closes the WebSocket connection and cleans up resources.
func (s *AvatarSession) Close() error {
	if s == nil {
		return nil
	}

	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	err := s.closeLocked()
	if s.config != nil && s.config.OnClose != nil {
		go s.config.OnClose()
	}
	return err
}

func (s *AvatarSession) closeLocked() error {
	s.turnPhase = turnIdle
	s.lastReqID = ""
	s.audioEncoder = nil
	s.finishAllRequestTelemetry("session_closed")

	if !s.sessionStartedAt.IsZero() && !s.sessionTelemetryFinished {
		recordMetric("avatar.session.duration",
			float64(time.Since(s.sessionStartedAt).Milliseconds()),
			s.telemetryMetricAttributes(boolPtr(true)))
		s.sessionTelemetryFinished = true
	}

	if s.conn != nil {
		err := s.conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		if err != nil {
			_ = s.conn.Close()
			s.conn = nil
			return fmt.Errorf("close avatar session: send close message: %w", err)
		}
		err = s.conn.Close()
		if err != nil {
			s.conn = nil
			return fmt.Errorf("close avatar session: close connection: %w", err)
		}
		s.conn = nil
	}
	return nil
}

type sessionTokenRequest struct {
	ExpireAt int64 `json:"expireAt"`
}

type sessionTokenResponse struct {
	SessionToken string `json:"sessionToken"`
	Errors       []struct {
		ID     string `json:"id"`
		Status int    `json:"status"`
		Code   string `json:"code"`
		Title  string `json:"title"`
		Detail string `json:"detail"`
	} `json:"errors"`
}

func formatSessionTokenError(status int, resp *sessionTokenResponse) string {
	// format resp.Errors[0] as "Error <status> (<code>): <title> - <detail>"
	if len(resp.Errors) == 0 {
		return fmt.Sprintf("unknown error with status %d", status)
	}
	err := resp.Errors[0]
	return fmt.Sprintf("Error %d (%s): %s - %s", err.Status, err.Code, err.Title, err.Detail)
}

type callbackDispatcher struct {
	mu     sync.Mutex
	cond   *sync.Cond
	queue  []func()
	closed bool
}

func newCallbackDispatcher() *callbackDispatcher {
	d := &callbackDispatcher{}
	d.cond = sync.NewCond(&d.mu)
	go d.run()
	return d
}

func (d *callbackDispatcher) dispatch(callback func()) {
	if d == nil || callback == nil {
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.queue = append(d.queue, callback)
	d.cond.Signal()
}

func (d *callbackDispatcher) stop() {
	if d == nil {
		return
	}

	d.mu.Lock()
	d.closed = true
	d.cond.Signal()
	d.mu.Unlock()
}

func (d *callbackDispatcher) run() {
	for {
		d.mu.Lock()
		for len(d.queue) == 0 && !d.closed {
			d.cond.Wait()
		}
		if len(d.queue) == 0 && d.closed {
			d.mu.Unlock()
			return
		}
		callback := d.queue[0]
		d.queue[0] = nil
		d.queue = d.queue[1:]
		d.mu.Unlock()

		callback()
	}
}

func (s *AvatarSession) readLoop(ctx context.Context, conn *websocket.Conn) {
	cfg := s.config
	callbacks := newCallbackDispatcher()
	defer callbacks.stop()
	defer func() {
		s.turnMu.Lock()
		defer s.turnMu.Unlock()
		if s.conn == conn {
			_ = s.closeLocked()
			// Deliver the final motion and runtime errors before the close callback.
			callbacks.dispatch(cfg.OnClose)
		}
	}()

	for {
		if ctx != nil {
			select {
			case <-ctx.Done():
				return
			default:
			}
		}

		messageType, payload, err := conn.ReadMessage()
		if err != nil {
			if (ctx != nil && ctx.Err() != nil) || errors.Is(err, net.ErrClosed) {
				return
			}

			if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
				return
			}

			if s.modelConfig.Model == ModelPrism {
				if cfg != nil && cfg.OnError != nil {
					report := fmt.Errorf("avatar session read loop: read message: %w", err)
					callbacks.dispatch(func() { cfg.OnError(report) })
				}
				return
			}
			if cfg != nil && cfg.OnError != nil {
				asyncErr := &SpectrumError{AvatarSDKError: &AvatarSDKError{Code: ErrorCodeConnectionClosed, Phase: "websocket_runtime", Message: fmt.Sprintf("websocket connection closed: %v", err)}}
				var closeErr *websocket.CloseError
				if errors.As(err, &closeErr) {
					asyncErr.CloseCode = closeErr.Code
					asyncErr.CloseReason = closeErr.Text
				}
				callbacks.dispatch(func() { cfg.OnError(asyncErr) })
			}

			return
		}

		if messageType != websocket.BinaryMessage {
			continue
		}

		if s.modelConfig.Model == ModelPrism {
			s.handlePrismMessage(payload, callbacks)
			continue
		}
		var envelope message.Message
		if err := proto.Unmarshal(payload, &envelope); err != nil {
			if cfg != nil && cfg.OnError != nil {
				asyncErr := &AvatarSDKError{Code: ErrorCodeProtocolError, Phase: "websocket_runtime", Message: fmt.Sprintf("decode message: %v", err)}
				callbacks.dispatch(func() { cfg.OnError(asyncErr) })
			}
			continue
		}

		switch envelope.GetType() {
		case message.MessageType_MESSAGE_SERVER_RESPONSE_MOTION:
			motion := envelope.GetServerResponseMotion()
			if motion == nil {
				if cfg.OnError != nil {
					callbacks.dispatch(func() {
						cfg.OnError(&AvatarSDKError{Code: ErrorCodeProtocolError, Phase: "websocket_runtime", Message: "motion response is missing its payload"})
					})
				}
				continue
			}
			last := motion.GetEnd()
			s.recordAnimationTelemetry(motion.GetReqId(), last)
			if cfg != nil && cfg.TransportFrames != nil {
				// payload is a fresh buffer per ReadMessage and proto.Unmarshal
				// does not retain a reference to it, so it is safe to hand to the
				// callback as-is.
				callbacks.dispatch(func() { cfg.TransportFrames(payload, last) })
			}
		case message.MessageType_MESSAGE_SERVER_ERROR:
			serverErr := envelope.GetServerError()
			if serverErr == nil {
				if cfg != nil && cfg.OnError != nil {
					callbackErr := errors.New("avatar session read loop: error message missing payload")
					callbacks.dispatch(func() { cfg.OnError(callbackErr) })
				}
				continue
			}
			report := newSpectrumServerError(
				"websocket_runtime",
				serverErr.GetCode(),
				s.redactRoomSession(serverErr.GetMessage()),
				serverErr.GetConnectionId(),
				serverErr.GetReqId(),
			)
			s.finishRequestTelemetry(serverErr.GetReqId(), "server_error", report)
			if cfg != nil && cfg.OnError != nil {
				callbacks.dispatch(func() { cfg.OnError(report) })
			}
		}
	}
}

func boolPtr(v bool) *bool {
	return &v
}

// telemetryEgressType returns the egress delivery mode used in telemetry attributes.
func (s *AvatarSession) telemetryEgressType() string {
	if s == nil || s.config == nil {
		return "websocket"
	}
	if s.config.LiveKitEgress != nil {
		return "livekit"
	}
	if s.config.AgoraEgress != nil {
		return "agora"
	}
	switch s.modelConfig.Transport.(type) {
	case *LiveKitTransportConfig:
		return "livekit"
	case *AgoraTransportConfig:
		return "agora"
	case *TRTCTransportConfig:
		return "trtc"
	default:
		return "websocket"
	}
}

// telemetryMetricAttributes returns the shared attributes for session metrics.
func (s *AvatarSession) telemetryMetricAttributes(success *bool) map[string]any {
	attrs := map[string]any{
		"region":       "",
		"audio_format": "",
		"egress_type":  s.telemetryEgressType(),
	}
	if s != nil && s.config != nil {
		attrs["region"] = s.config.Region
		attrs["audio_format"] = string(s.config.AudioFormat)
	}
	if success != nil {
		attrs["success"] = *success
	}
	return attrs
}

// telemetryTraceAttributes returns the shared attributes for session spans.
func (s *AvatarSession) telemetryTraceAttributes() map[string]any {
	attrs := s.telemetryMetricAttributes(nil)
	attrs["app_id"] = ""
	attrs["avatar_id"] = ""
	if s != nil && s.config != nil {
		attrs["app_id"] = s.config.AppID
		attrs["avatar_id"] = s.config.AvatarID
	}
	if s != nil && s.connectionID != "" {
		attrs["connection_id"] = s.connectionID
	}
	return attrs
}

func (s *AvatarSession) startRequestTelemetry(reqID string) map[string]string {
	if s == nil {
		return nil
	}

	s.telemetryMu.Lock()
	_, exists := s.requestTelemetry[reqID]
	s.telemetryMu.Unlock()
	if exists {
		return nil
	}

	attrs := s.telemetryTraceAttributes()
	attrs["req_id"] = reqID
	span := startSpan("driven.request", attrs)
	if span == nil && !telemetryEnabled() {
		return nil
	}

	s.telemetryMu.Lock()
	if s.requestTelemetry == nil {
		s.requestTelemetry = map[string]*requestTelemetry{}
	}
	s.requestTelemetry[reqID] = &requestTelemetry{span: span, startedAt: time.Now()}
	s.telemetryMu.Unlock()

	if s.modelConfig.Model == ModelSpectrum {
		return nil
	}
	return injectTraceContext(span)
}

// finishRequestTelemetry records final request metrics and ends the span for a req_id.
func (s *AvatarSession) finishRequestTelemetry(reqID, endReason string, err error) {
	if s == nil || reqID == "" {
		return
	}

	s.telemetryMu.Lock()
	state := s.requestTelemetry[reqID]
	delete(s.requestTelemetry, reqID)
	s.telemetryMu.Unlock()
	if state == nil {
		return
	}

	durationMS := float64(time.Since(state.startedAt).Milliseconds())
	attrs := s.telemetryMetricAttributes(nil)
	attrs["end_reason"] = endReason
	recordMetric("avatar.request.duration", durationMS, attrs)
	recordMetric("avatar.request.audio_bytes", float64(state.audioBytes), attrs)
	if !state.firstAnimationAt.IsZero() {
		recordMetric("avatar.request.first_animation_latency",
			float64(state.firstAnimationAt.Sub(state.startedAt).Milliseconds()), attrs)
	}
	finishSpan(state.span, map[string]any{
		"req_id":                reqID,
		"audio_bytes":           state.audioBytes,
		"animation_frame_count": state.animationFrameCount,
		"end_reason":            endReason,
	}, err)
}

// finishAllRequestTelemetry finishes every in-flight request telemetry state.
func (s *AvatarSession) finishAllRequestTelemetry(endReason string) {
	if s == nil {
		return
	}
	s.telemetryMu.Lock()
	reqIDs := make([]string, 0, len(s.requestTelemetry))
	for reqID := range s.requestTelemetry {
		reqIDs = append(reqIDs, reqID)
	}
	s.telemetryMu.Unlock()
	for _, reqID := range reqIDs {
		s.finishRequestTelemetry(reqID, endReason, nil)
	}
}

// recordAudioSentTelemetry accumulates sent audio bytes for a req_id.
func (s *AvatarSession) recordAudioSentTelemetry(reqID string, payloadBytes int64, end bool) {
	if s == nil {
		return
	}
	s.telemetryMu.Lock()
	state := s.requestTelemetry[reqID]
	if state != nil {
		state.audioBytes += payloadBytes
	}
	s.telemetryMu.Unlock()
	if state != nil && end {
		addSpanEvent(state.span, "audio.input.complete", nil)
	}
}

// recordAnimationTelemetry tracks animation frames for a req_id and finishes
// request telemetry when the final frame arrives.
func (s *AvatarSession) recordAnimationTelemetry(reqID string, isLast bool) {
	if s == nil || reqID == "" {
		return
	}

	s.telemetryMu.Lock()
	state := s.requestTelemetry[reqID]
	var span trace.Span
	firstFrame := false
	if state != nil {
		state.animationFrameCount++
		firstFrame = state.animationFrameCount == 1
		if state.firstAnimationAt.IsZero() {
			state.firstAnimationAt = time.Now()
		}
		span = state.span
	}
	s.telemetryMu.Unlock()

	if state == nil {
		return
	}
	if firstFrame {
		addSpanEvent(span, "animation.first_frame", nil)
	}
	if isLast {
		s.finishRequestTelemetry(reqID, "animation_end", nil)
	}
}

func protoAudioFormat(audioFormat AudioFormat) message.AudioFormat {
	switch audioFormat {
	case AudioFormatOggOpus:
		return message.AudioFormat_AUDIO_FORMAT_OGG_OPUS
	case "", AudioFormatPCMS16LE:
		return message.AudioFormat_AUDIO_FORMAT_PCM_S16LE
	default:
		return message.AudioFormat_AUDIO_FORMAT_PCM_S16LE
	}
}

func (s *AvatarSession) usesInternalOggOpusEncoder() bool {
	return s != nil &&
		s.config != nil &&
		s.config.AudioFormat == AudioFormatOggOpus &&
		s.config.OggOpusEncoder != nil
}

func (s *AvatarSession) getOrCreateAudioEncoder() (*OggOpusStreamEncoder, error) {
	if s.audioEncoder != nil {
		return s.audioEncoder, nil
	}

	encoder, err := NewOggOpusStreamEncoder(
		s.config.SampleRate,
		s.config.Bitrate,
		s.config.OggOpusEncoder,
		s.config.OnEncodedAudio != nil,
	)
	if err != nil {
		return nil, err
	}

	s.audioEncoder = encoder
	return s.audioEncoder, nil
}

func (s *AvatarSession) notifyEncodedAudio(reqID string, encodedAudio []byte) {
	if s == nil || s.config == nil || s.config.OnEncodedAudio == nil {
		return
	}

	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("spatiussdkgo: on encoded audio callback panicked: %v", recovered)
		}
	}()

	s.config.OnEncodedAudio(reqID, encodedAudio)
}

func spectrumAudio(reqID string, payload []byte, end bool) proto.Message {
	audioInput := &message.ClientAudioInput{
		ReqId: reqID,
		Audio: payload,
		End:   end,
	}
	return &message.Message{
		Type: message.MessageType_MESSAGE_CLIENT_AUDIO_INPUT,
		Data: &message.Message_ClientAudioInput{
			ClientAudioInput: audioInput,
		},
	}
}
