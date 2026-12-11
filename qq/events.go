package qq

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/CoreMatch/Vicar/bridge"
)

var leadingMention = regexp.MustCompile(`^[ \t]*<@!?([^>]+)>[ \t]*`)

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
	event := bridge.Event{
		Group: message.Group, ID: message.ID, Sender: message.Author.MemberID, Bot: message.Author.Bot,
		Plain: (len(message.MessageType) == 0 || string(message.MessageType) == "0") &&
			len(message.Attachments) == 0 && len(message.Elements) == 0 &&
			(len(message.Ark) == 0 || string(message.Ark) == "null" || string(message.Ark) == "false"),
	}
	for _, extension := range message.Scene.Ext {
		name, value, found := strings.Cut(extension, "=")
		if found && strings.TrimSpace(name) == "ref_msg_idx" && strings.TrimSpace(value) != "" {
			event.Plain = false
		}
	}
	if message.Content != nil {
		event.Content = *message.Content
	}
	match := leadingMention.FindStringSubmatch(event.Content)
	if match == nil {
		event.Mentioned = at
		return event, true
	}
	self := at && len(message.Mentions) == 0
	for _, mention := range message.Mentions {
		if mention.Self && (mention.ID == match[1] || mention.MemberID == match[1]) {
			self = true
			break
		}
	}
	if self {
		event.Mentioned = true
		event.Content = event.Content[len(match[0]):]
	}
	return event, true
}
