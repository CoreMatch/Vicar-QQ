package qq

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CoreMatch/Vicar/bridge"
	"github.com/CoreMatch/Vicar/bridgeapi"
	"github.com/gorilla/websocket"
)

func TestGroupEvents(t *testing.T) {
	tests := []struct {
		event, fields, text        string
		mentioned, plain, accepted bool
	}{
		{"GROUP_MESSAGE_CREATE", `"content":"/mc status"`, "/mc status", false, true, true},
		{"GROUP_MESSAGE_CREATE", `"content":"<@bot> ha status","mentions":[{"member_openid":"bot","is_you":true}]`, "ha status", true, true, true},
		{"GROUP_AT_MESSAGE_CREATE", `"content":"你好 <@!bot>","mentions":[{"id":"bot","is_you":true}]`, "你好 ", true, true, true},
		{"GROUP_AT_MESSAGE_CREATE", `"content":"你好 <@bot>"`, "你好 ", true, true, true},
		{"GROUP_AT_MESSAGE_CREATE", `"content":"<@!bot> mc status"`, "mc status", true, true, true},
		{"GROUP_AT_MESSAGE_CREATE", `"content":"<@other> /ha status","mentions":[{"id":"other","is_you":false}]`, "<@other> /ha status", false, true, true},
		{"GROUP_AT_MESSAGE_CREATE", `"content":null`, "", true, true, true},
		{"GROUP_MESSAGE_CREATE", `"content":"/ha status","message_type":103`, "/ha status", false, false, true},
		{"GROUP_MESSAGE_CREATE", `"content":"/ha status","message_scene":{"ext":[" ref_msg_idx = 3 "]}`, "/ha status", false, false, true},
		{"C2C_MESSAGE_CREATE", `"content":"/ha status"`, "", false, false, false},
	}
	for _, test := range tests {
		body := `{"id":"one","group_openid":"group","author":{"member_openid":"user"},"message_type":0,` + test.fields + `}`
		got, accepted := normalized(test.event, []byte(body))
		if accepted != test.accepted || got.Plain != test.plain || got.Mentioned != test.mentioned || got.Content != test.text {
			t.Errorf("%s %s: %+v, accepted = %v", test.event, test.fields, got, accepted)
		}
	}
}

func TestQuotedMentionKeepsOnlyTheReplyTextAndIndexes(t *testing.T) {
	raw := `{"id":"one","group_openid":"group","author":{"member_openid":"user"},
		"message_type":103,"content":"<@bot> 怎么绑？","msg_elements":[{"content":"quoted text"}],
		"message_scene":{"ext":["msg_idx=REFIDX_original==","ref_msg_idx=REFIDX_answer==","auth_token=ignored"]}}`
	got, accepted := normalized("GROUP_AT_MESSAGE_CREATE", []byte(raw))
	if !accepted || !got.Mentioned || !got.Quoted || got.Plain || got.Content != "怎么绑？" ||
		got.Reference != "REFIDX_answer==" || got.MessageIndex != "REFIDX_original==" {
		t.Fatalf("unexpected quoted event: %+v, accepted = %v", got, accepted)
	}
	for _, rich := range []string{
		strings.Replace(raw, `"message_type":103`, `"message_type":102`, 1),
		strings.Replace(raw, `"message_type":103`, `"message_type":103,"attachments":[{}]`, 1),
	} {
		event, accepted := normalized("GROUP_AT_MESSAGE_CREATE", []byte(rich))
		if !accepted || event.Quoted || event.Plain {
			t.Fatalf("rich quote accepted as chat text: %+v", event)
		}
	}
}

func TestSendReferencedReplyUsesSeparateQQIndexes(t *testing.T) {
	sequences := make(chan int, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"access_token":"token","expires_in":"120"}`))
			return
		}
		var payload struct {
			ID        string `json:"msg_id"`
			Sequence  int    `json:"msg_seq"`
			Reference struct {
				ID string `json:"message_id"`
			} `json:"message_reference"`
		}
		if err := bridgeapi.Decode(r.Body, 8192, &payload); err != nil {
			t.Error(err)
		} else if payload.ID != "incoming" || payload.Reference.ID != "REFIDX_original" {
			t.Errorf("unexpected QQ reply payload: %+v", payload)
		}
		sequences <- payload.Sequence
		_, _ = w.Write([]byte(`{"id":"outgoing","ext_info":{"ref_idx":"REFIDX_answer"}}`))
	}))
	defer server.Close()
	adapter := New("app", "secret")
	adapter.apiURL, adapter.tokenURL = server.URL, server.URL+"/token"
	event := bridge.Event{
		Group: "group", ID: "incoming", MessageIndex: "REFIDX_original",
	}
	result, ref := adapter.SendReferencedReply(context.Background(), event, "PyBot")
	if result.Status != "delivered" || ref != "REFIDX_answer" {
		t.Fatalf("unexpected delivery result: %+v, reference %q", result, ref)
	}
	for index, reply := range []string{"escalate_model called", "answer"} {
		result, ref = adapter.SendSequencedReply(context.Background(), event, reply, index+2)
		if result.Status != "delivered" || ref != "REFIDX_answer" {
			t.Fatalf("unexpected delivery result: %+v, reference %q", result, ref)
		}
	}
	for want := 1; want <= 3; want++ {
		if got := <-sequences; got != want {
			t.Errorf("QQ reply sequence = %d, want %d", got, want)
		}
	}
}

func TestNestedQuoteKeepsTheOuterReplyText(t *testing.T) {
	raw := []byte(`{"id":"incoming","group_openid":"group","author":{"member_openid":"member"},` +
		`"content":"<@bot> what’s my name","message_type":103,` +
		`"message_scene":{"ext":["ref_msg_idx=TMP_quote"]},` +
		`"msg_elements":[{"content":"=== 消息 1 ===\n[消息内容] 当前消息已分流到 pybot。\n\nNice to meet you, Samuel.\n[消息类型] 引用消息\n[关联消息]\n--- 第1条 ---\n    [消息内容] I am Samuel Cheston."}]}`)
	event, ok := normalized("GROUP_AT_MESSAGE_CREATE", raw)
	if !ok || !event.Quoted || event.Reference != "TMP_quote" || event.Content != "what’s my name" ||
		event.QuotedText != "当前消息已分流到 pybot。\n\nNice to meet you, Samuel." {
		t.Fatalf("unexpected quoted event: %+v, accepted = %v", event, ok)
	}
}

func TestPanelMediaAndActiveSendUseQQV2(t *testing.T) {
	var messages []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"access_token":"token","expires_in":"120"}`))
			return
		}
		if r.Header.Get("Authorization") != "QQBot token" {
			t.Error("missing QQ authorization")
		}
		var body map[string]any
		if err := bridgeapi.Decode(r.Body, 8192, &body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case "/v2/groups/group/files":
			if body["file_data"] != "R0lG" || body["srv_send_msg"] != false {
				t.Errorf("unexpected media body: %+v", body)
			}
			_, _ = w.Write([]byte(`{"file_info":"file"}`))
		case "/v2/groups/group/messages":
			messages = append(messages, body)
			_, _ = w.Write([]byte("{}"))
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	a := New("app", "secret")
	a.apiURL, a.tokenURL = server.URL, server.URL+"/token"
	ctx := context.Background()
	panel := bridge.Panel{Markdown: "**Vicar**", Rows: [][]bridge.Button{{
		{ID: "link", URL: "https://armorial.example/vicar", Hint: "web"},
		{ID: "bind", Command: "绑定", Enter: true},
	}}}
	for _, delivered := range []bridge.Delivery{
		a.SendPanel(ctx, "group", panel, "panel-reply"),
		a.SendGIF(ctx, "group", []byte("GIF"), "media-reply", "caption"),
		a.Send(ctx, "group", "notice", ""),
	} {
		if delivered.Status != "delivered" {
			t.Fatal(delivered)
		}
	}
	if len(messages) != 3 || messages[0]["msg_type"] != float64(2) ||
		messages[0]["msg_id"] != "panel-reply" || messages[1]["msg_id"] != "media-reply" ||
		messages[1]["msg_type"] != float64(7) || messages[2]["msg_id"] != nil {
		t.Fatalf("unexpected send payloads: %+v", messages)
	}
}

func TestGatewayIdentifyAndResume(t *testing.T) {
	for _, resume := range []bool{false, true} {
		state := session{}
		if resume {
			seq := int64(41)
			state = session{"session", &seq}
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upgrader := websocket.Upgrader{}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]int{"heartbeat_interval": 1000}})
			var command struct {
				Op int
				D  map[string]any
			}
			if err := conn.ReadJSON(&command); err != nil {
				t.Error(err)
				return
			}
			kind := "READY"
			if resume {
				kind = "RESUMED"
				if command.Op != 6 || command.D["session_id"] != "session" || command.D["seq"] != float64(41) {
					t.Errorf("unexpected resume: %+v", command)
				}
			} else if command.Op != 2 || command.D["intents"] != float64(1<<25) {
				t.Errorf("unexpected identify: %+v", command)
			}
			_ = conn.WriteJSON(map[string]any{"op": 0, "s": 42, "t": kind, "d": map[string]string{"session_id": "session"}})
			_ = conn.WriteJSON(map[string]any{"op": 0, "s": 43, "t": "GROUP_MESSAGE_CREATE", "d": map[string]any{
				"id": "message", "group_openid": "group", "content": "/mc status", "author": map[string]string{"member_openid": "user"},
			}})
			// Leave the connection open until the client has processed both events.
			for {
				if err := conn.ReadJSON(&command); err != nil {
					return
				}
				if command.Op == 1 {
					_ = conn.WriteJSON(map[string]any{"op": 11})
				}
			}
		}))
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		a := New("app", "secret")
		a.token, a.expires = "token", time.Now().Add(time.Hour)
		ctx, stop := context.WithTimeout(context.Background(), time.Second)
		delivered := false
		err = a.loop(ctx, conn, &state, func(e bridge.Event) {
			delivered = a.Ready() && e.Content == "/mc status"
			stop()
		}, func(packet) {})
		stop()
		_ = conn.Close()
		server.Close()
		if err != nil || !delivered || state.id != "session" || state.sequence == nil || *state.sequence != 43 {
			t.Fatalf("gateway delivery: ready=%t delivered=%t session=%+v, %v", a.Ready(), delivered, state, err)
		}
	}
}
