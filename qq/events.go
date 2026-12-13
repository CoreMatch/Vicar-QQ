package qq

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/CoreMatch/Vicar/bridge"
)

var leadingMention = regexp.MustCompile(`^[ \t]*<@!?([^>]+)>[ \t]*`)
var mentionMarker = regexp.MustCompile(`<@!?([^>]+)>`)

type groupMessage struct {
	ID          string            `json:"id"`
	Group       string            `json:"group_openid"`
	Content     *string           `json:"content"`
	MessageType json.RawMessage   `json:"message_type"`
	Attachments []json.RawMessage `json:"attachments"`
	Elements    []json.RawMessage `json:"msg_elements"`
	Ark         json.RawMessage   `json:"ark_data"`
	Scene       struct {
		Ext []string `json:"ext"`
	} `json:"message_scene"`
	Author *struct {
		MemberID string `json:"member_openid"`
		Nickname string `json:"nickname"`
		Bot      bool   `json:"bot"`
	} `json:"author"`
	Mentions []struct {
		ID       string `json:"id"`
		MemberID string `json:"member_openid"`
		Self     bool   `json:"is_you"`
	} `json:"mentions"`
}

func normalized(kind string, raw json.RawMessage) (bridge.Event, bool) {
	at := kind == "GROUP_AT_MESSAGE_CREATE"
	if !at && kind != "GROUP_MESSAGE_CREATE" {
		return bridge.Event{}, false
	}
	var message groupMessage
	if err := json.Unmarshal(raw, &message); err != nil || message.Author == nil ||
		message.ID == "" || message.Group == "" || (message.Content == nil && !at) {
		return bridge.Event{}, false
	}
	event := bridge.Event{Group: message.Group, ID: message.ID, Sender: message.Author.MemberID,
		SenderName: message.Author.Nickname, Bot: message.Author.Bot}
	for _, extension := range message.Scene.Ext {
		name, value, found := strings.Cut(extension, "=")
		if !found {
			continue
		}
		switch strings.TrimSpace(name) {
		case "msg_idx":
			event.MessageIndex = strings.TrimSpace(value)
		case "ref_msg_idx":
			event.Reference = strings.TrimSpace(value)
		}
	}
	kindText := len(message.MessageType) == 0 || string(message.MessageType) == "0"
	textOnly := len(message.Attachments) == 0 &&
		(len(message.Ark) == 0 || string(message.Ark) == "null" || string(message.Ark) == "false")
	event.Quoted = textOnly && (string(message.MessageType) == "103" || (kindText && event.Reference != ""))
	if event.Quoted && len(message.Elements) == 1 {
		var element struct{ Content string }
		if json.Unmarshal(message.Elements[0], &element) == nil {
			event.QuotedText = quotedMessageText(element.Content)
		}
	}
	event.Plain = textOnly && kindText && !event.Quoted && len(message.Elements) == 0
	if message.Content != nil {
		event.Content = *message.Content
	}
	match := leadingMention.FindStringSubmatch(event.Content)
	if at && len(message.Mentions) == 0 {
		event.Mentioned = true
		if match != nil {
			event.Content = event.Content[len(match[0]):]
		} else if markers := mentionMarker.FindAllStringIndex(event.Content, 2); len(markers) == 1 {
			start, end := markers[0][0], markers[0][1]
			event.Content = event.Content[:start] + event.Content[end:]
		}
		return event, true
	}
	if mentionMarker.FindStringIndex(event.Content) == nil {
		event.Mentioned = at
		return event, true
	}
	event.Content = mentionMarker.ReplaceAllStringFunc(event.Content, func(marker string) string {
		id := marker[2 : len(marker)-1]
		id = strings.TrimPrefix(id, "!")
		for _, mention := range message.Mentions {
			if mention.Self && (mention.ID == id || mention.MemberID == id) {
				event.Mentioned = true
				return ""
			}
		}
		return marker
	})
	if event.Mentioned {
		event.Content = strings.TrimLeft(event.Content, " \t")
	}
	return event, true
}

func quotedMessageText(content string) string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	text, found := strings.CutPrefix(content, "=== 消息 1 ===\n[消息内容]")
	if !found || strings.Contains(text, "\n=== 消息 ") {
		return ""
	}
	text, _, found = strings.Cut(text, "\n[消息类型]")
	if !found {
		return ""
	}
	return strings.TrimSpace(text)
}
