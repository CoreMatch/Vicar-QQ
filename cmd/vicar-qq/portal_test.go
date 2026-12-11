package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CoreMatch/Vicar/bridge"
	"github.com/CoreMatch/Vicar/bridgeapi"
)

type portalTestFeature struct{ bridge.Feature }

func (portalTestFeature) Close() {}

type portalTestAdapter struct {
	bridge.Adapter
	replies chan bridge.Event
}

func (portalTestAdapter) Instance() string { return "test-bot" }

func (a portalTestAdapter) Send(_ context.Context, group, text, replyID string) bridge.Delivery {
	a.replies <- bridge.Event{Group: group, Content: text, ID: replyID}
	return bridge.Delivery{Status: "delivered"}
}

func TestPortalMentionSubmitsOnceAndRepliesToSource(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var payload struct {
			Messages []struct {
				ID, Role string
				Parts    []struct{ Type, Text string }
			}
		}
		if err := bridgeapi.Decode(r.Body, 8192, &payload); err != nil {
			t.Error(err)
		} else if len(payload.Messages) != 1 || len(payload.Messages[0].ID) != 64 ||
			payload.Messages[0].Role != "user" || len(payload.Messages[0].Parts) != 1 ||
			payload.Messages[0].Parts[0].Type != "text" || payload.Messages[0].Parts[0].Text != "你好" {
			t.Errorf("unexpected Portal Chat request: %+v", payload)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/chat" || r.Header.Get("Accept-Language") != "zh-CN" {
			t.Errorf("unexpected request metadata: %s %s %s", r.Method, r.URL.Path, r.Header.Get("Accept-Language"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"reasoning-delta\",\"delta\":\"hidden\"}\n\n" +
			"data: {\"type\":\"text-delta\",\"delta\":\"你好\"}\n\n" +
			"data: {\"type\":\"text-delta\",\"delta\":\"！\"}\n\n" +
			"data: {\"type\":\"finish\",\"finishReason\":\"stop\"}\n\n" +
			"data: [DONE]\n\n"))
	}))
	defer server.Close()
	db, closeDB, err := bridgeapi.OpenSQLite(":memory:", "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	adapter := portalTestAdapter{replies: make(chan bridge.Event, 2)}
	register := withPortalChat(func(bridge.Dependencies) (bridge.Feature, error) {
		return portalTestFeature{}, nil
	}, map[string]string{"community": server.URL + "/api/chat"})
	feature, err := register(bridge.Dependencies{
		DB: db, Adapter: adapter, Groups: map[string]bridge.Group{"community": {Locale: "zh-CN"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer feature.Close()
	portal := feature.(*portalChat)
	event := bridge.Event{Group: "qq-group", ID: "message"}
	portal.AdmitMention(event, "other", "你好")
	portal.AdmitMention(event, "community", " 你好 ")
	portal.AdmitMention(event, "community", "你好")
	portal.wg.Wait()
	if requests.Load() != 1 || len(adapter.replies) != 1 {
		t.Fatalf("expected one request and reply, got %d requests and %d replies", requests.Load(), len(adapter.replies))
	}
	if reply := <-adapter.replies; reply.Group != event.Group || reply.ID != event.ID || reply.Content != "你好！" {
		t.Fatalf("unexpected QQ reply: %+v", reply)
	}
}

func TestPortalAnswerRejectsIncompleteStreams(t *testing.T) {
	for _, stream := range []string{
		"data: {\"type\":\"text-delta\",\"delta\":\"partial\"}\n",
		"data: {\"type\":\"text-delta\",\"delta\":\"partial\"}\ndata: {\"type\":\"error\"}\ndata: [DONE]\n",
		"data: [DONE]\n",
	} {
		if text, err := portalAnswer(strings.NewReader(stream)); err == nil || text != "" {
			t.Fatalf("unexpected Portal Chat answer %q, %v", text, err)
		}
	}
}
