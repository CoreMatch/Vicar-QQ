package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/CoreMatch/Vicar/bridge"
	"github.com/CoreMatch/Vicar/bridgeapi"
)

type portalChat struct {
	bridge.Feature
	db      *sql.DB
	adapter bridge.Adapter
	groups  map[string]bridge.Group
	routes  map[string]string
	client  *http.Client
	ctx     context.Context
	cancel  context.CancelFunc
	slots   chan struct{}
	wg      sync.WaitGroup
}

func withPortalChat(register bridge.FeatureRegistrar, routes map[string]string) bridge.FeatureRegistrar {
	return func(deps bridge.Dependencies) (bridge.Feature, error) {
		if _, err := deps.DB.Exec("CREATE TABLE IF NOT EXISTS portal_mention (id TEXT PRIMARY KEY, admitted INTEGER NOT NULL)"); err != nil {
			return nil, err
		}
		feature, err := register(deps)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithCancel(context.Background())
		return &portalChat{
			Feature: feature, db: deps.DB, adapter: deps.Adapter, groups: deps.Groups, routes: routes,
			client: bridgeapi.Client(125 * time.Second), ctx: ctx, cancel: cancel, slots: make(chan struct{}, 4),
		}, nil
	}
}

func (p *portalChat) AdmitMention(event bridge.Event, destination, text string) {
	endpoint := p.routes[destination]
	text = bridge.PlainText(text)
	if endpoint == "" || text == "" {
		return
	}
	select {
	case p.slots <- struct{}{}:
	default:
		return
	}
	p.wg.Go(func() {
		defer func() { <-p.slots }()
		identity, _ := json.Marshal([]string{p.adapter.Instance(), event.Group, event.ID})
		id := bridgeapi.Fingerprint(string(identity))
		row, err := p.db.ExecContext(p.ctx, "INSERT OR IGNORE INTO portal_mention VALUES (?,?)", id, time.Now().UnixMilli())
		if err != nil {
			if p.ctx.Err() == nil {
				slog.Warn("Could not admit Portal Chat mention")
			}
			return
		}
		if count, _ := row.RowsAffected(); count == 0 {
			return
		}
		locale := p.groups[destination].Locale
		answer, err := p.ask(endpoint, id, text, locale)
		if p.ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("Portal Chat request failed", "error", err)
			answer = "Samuel Portal Chat 暂时无法回答，请稍后再试。"
			if locale == "en" {
				answer = "Samuel Portal Chat is temporarily unavailable. Please try again shortly."
			}
		}
		if result := p.adapter.Send(p.ctx, event.Group, answer, event.ID); result.Status != "delivered" {
			slog.Warn("Portal Chat reply delivery failed", "status", result.Status, "code", result.Code)
		}
	})
}

func (p *portalChat) Cleanup(now time.Time) error {
	if _, err := p.db.Exec("DELETE FROM portal_mention WHERE admitted<=?", now.Add(-24*time.Hour).UnixMilli()); err != nil {
		return err
	}
	return p.Feature.Cleanup(now)
}

func (p *portalChat) Close() {
	p.cancel()
	p.wg.Wait()
	p.Feature.Close()
}

func (p *portalChat) ask(endpoint, id, question, locale string) (string, error) {
	type part struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	type message struct {
		ID    string `json:"id"`
		Role  string `json:"role"`
		Parts []part `json:"parts"`
	}
	body, err := json.Marshal(map[string][]message{
		"messages": {{ID: id, Role: "user", Parts: []part{{Type: "text", Text: question}}}},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(p.ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", errors.New("could not create Portal Chat request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Accept-Language", locale)
	res, err := p.client.Do(req)
	if err != nil {
		return "", errors.New("Portal Chat connection failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		return "", fmt.Errorf("unexpected Portal Chat response (HTTP %d)", res.StatusCode)
	}
	return portalAnswer(res.Body)
}

func portalAnswer(body io.Reader) (string, error) {
	scanner := bufio.NewScanner(io.LimitReader(body, 1<<20))
	var answer strings.Builder
	for scanner.Scan() {
		line, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "[DONE]" {
			text := strings.Map(func(r rune) rune {
				switch {
				case r == '<':
					return '＜'
				case r == '\n':
					return r
				case unicode.IsControl(r):
					return ' '
				default:
					return r
				}
			}, strings.TrimSpace(answer.String()))
			if runes := []rune(text); len(runes) > 500 {
				text = string(runes[:499]) + "…"
			}
			if text = bridge.PlainText(text); text != "" {
				return text, nil
			}
			break
		}
		var chunk struct {
			Type         string `json:"type"`
			Delta        string `json:"delta"`
			FinishReason string `json:"finishReason"`
		}
		if json.Unmarshal([]byte(line), &chunk) != nil || chunk.Type == "error" || chunk.Type == "abort" || chunk.FinishReason == "error" {
			return "", errors.New("Portal Chat generation failed")
		}
		if chunk.Type == "text-delta" {
			answer.WriteString(chunk.Delta)
		}
	}
	return "", errors.New("Portal Chat did not return a complete answer")
}
