package spatiussdkgo

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"log"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	message "github.com/spatius-ai/spatius-sdk-go/proto/generated/spectrum"
	"google.golang.org/protobuf/proto"
)

// Serialized by the Python SDK at 2ddec57. These fixtures check the shared
// wire independently of the Go bindings used by the client and test server.
const pythonConfirm = "08021a040a027633"
const pythonMotion = "080532260a0276331201721801220d0a0b3a040000003f42035042582a066176617461723a0463616c6d"
const pythonSetExpression = "080a5a100a0172120b0a0463616c6d150000803f"
const pythonInterrupt = "08063a030a0172"

func TestV3ReplyLifecycle(t *testing.T) {
	enableTestTelemetry(t, dummyTelemetryServer(t))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var lookups atomic.Int32
	received := make(chan *message.Message, 16)
	failures := make(chan error, 2)
	upgrader := websocket.Upgrader{}
	confirm, _ := hex.DecodeString(pythonConfirm)
	motion, _ := hex.DecodeString(pythonMotion)

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/console/session-tokens", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("X-Api-Key") != "key" {
			t.Error("invalid token request")
		}
		_, _ = w.Write([]byte(`{"sessionToken":"session"}`))
	})
	mux.HandleFunc("/proxy/v3/avatar/avatar", func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)
		if r.Header.Get("X-App-ID") != "app" || r.Header.Get("X-Session-Key") != "session" || r.URL.Query().Has("sessionKey") || r.URL.Query().Has("appId") || r.URL.Query().Get("route") != "west" {
			t.Error("invalid metadata credentials or route")
		}
		_, _ = w.Write([]byte(`{"availableEmotions":["calm","喜悦"],"defaultEmotion":"calm"}`))
	})
	mux.HandleFunc("/proxy/v3/driveningress/websocket", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("id") != "avatar" || r.URL.Query().Get("sessionKey") != "session" {
			t.Error("invalid WebSocket query")
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var packet message.Message
			if kind != websocket.BinaryMessage || proto.Unmarshal(data, &packet) != nil {
				t.Error("invalid wire message")
				return
			}
			select {
			case received <- &packet:
			case <-ctx.Done():
				return
			}
			if packet.GetClientConfigureSession() != nil {
				_ = conn.WriteMessage(websocket.BinaryMessage, confirm)
				// A stray legacy motion envelope must not be delivered to the application.
				_ = conn.WriteMessage(websocket.BinaryMessage, motion)
				control, err := proto.Marshal(&message.Message{Type: message.MessageType_MESSAGE_SERVER_ERROR,
					Data: &message.Message_ServerError{ServerError: &message.ServerError{Code: 4012, Message: "control still active"}}})
				if err != nil || conn.WriteMessage(websocket.BinaryMessage, control) != nil {
					t.Error("failed to send the runtime error after motion")
					return
				}
			}
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	s := NewSpectrumSession(SpectrumSessionConfig{
		Transport: &LiveKitTransportConfig{URL: "wss://rtc.example", Token: "rtc-token"}, ConsoleEndpointURL: server.URL + "/v1/console", IngressEndpointURL: server.URL + "/proxy/v3/driveningress?route=west&appId=old&sessionKey=old",
		Region: "us-west", AvatarID: "avatar", AppID: "app", APIKey: "key", UseQueryAuth: true,
		ExtraParams: map[string]string{"x": "y"},
		OnError: func(err error) {
			select {
			case failures <- err:
			default:
			}
		},
	})
	s.config.TransportFrames = func([]byte, bool) { t.Error("Spectrum delivered a WebSocket frame") }
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if lookups.Load() != 1 {
		t.Fatal("expected one avatar detail request during Init")
	}
	id, err := s.Start(ctx)
	if err != nil || id != "v3" {
		t.Fatalf("start: %q %v", id, err)
	}
	defer s.Close()
	// Callback dispatch is ordered: the error proves the read loop processed the preceding frame.
	select {
	case err := <-failures:
		var report *SpectrumError
		if !errors.As(err, &report) || report.Code != ErrorCodeAvatarVersionMismatch || report.ServerCode != "4012" || report.ServerDetail != "control still active" || report.Message != report.ServerDetail {
			t.Fatalf("unexpected control response: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	read := func(kind message.MessageType) *message.Message {
		t.Helper()
		select {
		case m := <-received:
			if m.GetType() != kind {
				t.Fatalf("got %s, want %s", m.GetType(), kind)
			}
			return m
		case err := <-failures:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return nil
	}
	cfg := read(message.MessageType_MESSAGE_CLIENT_CONFIGURE_SESSION).GetClientConfigureSession()
	validTrace := regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$`)
	if !validTrace.MatchString(cfg.GetTraceContext().GetTraceparent()) || cfg.GetAudioSampleRate() != 16000 || cfg.GetExtraParams()["x"] != "y" || cfg.GetTransport().GetLivekit().GetToken() != "rtc-token" {
		t.Fatalf("incorrect configure: %v", cfg)
	}

	for _, bad := range [][]string{nil, {""}, {"calm", "calm"}} {
		if _, err := s.BeginReply(bad...); err == nil {
			t.Fatal("accepted invalid expression")
		}
	}
	var warnings bytes.Buffer
	oldLogger := slog.Default()
	oldWriter, oldFlags := log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&warnings, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() {
		slog.SetDefault(oldLogger)
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
	})
	checkOrderError := func(err error, fields ...string) {
		t.Helper()
		for _, field := range fields {
			if err == nil || !strings.Contains(err.Error(), field) {
				t.Fatalf("expected %q in order error, got %v", field, err)
			}
		}
	}
	speak := func() string {
		t.Helper()
		id, err := s.UserSpeakStart()
		if err != nil {
			t.Fatal(err)
		}
		if start := read(message.MessageType_MESSAGE_CLIENT_USER_SPEAK_START).GetClientUserSpeakStart(); start.GetReqId() != id {
			t.Fatal(start)
		}
		_, err = s.SendAudio([]byte("early"), false)
		checkOrderError(err, "SendAudio()", "state=listening", id, "UserSpeakEnd()")
		_, err = s.BeginReply("calm")
		checkOrderError(err, "BeginReply()", "state=listening", id, "UserSpeakEnd()")
		if end, err := s.UserSpeakEnd(); err != nil || end != id {
			t.Fatal(end, err)
		}
		if end := read(message.MessageType_MESSAGE_CLIENT_USER_SPEAK_END).GetClientUserSpeakEnd(); end.GetReqId() != id {
			t.Fatal(end)
		}
		return id
	}
	if _, err := s.UserSpeakEnd(); err == nil {
		t.Fatal("accepted unpaired speech end")
	}
	replaced, err := s.UserSpeakStart()
	if err != nil {
		t.Fatal(err)
	}
	read(message.MessageType_MESSAGE_CLIENT_USER_SPEAK_START)
	spoken := speak()
	if replaced == spoken || !strings.Contains(warnings.String(), "req_id="+replaced) || !strings.Contains(warnings.String(), "ASR") {
		t.Fatalf("expected warning for replaced req_id %q, got %q", replaced, warnings.String())
	}
	warnings.Reset()
	_, err = s.UserSpeakEnd()
	checkOrderError(err, "UserSpeakEnd()", "state=awaiting_expression", spoken, "SendAudio()")
	if lookups.Load() != 1 {
		t.Fatal("invalid call order or malformed labels fetched avatar detail")
	}
	_, err = s.BeginReply("喜悦", "Calm")
	if err == nil {
		t.Fatal("accepted unsupported emotion")
	}
	for _, value := range []string{"Calm", "avatar", "喜悦", "calm"} {
		if !strings.Contains(err.Error(), value) {
			t.Fatalf("missing %q in unsupported emotion error: %v", value, err)
		}
	}
	first, err := s.BeginReply("喜悦", "calm")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginReply("calm"); err == nil {
		t.Fatal("accepted duplicate expression")
	}
	express := read(message.MessageType_MESSAGE_CLIENT_SET_EXPRESSION).GetClientSetExpression()
	if first != spoken || express.GetReqId() != first || len(express.Expressions) != 2 || express.Expressions[0].GetLabel() != "喜悦" || express.Expressions[0].GetStrength() != 1.0 || express.Expressions[1].GetStrength() != 1.0 {
		t.Fatal(express)
	}
	if id, err := s.SendAudio([]byte("fragment"), false); err != nil || id != first {
		t.Fatal(id, err)
	}
	if input := read(message.MessageType_MESSAGE_CLIENT_AUDIO_INPUT).GetClientAudioInput(); input.GetReqId() != first || string(input.GetAudio()) != "fragment" || input.GetEnd() {
		t.Fatal(input)
	}
	if _, err := s.Interrupt(); err != nil {
		t.Fatal(err)
	}
	if interrupt := read(message.MessageType_MESSAGE_CLIENT_INTERRUPT).GetClientInterrupt(); interrupt.GetReqId() != first {
		t.Fatal(interrupt)
	}
	if lookups.Load() != 1 {
		t.Fatal("explicit expressions should share the cached avatar detail")
	}

	spoken = speak()
	// Two writers can race to open a reply. Exactly one expression precedes both chunks.
	var wg sync.WaitGroup
	ids := make(chan string, 2)
	for i := 0; i < 2; i++ {
		wg.Go(func() {
			id, err := s.SendAudio([]byte("pcm"), false)
			if err != nil {
				t.Error(err)
			}
			ids <- id
		})
	}
	wg.Wait()
	second := <-ids
	if second != spoken || first == second || <-ids != second {
		t.Fatal("inconsistent second reply ID")
	}
	defaultPacket := read(message.MessageType_MESSAGE_CLIENT_SET_EXPRESSION)
	if defaultPacket.GetClientSetExpression().GetReqId() != second {
		t.Fatal("wrong expression request ID")
	}
	defaultPacket.GetClientSetExpression().ReqId = "r"
	data, err := proto.Marshal(defaultPacket)
	if err != nil || hex.EncodeToString(data) != pythonSetExpression {
		t.Fatalf("default expression differs from Python: %x", data)
	}
	for i := 0; i < 2; i++ {
		if m := read(message.MessageType_MESSAGE_CLIENT_AUDIO_INPUT).GetClientAudioInput(); m.GetReqId() != second || m.GetEnd() {
			t.Fatal(m)
		}
	}
	if id, err := s.SendAudio(nil, true); id != second || err != nil {
		t.Fatal(id, err)
	}
	if m := read(message.MessageType_MESSAGE_CLIENT_AUDIO_INPUT).GetClientAudioInput(); !m.GetEnd() || m.GetReqId() != second {
		t.Fatal(m)
	}
	s.telemetryMu.Lock()
	_, waitingForMotion := s.requestTelemetry[second]
	s.telemetryMu.Unlock()
	if waitingForMotion {
		t.Fatal("Spectrum request telemetry waited for a WebSocket motion frame")
	}
	id, err = s.Interrupt()
	if err != nil || id != second {
		t.Fatal(id, err)
	}
	interrupt := read(message.MessageType_MESSAGE_CLIENT_INTERRUPT)
	if interrupt.GetClientInterrupt().GetReqId() != second {
		t.Fatal("interrupt missed completed input")
	}
	interrupt.GetClientInterrupt().ReqId = "r"
	data, _ = proto.Marshal(interrupt)
	if hex.EncodeToString(data) != pythonInterrupt {
		t.Fatal("interrupt differs from Python")
	}

	third, err := s.SendAudio(nil, true)
	if err != nil || third == second {
		t.Fatal(third, err)
	}
	if m := read(message.MessageType_MESSAGE_CLIENT_SET_EXPRESSION).GetClientSetExpression(); m.GetReqId() != third || len(m.Expressions) != 1 || m.Expressions[0].Label != "calm" || m.Expressions[0].Strength != 1 {
		t.Fatal(m)
	}
	if m := read(message.MessageType_MESSAGE_CLIENT_AUDIO_INPUT).GetClientAudioInput(); m.GetReqId() != third || !m.GetEnd() {
		t.Fatal(m)
	}
	// A new user turn supersedes a reply still receiving audio.
	old, err := s.BeginReply("calm")
	if err != nil {
		t.Fatal(err)
	}
	read(message.MessageType_MESSAGE_CLIENT_SET_EXPRESSION)
	if _, err = s.SendAudio([]byte("partial"), false); err != nil {
		t.Fatal(err)
	}
	read(message.MessageType_MESSAGE_CLIENT_AUDIO_INPUT)
	fresh, err := s.UserSpeakStart()
	if err != nil || fresh == old {
		t.Fatal(fresh, err)
	}
	read(message.MessageType_MESSAGE_CLIENT_USER_SPEAK_START)
	if warnings.Len() != 0 {
		t.Fatalf("unexpected warning during normal turns or barge-in: %s", warnings.String())
	}
	if interrupted, err := s.Interrupt(); err != nil || interrupted != fresh {
		t.Fatal(interrupted, err)
	}
	read(message.MessageType_MESSAGE_CLIENT_INTERRUPT)
	if _, err := s.UserSpeakEnd(); err == nil {
		t.Fatal("interrupted listening turn still open")
	}
	if lookups.Load() != 1 {
		t.Fatalf("got %d metadata lookups", lookups.Load())
	}
}

func TestV3Transports(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s with invalid transport", r.URL.Path)
	}))
	defer server.Close()
	for _, bad := range []TransportConfig{
		nil, (*LiveKitTransportConfig)(nil), (*AgoraTransportConfig)(nil), (*TRTCTransportConfig)(nil),
		&AgoraTransportConfig{ChannelName: "room", Token: "token"},
		&AgoraTransportConfig{UID: 1, Token: "token"}, &AgoraTransportConfig{UID: 1, ChannelName: "room"},
		&LiveKitTransportConfig{URL: "/relative", Token: "token"}, &LiveKitTransportConfig{URL: "wss://host", Token: "token", IdleTimeout: -1},
		&LiveKitTransportConfig{URL: "wss://host"},
	} {
		session := NewSpectrumSession(SpectrumSessionConfig{Transport: bad, AppID: "app", AvatarID: "avatar", APIKey: "api", ConsoleEndpointURL: server.URL, IngressEndpointURL: server.URL})
		if err := session.Init(context.Background()); err == nil || !strings.Contains(err.Error(), "transport") {
			t.Errorf("Init with invalid %T transport: %v", bad, err)
		}
		session.sessionToken = "token"
		if _, err := session.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "transport") {
			t.Errorf("Start with invalid %T transport: %v", bad, err)
		}
	}
	for _, uid := range []uint32{1, math.MaxUint32} {
		cfg, err := (&AgoraTransportConfig{ChannelName: "room", Token: "token", UID: uid}).wireConfig()
		if err != nil || cfg.GetAgora().GetUid() != uid || cfg.GetAgora().GetToken() != "token" || cfg.GetAgora().GetChannelName() != "room" {
			t.Fatal(cfg, err)
		}
	}
}

func TestV3DetailErrorEnvelope(t *testing.T) {
	const mismatch = `{"status":"412","code":"AVATAR_VERSION_MISMATCH","detail":"  detail from backend  "}`
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   AvatarSDKErrorCode
	}{
		{"mismatch", 200, `{"errors":[` + mismatch + `]}`, "avatarVersionMismatch"},
		{"legacy code and English detail", 200, `{"errors":[{"code":"FAILED_PRECONDITION","detail":"avatar version mismatch"}]}`, ErrorCodeProtocolError},
		{"only first error counts", 200, `{"errors":[{},` + mismatch + `]}`, ErrorCodeProtocolError},
		{"malformed error", 200, `{"errors":[{"code":"AVATAR_VERSION_MISMATCH","detail":{}}]}`, ErrorCodeProtocolError},
		{"non-200 mismatch", 404, `{"errors":[` + mismatch + `]}`, ErrorCodeAvatarNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			s := NewSpectrumSession(SpectrumSessionConfig{IngressEndpointURL: server.URL + "/v3/driveningress", AvatarID: "avatar", AppID: "app"})
			s.sessionToken = "token"
			_, err := s.GetAvatarDetail(context.Background())
			var sdk *AvatarSDKError
			if !errors.As(err, &sdk) || sdk.Code != tt.want || sdk.Phase != "avatar_detail" {
				t.Fatalf("unexpected avatar detail error: %v", err)
			}
			if tt.want == ErrorCodeAvatarVersionMismatch {
				var report *SpectrumError
				if !errors.As(err, &report) || report.HTTPStatus != 200 || report.ServerCode != "AVATAR_VERSION_MISMATCH" || report.ServerDetail != "  detail from backend  " || report.Message != report.ServerDetail {
					t.Fatalf("wrong mismatch diagnostics: %#v", report)
				}
			}
		})
	}
}

func TestV3DetailRetryAndCache(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			http.Redirect(w, r, "/redirect-target", http.StatusFound)
		case 2:
			_, _ = w.Write([]byte(`{"defaultEmotion":"absent","availableEmotions":["calm"]}`))
		default:
			_, _ = w.Write([]byte(`{"defaultEmotion":"Calm","availableEmotions":["Calm","高 兴"]}`))
		}
	}))
	defer server.Close()
	s := NewSpectrumSession(SpectrumSessionConfig{IngressEndpointURL: server.URL + "/v3/driveningress", AvatarID: "avatar", AppID: "app"})
	s.sessionToken = "token"
	ctx := context.Background()
	for _, want := range []AvatarSDKErrorCode{ErrorCodeInvalidRequest, ErrorCodeProtocolError} {
		_, err := s.GetAvatarDetail(ctx)
		var sdk *AvatarSDKError
		if !errors.As(err, &sdk) || sdk.Code != want {
			t.Fatalf("wrong error: %v", err)
		}
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			d, err := s.GetAvatarDetail(ctx)
			if err != nil || d.DefaultEmotion != "Calm" || len(d.AvailableEmotions) != 2 || d.AvailableEmotions[1] != "高 兴" {
				t.Errorf("invalid detail: %v %v", d, err)
				return
			}
			d.AvailableEmotions[1] = "modified"
		})
	}
	wg.Wait()
	if calls.Load() != 3 {
		t.Fatalf("lookup count %d", calls.Load())
	}
}

func TestV3DetailCancellationIsRetryable(t *testing.T) {
	entered := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(`{"availableEmotions":["calm"],"defaultEmotion":"calm"}`))
	}))
	defer server.Close()
	s := NewSpectrumSession(SpectrumSessionConfig{IngressEndpointURL: server.URL + "/v3/driveningress", AvatarID: "avatar", AppID: "app"})
	s.sessionToken = "token"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := s.GetAvatarDetail(ctx); result <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("lookup did not start")
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	d, err := s.GetAvatarDetail(context.Background())
	if err != nil || d.DefaultEmotion != "calm" || calls.Load() != 2 {
		t.Fatal(d, err)
	}
}

func TestV3UpgradeErrors(t *testing.T) {
	for _, tt := range []struct {
		status int
		body   string
		want   AvatarSDKErrorCode
	}{
		{404, `{"message":"Avatar not found"}`, ErrorCodeAvatarNotFound},
		{400, `{"message":"App ID mismatch"}`, ErrorCodeAppIDMismatch},
		{402, `{"message":"Session denied"}`, ErrorCodeBillingRequired},
		{503, "unavailable", ErrorCodeServerError},
	} {
		e := wsUpgradeError(tt.status, []byte(tt.body))
		if e.Code != tt.want || e.Phase != "websocket_connect" || e.HTTPStatus != tt.status || e.ServerDetail == "" {
			t.Fatal(e)
		}
	}
}
