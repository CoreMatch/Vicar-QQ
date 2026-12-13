package qq

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CoreMatch/Vicar/bridge"
	"github.com/gorilla/websocket"
)

type session struct {
	id       string
	sequence *int64
}

type packet struct {
	ID       string          `json:"id"`
	Op       int             `json:"op"`
	Data     json.RawMessage `json:"d"`
	Sequence *int64          `json:"s"`
	Kind     string          `json:"t"`
}

func (a *Adapter) Run(ctx context.Context, admit func(bridge.Event)) error {
	ctx, cancel := context.WithCancel(ctx)
	var pages sync.WaitGroup
	defer func() {
		cancel()
		pages.Wait()
	}()
	pageSlots := make(chan struct{}, 8)
	interaction := func(event packet) {
		if a.portalPageHandler == nil {
			return
		}
		click, id, valid := parsePortalPageClick(event)
		if !valid {
			return
		}
		select {
		case pageSlots <- struct{}{}:
			pages.Go(func() {
				defer func() { <-pageSlots }()
				a.handlePortalPageClick(ctx, click, id)
			})
		default:
			slog.Warn("QQ Portal button queue is full")
		}
	}
	var session session
	delay := time.Second
	for ctx.Err() == nil {
		err := a.connect(ctx, &session, admit, interaction)
		wasReady := a.ready.Swap(false)
		if ctx.Err() != nil {
			break
		}
		var status *responseError
		if errors.As(err, &status) && (status.status == 400 || status.status == 401 || status.status == 403) {
			return status
		}
		if err != nil {
			slog.Warn("QQ gateway reconnecting", "error_type", errorType(err))
		}
		if wasReady {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay + time.Duration(rand.IntN(500))*time.Millisecond):
		}
		delay = min(2*delay, 30*time.Second)
	}
	return nil
}

func errorType(err error) string {
	var closed *websocket.CloseError
	if errors.As(err, &closed) {
		return "close " + strconv.Itoa(closed.Code)
	}
	return "connection error"
}

func (a *Adapter) connect(ctx context.Context, state *session, admit func(bridge.Event), interaction func(packet)) error {
	var gateway struct {
		URL string `json:"url"`
	}
	if err := a.api(ctx, "GET", "/gateway", nil, &gateway); err != nil {
		return err
	}
	endpoint, err := url.Parse(gateway.URL)
	if err != nil || endpoint.Scheme != "wss" || endpoint.User != nil ||
		(endpoint.Hostname() != "qq.com" && !strings.HasSuffix(endpoint.Hostname(), ".qq.com")) {
		return errors.New("invalid QQ gateway URL")
	}
	dialer := websocket.Dialer{HandshakeTimeout: 8 * time.Second}
	conn, res, err := dialer.DialContext(ctx, endpoint.String(), nil)
	if err != nil {
		if res != nil {
			res.Body.Close()
		}
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	return a.loop(ctx, conn, state, admit, interaction)
}

func (a *Adapter) loop(ctx context.Context, conn *websocket.Conn, state *session, admit func(bridge.Event), interaction func(packet)) error {
	conn.SetReadLimit(2 * 1024 * 1024)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	var hello packet
	if err := conn.ReadJSON(&hello); err != nil {
		return err
	}
	interval, err := heartbeatInterval(hello)
	if err != nil {
		return err
	}
	token, err := a.accessToken(ctx)
	if err != nil {
		return err
	}
	var op int
	identify := map[string]any{"token": "QQBot " + token}
	if state.id == "" || state.sequence == nil {
		op = 2
		intents := 1 << 25
		if a.portalPageHandler != nil {
			intents |= 1 << 26
		}
		identify["intents"], identify["shard"] = intents, [2]int{0, 1}
	} else {
		op = 6
		identify["session_id"], identify["seq"] = state.id, *state.sequence
	}
	write := func(op int, data any) error {
		if err := conn.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
			return err
		}
		return conn.WriteJSON(map[string]any{"op": op, "d": data})
	}
	if err := write(op, identify); err != nil {
		return err
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	connection, stop := context.WithCancel(ctx)
	defer stop()
	received := make(chan packet)
	readErr := make(chan error, 1)
	go func() {
		for {
			var event packet
			if err := conn.ReadJSON(&event); err != nil {
				readErr <- err
				return
			}
			select {
			case received <- event:
			case <-connection.Done():
				return
			}
		}
	}()
	first := time.NewTimer(time.Duration(rand.Int64N(int64(interval))))
	defer first.Stop()
	pending := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-readErr:
			var closed *websocket.CloseError
			if errors.As(err, &closed) {
				switch closed.Code {
				case 4007, 4009:
					*state = session{}
				case 4004, 4013, 4014, 4914:
					return &responseError{status: 403, code: closed.Code}
				}
			}
			return err
		case <-first.C:
			if pending {
				return errors.New("QQ heartbeat acknowledgement timed out")
			}
			if err := write(1, state.sequence); err != nil {
				return err
			}
			pending = true
			first.Reset(interval)
		case event := <-received:
			if event.Sequence != nil {
				state.sequence = event.Sequence
			}
			switch event.Op {
			case 1:
				if err := write(1, state.sequence); err != nil {
					return err
				}
				pending = true
			case 7:
				return errors.New("QQ gateway requested reconnect")
			case 9:
				if string(event.Data) != "true" {
					*state = session{}
				}
				return errors.New("QQ session invalidated")
			case 11:
				pending = false
			case 0:
				switch event.Kind {
				case "READY":
					var ready struct {
						Session string `json:"session_id"`
					}
					if err := json.Unmarshal(event.Data, &ready); err != nil || ready.Session == "" {
						return errors.New("invalid QQ READY event")
					}
					state.id = ready.Session
					a.ready.Store(true)
				case "RESUMED":
					a.ready.Store(true)
				case "INTERACTION_CREATE":
					interaction(event)
				default:
					if message, ok := normalized(event.Kind, event.Data); ok {
						admit(message)
					}
				}
			}
		}
	}
}

func heartbeatInterval(hello packet) (time.Duration, error) {
	var data struct {
		Interval json.RawMessage `json:"heartbeat_interval"`
	}
	if hello.Op != 10 || json.Unmarshal(hello.Data, &data) != nil {
		return 0, errors.New("invalid QQ HELLO")
	}
	ms, err := strconv.ParseInt(strings.Trim(string(data.Interval), `"`), 10, 64)
	if err != nil || ms < 1000 || ms > 300000 {
		return 0, errors.New("invalid QQ heartbeat interval")
	}
	return time.Duration(ms) * time.Millisecond, nil
}
