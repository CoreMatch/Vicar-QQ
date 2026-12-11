package qq

import (
	"context"

	"github.com/CoreMatch/Vicar-Armorial/community"
	"github.com/CoreMatch/Vicar/bridge"
)

func (a *Adapter) SendPanel(ctx context.Context, group string, panel community.Panel, replyID string) bridge.Delivery {
	rows := make([]map[string]any, 0, len(panel.Rows))
	for _, row := range panel.Rows {
		buttons := make([]map[string]any, 0, len(row))
		for _, button := range row {
			action := map[string]any{"permission": map[string]int{"type": 2}, "unsupport_tips": button.Hint}
			style := 0
			if button.URL != "" {
				action["type"], action["data"] = 0, button.URL
			} else {
				action["type"], action["data"], action["enter"] = 2, button.Command, button.Enter
				if button.Enter {
					style = 1
				}
			}
			buttons = append(buttons, map[string]any{
				"id":          button.ID,
				"render_data": map[string]any{"label": button.Label, "visited_label": button.Label, "style": style},
				"action":      action,
			})
		}
		rows = append(rows, map[string]any{"buttons": buttons})
	}
	body := map[string]any{
		"msg_type": 2, "markdown": map[string]string{"content": panel.Markdown},
		"keyboard": map[string]any{"content": map[string]any{"rows": rows}},
	}
	setReply(body, replyID)
	return deliveryError(a.api(ctx, "POST", messages(group), body, nil))
}
