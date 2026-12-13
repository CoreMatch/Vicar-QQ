package qq

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/CoreMatch/Vicar/bridge"
)

const portalPageButton = "pybot-page"

func (a *Adapter) SetPortalPageHandler(handler func(context.Context, string, string, string) (int, func(context.Context))) {
	a.portalPageHandler = handler
}

func (a *Adapter) SendPortalPage(ctx context.Context, group, id string, interaction bool, sequence int, text, token, locale string) (bridge.Delivery, string) {
	body := map[string]any{"msg_type": 0, "content": text, "msg_seq": sequence}
	if interaction {
		body["event_id"] = id
	} else {
		body["msg_id"] = id
	}
	if token != "" {
		label, heading, unsupported := "继续查看", "PyBot 原文还有后续。", "当前客户端不支持此按钮"
		if locale == "en" {
			label, heading, unsupported = "Continue reading", "More PyBot output is available.", "This client does not support this button"
		}
		body["msg_type"] = 2
		delete(body, "content")
		body["markdown"] = map[string]string{"content": heading}
		body["keyboard"] = map[string]any{"content": map[string]any{"rows": []any{
			map[string]any{"buttons": []any{map[string]any{
				"id":          portalPageButton,
				"render_data": map[string]any{"label": label, "visited_label": label, "style": 1},
				"action": map[string]any{"type": 1, "permission": map[string]int{"type": 2},
					"data": token, "unsupport_tips": unsupported},
			}}},
		}}}
	}
	var reply struct {
		ExtInfo struct {
			Reference string `json:"ref_idx"`
		} `json:"ext_info"`
	}
	result := deliveryError(a.api(ctx, "POST", messages(group), body, &reply))
	return result, reply.ExtInfo.Reference
}

type portalPageClick struct {
	ID       string `json:"id"`
	Type     int    `json:"type"`
	Scene    string `json:"scene"`
	ChatType int    `json:"chat_type"`
	Group    string `json:"group_openid"`
	Member   string `json:"group_member_openid"`
	Data     struct {
		Resolved struct {
			ButtonID string `json:"button_id"`
			Token    string `json:"button_data"`
		} `json:"resolved"`
	} `json:"data"`
}

func parsePortalPageClick(event packet) (portalPageClick, string, bool) {
	var click portalPageClick
	if json.Unmarshal(event.Data, &click) != nil || click.ID == "" || click.Type != 11 ||
		(click.Scene != "" && click.Scene != "group") ||
		(click.Scene == "" && click.ChatType != 1) || click.Group == "" || click.Member == "" ||
		click.Data.Resolved.ButtonID != portalPageButton || !strings.HasPrefix(click.Data.Resolved.Token, portalPageButton+":") {
		return portalPageClick{}, "", false
	}
	id := event.ID
	if id == "" {
		id = "INTERACTION_CREATE:" + click.ID
	}
	return click, id, true
}

func (a *Adapter) handlePortalPageClick(ctx context.Context, click portalPageClick, eventID string) {
	ack, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	code, deliver := a.portalPageHandler(ack, click.Group, eventID, click.Data.Resolved.Token)
	if err := a.api(ack, "PUT", "/interactions/"+url.PathEscape(click.ID), map[string]int{"code": code}, nil); err != nil {
		slog.Warn("QQ Portal button acknowledgement failed", "error_type", errorType(err))
	}
	if deliver != nil {
		deliver(ctx)
	}
}
