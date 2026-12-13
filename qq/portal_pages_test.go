package qq

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/CoreMatch/Vicar/bridge"
	"github.com/gorilla/websocket"
)

func TestQQPortalButtonAndCallback(t *testing.T) {
	type request struct {
		method, path string
		body         map[string]any
	}
	var calls []request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		calls = append(calls, request{r.Method, r.URL.Path, body})
		if r.Method == "PUT" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		fmt.Fprint(w, `{"ext_info":{"ref_idx":"reference"}}`)
	}))
	defer server.Close()
	a := New("app", "secret")
	a.apiURL, a.token, a.expires = server.URL, "local", time.Now().Add(time.Hour)
	data := "pybot-page:test-key:1024"
	delivery, reference := a.SendPortalPage(t.Context(), "group", "mention", false, 5, "", data, "zh-CN")
	if delivery.Status != "delivered" || reference != "reference" {
		t.Fatalf("first button: %+v %q", delivery, reference)
	}
	root := calls[0].body
	button := root["keyboard"].(map[string]any)["content"].(map[string]any)["rows"].([]any)[0].(map[string]any)["buttons"].([]any)[0].(map[string]any)
	action := button["action"].(map[string]any)
	if calls[0].path != "/v2/groups/group/messages" || root["msg_id"] != "mention" || root["event_id"] != nil ||
		root["msg_seq"] != float64(5) || root["msg_type"] != float64(2) ||
		button["id"] != "pybot-page" || button["render_data"].(map[string]any)["label"] != "继续查看" ||
		action["type"] != float64(1) || action["data"] != data || action["permission"].(map[string]any)["type"] != float64(2) {
		t.Fatalf("unexpected button body: %#v", root)
	}

	event := packet{ID: "outer-event", Data: json.RawMessage(`{"id":"ack-id","type":11,"scene":"group","group_openid":"group","group_member_openid":"member","data":{"resolved":{"button_id":"pybot-page","button_data":"pybot-page:test-key:1024"}}}`)}
	click, eventID, valid := parsePortalPageClick(event)
	if !valid || eventID != "outer-event" {
		t.Fatalf("callback: %+v %q %t", click, eventID, valid)
	}
	event.ID = ""
	if _, id, valid := parsePortalPageClick(event); !valid || id != "INTERACTION_CREATE:ack-id" {
		t.Fatalf("payload-only callback: %q %t", id, valid)
	}
	event.Data = json.RawMessage(`{"id":"ack-id","type":11,"scene":"c2c","group_openid":"group","group_member_openid":"member","data":{"resolved":{"button_id":"pybot-page","button_data":"pybot-page:test-key:1024"}}}`)
	if _, _, valid := parsePortalPageClick(event); valid {
		t.Fatal("accepted a private-chat callback")
	}
	const original = " 中文🌱\n **原文** \n "
	a.SetPortalPageHandler(func(ctx context.Context, group, id, token string) (int, func(context.Context)) {
		if group != "group" || id != "outer-event" || token != data {
			t.Fatalf("handler input: %q %q %q", group, id, token)
		}
		return 0, func(ctx context.Context) {
			if result, _ := a.SendPortalPage(ctx, group, id, true, 1, original, "", "zh-CN"); result.Status != "delivered" {
				t.Errorf("callback reply failed: %+v", result)
			}
		}
	})
	a.handlePortalPageClick(t.Context(), click, eventID)
	if len(calls) != 3 || calls[1].method != "PUT" || calls[1].path != "/interactions/ack-id" ||
		!reflect.DeepEqual(calls[1].body, map[string]any{"code": float64(0)}) {
		t.Fatalf("callback acknowledgements: %#v", calls)
	}
	if calls[2].path != "/v2/groups/group/messages" || !reflect.DeepEqual(calls[2].body, map[string]any{
		"event_id": "outer-event", "msg_seq": float64(1), "msg_type": float64(0), "content": original,
	}) {
		t.Fatalf("callback page: %#v", calls[2])
	}
}

func TestQQGatewaySubscribesAndDispatchesGroupButton(t *testing.T) {
	const payload = `{"id":"receipt","type":11,"chat_type":1,"group_openid":"group","group_member_openid":"member","data":{"resolved":{"button_id":"pybot-page","button_data":"pybot-page:key:12"}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]int{"heartbeat_interval": 1000}})
		var identify struct {
			Op int
			D  struct{ Intents int }
		}
		if err := conn.ReadJSON(&identify); err != nil || identify.Op != 2 || identify.D.Intents != (1<<25)|(1<<26) {
			t.Errorf("missing button intent: %+v, %v", identify, err)
			return
		}
		_ = conn.WriteJSON(map[string]any{"op": 0, "t": "READY", "d": map[string]string{"session_id": "session"}})
		_ = conn.WriteJSON(packet{ID: "event", Op: 0, Kind: "INTERACTION_CREATE", Data: json.RawMessage(payload)})
		for {
			var heartbeat packet
			if err := conn.ReadJSON(&heartbeat); err != nil {
				return
			}
			if heartbeat.Op == 1 {
				_ = conn.WriteJSON(map[string]any{"op": 11})
			}
		}
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	a := New("app", "secret")
	a.token, a.expires = "local", time.Now().Add(time.Hour)
	a.SetPortalPageHandler(func(context.Context, string, string, string) (int, func(context.Context)) { return 0, nil })
	var delivered bool
	err = a.loop(ctx, conn, &session{}, func(bridge.Event) { t.Error("routed a button as an ordinary message") }, func(event packet) {
		click, id, valid := parsePortalPageClick(event)
		delivered = valid && id == "event" && click.ID == "receipt" && a.Ready()
		cancel()
	})
	if err != nil || !delivered {
		t.Fatalf("gateway button: delivered=%t, error=%v", delivered, err)
	}
}
