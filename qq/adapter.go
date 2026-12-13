// Package qq implements QQ group transport for the Vicar bridge.
package qq

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CoreMatch/Vicar/bridge"
	"github.com/CoreMatch/Vicar/bridgeapi"
)

type Adapter struct {
	appID, appSecret  string
	apiURL, tokenURL  string
	client            *http.Client
	ready             atomic.Bool
	mu                sync.Mutex
	token             string
	expires           time.Time
	portalPageHandler func(context.Context, string, string, string) (int, func(context.Context))
}

func New(appID, appSecret string) *Adapter {
	return &Adapter{
		appID: appID, appSecret: appSecret,
		apiURL:   "https://api.bot.qq.com",
		tokenURL: "https://bots.qq.com/app/getAppAccessToken",
		client:   bridgeapi.Client(8 * time.Second),
	}
}

func (*Adapter) Name() string       { return "qq" }
func (a *Adapter) Instance() string { return a.appID }
func (a *Adapter) Ready() bool      { return a.ready.Load() }

type responseError struct {
	status, code int
	retryAfter   time.Duration
}

func (e *responseError) Error() string {
	return fmt.Sprintf("QQ API status %d, code %d", e.status, e.code)
}

func (a *Adapter) accessToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != "" && time.Until(a.expires) > 30*time.Second {
		return a.token, nil
	}
	body := map[string]string{"appId": a.appID, "clientSecret": a.appSecret}
	var reply struct {
		Token   string          `json:"access_token"`
		Expires json.RawMessage `json:"expires_in"`
	}
	if err := a.request(ctx, "POST", a.tokenURL, "", body, &reply); err != nil {
		return "", err
	}
	raw := string(reply.Expires)
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(reply.Expires, &raw); err != nil {
			return "", errors.New("invalid QQ token expiry")
		}
	}
	seconds, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seconds <= 0 || reply.Token == "" {
		return "", errors.New("invalid QQ credential response")
	}
	a.token, a.expires = reply.Token, time.Now().Add(time.Duration(min(seconds, 86400))*time.Second)
	return a.token, nil
}

func (a *Adapter) request(ctx context.Context, method, endpoint, token string, body, reply any) error {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "QQBot "+token)
		req.Header.Set("X-Union-Appid", a.appID)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var payload struct {
			Code      int `json:"code"`
			ErrorCode int `json:"err_code"`
		}
		_ = bridgeapi.Decode(res.Body, 64*1024, &payload)
		if payload.Code == 0 {
			payload.Code = payload.ErrorCode
		}
		seconds, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		return &responseError{res.StatusCode, payload.Code, time.Duration(max(0, min(seconds, 3600))) * time.Second}
	}
	if strings.Contains(res.Header.Get("Content-Type"), "text/html") {
		return errors.New("QQ API returned HTML")
	}
	if method == "PUT" && strings.HasPrefix(req.URL.Path, "/interactions/") && reply == nil {
		return nil // QQ acknowledges a button with a successful empty response.
	}
	if reply == nil {
		reply = new(json.RawMessage)
	}
	return bridgeapi.Decode(res.Body, 64*1024, reply)
}

func (a *Adapter) api(ctx context.Context, method, path string, body, response any) error {
	token, err := a.accessToken(ctx)
	if err != nil {
		return err
	}
	return a.request(ctx, method, a.apiURL+path, token, body, response)
}

func deliveryError(err error) bridge.Delivery {
	if err == nil {
		return bridge.Delivery{Status: "delivered"}
	}
	var provider *responseError
	if errors.As(err, &provider) {
		switch {
		case provider.status == 429 || provider.code == 22009:
			return bridge.Delivery{Status: "retry", Code: "delivery_rate_limited", RetryAfter: provider.retryAfter}
		case provider.status == 401 || provider.status == 403:
			return bridge.Delivery{Status: "failed", Code: "delivery_denied"}
		case provider.status >= 400 && provider.status < 500 && provider.status != 408:
			return bridge.Delivery{Status: "failed", Code: "delivery_rejected"}
		}
	}
	return bridge.Delivery{Status: "unknown", Code: "delivery_unknown"}
}

func messages(group string) string {
	return "/v2/groups/" + url.PathEscape(group) + "/messages"
}

func setReply(body map[string]any, replyID string) {
	if replyID != "" {
		body["msg_id"], body["msg_seq"] = replyID, 1
	}
}

func (a *Adapter) Send(ctx context.Context, group, text, replyID string) bridge.Delivery {
	payload := map[string]any{"msg_type": 0, "content": text}
	setReply(payload, replyID)
	return deliveryError(a.api(ctx, "POST", messages(group), payload, nil))
}

// SendReferencedReply returns QQ's reference index for the visible reply.
func (a *Adapter) SendReferencedReply(ctx context.Context, event bridge.Event, text string) (bridge.Delivery, string) {
	return a.SendSequencedReply(ctx, event, text, 1)
}

// SendSequencedReply sends one of several passive replies to the same QQ message.
func (a *Adapter) SendSequencedReply(ctx context.Context, event bridge.Event, text string, sequence int) (bridge.Delivery, string) {
	payload := map[string]any{"msg_type": 0, "content": text}
	if event.ID != "" {
		payload["msg_id"], payload["msg_seq"] = event.ID, sequence
	}
	if event.MessageIndex != "" {
		payload["message_reference"] = map[string]string{"message_id": event.MessageIndex}
	}
	var reply struct {
		ExtInfo struct {
			Reference string `json:"ref_idx"`
		} `json:"ext_info"`
	}
	result := deliveryError(a.api(ctx, "POST", messages(event.Group), payload, &reply))
	return result, reply.ExtInfo.Reference
}

func (a *Adapter) SendGIF(ctx context.Context, group string, gif []byte, replyID, caption string) bridge.Delivery {
	var upload struct {
		FileInfo string `json:"file_info"`
	}
	payload := map[string]any{"file_type": 1, "file_data": base64.StdEncoding.EncodeToString(gif), "srv_send_msg": false}
	err := a.api(ctx, "POST", "/v2/groups/"+url.PathEscape(group)+"/files", payload, &upload)
	if err != nil {
		return deliveryError(err)
	}
	if upload.FileInfo == "" {
		return bridge.Delivery{Status: "failed", Code: "delivery_rejected"}
	}
	message := map[string]any{"msg_type": 7, "content": caption, "media": map[string]string{"file_info": upload.FileInfo}}
	setReply(message, replyID)
	return deliveryError(a.api(ctx, "POST", messages(group), message, nil))
}
