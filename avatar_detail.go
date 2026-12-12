package spatiussdkgo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// AvatarDetail contains the avatar's expression labels in service order.
type AvatarDetail struct {
	AvailableEmotions []string `json:"availableEmotions"`
	DefaultEmotion    string   `json:"defaultEmotion"`
}

// GetAvatarDetail returns the avatar metadata cached during Init.
// Each caller owns its returned slice.
func (s *SpectrumSession) GetAvatarDetail(ctx context.Context) (AvatarDetail, error) {
	if s == nil || s.sessionCore == nil || s.config == nil {
		return AvatarDetail{}, errors.New("avatar detail: session not initialized")
	}
	return s.loadAvatarDetail(ctx, s.sessionToken)
}

func (s *sessionCore) loadAvatarDetail(ctx context.Context, token string) (AvatarDetail, error) {
	for {
		if err := ctx.Err(); err != nil {
			return AvatarDetail{}, err
		}
		s.detailMu.Lock()
		if s.detail != nil {
			d := *s.detail
			d.AvailableEmotions = slices.Clone(d.AvailableEmotions)
			s.detailMu.Unlock()
			return d, nil
		}
		if loading := s.detailLoading; loading != nil {
			s.detailMu.Unlock()
			select {
			case <-ctx.Done():
				return AvatarDetail{}, ctx.Err()
			case <-loading:
				continue
			}
		}
		s.detailLoading = make(chan struct{})
		s.detailMu.Unlock()
		d, err := s.fetchAvatarDetail(ctx, token)
		s.detailMu.Lock()
		if err == nil {
			s.detail = &d
		}
		close(s.detailLoading)
		s.detailLoading = nil
		s.detailMu.Unlock()
		if err != nil {
			return AvatarDetail{}, err
		}
	}
}

func (s *sessionCore) fetchAvatarDetail(ctx context.Context, token string) (AvatarDetail, error) {
	var d AvatarDetail
	cfg := s.config
	if token == "" || cfg.AppID == "" || cfg.AvatarID == "" {
		return d, errors.New("avatar detail requires an initialized session, app ID and avatar ID")
	}
	u, err := url.Parse(cfg.IngressEndpointURL)
	if err != nil || u.User != nil || u.Hostname() == "" {
		return d, errors.New("invalid ingress endpoint URL")
	}
	switch u.Scheme {
	case "ws", "http":
		u.Scheme = "http"
	case "wss", "https":
		u.Scheme = "https"
	default:
		return d, errors.New("invalid ingress endpoint scheme")
	}
	base := strings.TrimRight(u.EscapedPath(), "/")
	const suffix = "/v3/driveningress"
	if !strings.HasSuffix(base, suffix) {
		return d, errors.New("ingress endpoint must end with /v3/driveningress")
	}
	u.RawPath = strings.TrimSuffix(base, suffix) + "/v3/avatar/" + url.PathEscape(cfg.AvatarID)
	u.Path, _ = url.PathUnescape(u.RawPath)
	q := u.Query()
	q.Del("appId")
	q.Del("sessionKey")
	u.RawQuery = q.Encode()
	u.Fragment = ""
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return d, errors.New("invalid avatar detail request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-App-ID", cfg.AppID)
	req.Header.Set("X-Session-Key", token)
	client := http.Client{Transport: sharedHTTPTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return d, context.Canceled
		}
		return d, &AvatarSDKError{Code: ErrorCodeConnectionFailed, Phase: "avatar_detail", Message: "failed to fetch avatar detail"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		code := ErrorCodeInvalidRequest
		switch {
		case resp.StatusCode == 401:
			code = ErrorCodeSessionTokenInvalid
		case resp.StatusCode == 404:
			code = ErrorCodeAvatarNotFound
		case resp.StatusCode >= 500:
			code = ErrorCodeServerError
		}
		return d, &SpectrumError{AvatarSDKError: &AvatarSDKError{Code: code, Phase: "avatar_detail", Message: fmt.Sprintf("failed to fetch avatar detail (HTTP %d)", resp.StatusCode)}, HTTPStatus: resp.StatusCode}
	}
	var body struct {
		AvatarDetail
		Errors []json.RawMessage `json:"errors"`
	}
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		if ctx.Err() == context.Canceled {
			return d, context.Canceled
		}
		return d, &AvatarSDKError{Code: ErrorCodeConnectionFailed, Phase: "avatar_detail", Message: "failed to read avatar detail"}
	}
	invalid := &AvatarSDKError{Code: ErrorCodeProtocolError, Phase: "avatar_detail", Message: "invalid avatar expression metadata"}
	if json.Unmarshal(payload, &body) != nil {
		return d, invalid
	}
	if len(body.Errors) > 0 {
		var first struct{ Code, Detail string }
		if json.Unmarshal(body.Errors[0], &first) == nil && first.Code == "AVATAR_VERSION_MISMATCH" {
			return d, &SpectrumError{
				AvatarSDKError: &AvatarSDKError{Code: ErrorCodeAvatarVersionMismatch, Phase: "avatar_detail", ServerCode: first.Code, Message: first.Detail},
				HTTPStatus:     resp.StatusCode,
				ServerDetail:   first.Detail,
			}
		}
		return d, invalid
	}
	seen := make(map[string]bool, len(body.AvailableEmotions))
	for _, label := range body.AvailableEmotions {
		if strings.TrimSpace(label) == "" || seen[label] {
			return d, invalid
		}
		seen[label] = true
	}
	if !seen[body.DefaultEmotion] {
		return d, invalid
	}
	return body.AvatarDetail, nil
}
