package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	sdk "github.com/thingspanel/device-connector-sdk-go"
)

type pluginHandler struct {
	info           sdk.ConnectorInfo
	mu             sync.RWMutex
	bound          map[string]map[string]any
	tokens         map[string]string
	clients        map[string]mqtt.Client
	reconcile      chan struct{}
	wake           chan struct{}
	commandSubs    map[string]mqtt.Client
	commandMu      sync.Mutex
	commandLocks   map[string]*sync.Mutex
	commandResults map[string]map[string]*commandOutcome
}

func newPluginHandler(info sdk.ConnectorInfo) *pluginHandler {
	return &pluginHandler{info: info, bound: map[string]map[string]any{}, tokens: map[string]string{}, clients: map[string]mqtt.Client{}, reconcile: make(chan struct{}, 1), wake: make(chan struct{}, 1), commandSubs: map[string]mqtt.Client{}, commandLocks: map[string]*sync.Mutex{}, commandResults: map[string]map[string]*commandOutcome{}}
}
func (h *pluginHandler) FormConfig(ctx context.Context) (sdk.FormConfig, error) {
	return h.FormConfigFor(ctx, sdk.FormConfigRequest{})
}
func (h *pluginHandler) FormConfigFor(_ context.Context, req sdk.FormConfigRequest) (sdk.FormConfig, error) {
	if req.FormType == "CFG" {
		return sdk.FormConfig{Schema: map[string]any{"type": "object", "title": "门禁点配置", "properties": map[string]any{}}}, nil
	}
	props := map[string]any{
		"base_url":         map[string]any{"type": "string", "title": "门禁设备地址", "description": "例如 https://192.0.2.10"},
		"username":         map[string]any{"type": "string", "title": "只读账号"},
		"password":         map[string]any{"type": "string", "title": "密码", "inputType": "password"},
		"door_ids":         map[string]any{"type": "string", "title": "门编号", "description": "逗号分隔，例如 1,2。请填写设备已确认的 door ID"},
		"poll_seconds":     map[string]any{"type": "integer", "title": "采集周期（秒）", "default": 30, "minimum": 10, "maximum": 3600},
		"lookback_seconds": map[string]any{"type": "integer", "title": "历史事件补查窗口（秒）", "default": 300, "minimum": 30, "maximum": 86400},
		"timeout_ms":       map[string]any{"type": "integer", "title": "请求超时（毫秒）", "default": 8000, "minimum": 500, "maximum": 60000},
		"control_enabled":  map[string]any{"type": "boolean", "title": "允许远程门控制（默认关闭）", "default": false, "description": "仅在完成现场安全评估后显式开启；绑定设备范围内通过设备 MQTT 命令主题控制"},
	}
	return sdk.FormConfig{Schema: map[string]any{"type": "object", "title": "海康 ISAPI 门禁接入点", "required": []string{"base_url", "username", "password", "door_ids"}, "properties": props}}, nil
}
func (h *pluginHandler) RawFormDataFor(_ context.Context, req sdk.FormConfigRequest) (any, bool, error) {
	if req.FormType == "VCRT" {
		return map[string]any{}, true, nil
	}
	return nil, false, nil
}
func (h *pluginHandler) ListDevices(ctx context.Context, req sdk.DeviceListRequest) (sdk.DeviceListResponse, error) {
	cfg, err := parseVoucher(req.Voucher)
	if err != nil {
		return sdk.DeviceListResponse{}, err
	}
	c, err := clientFromConfig(cfg)
	if err != nil {
		return sdk.DeviceListResponse{}, err
	}
	ids, err := doorIDs(cfg)
	if err != nil {
		return sdk.DeviceListResponse{}, err
	}
	list := make([]sdk.DiscoveredDevice, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		d, e := c.ReadDoor(ctx, id)
		if e != nil {
			return sdk.DeviceListResponse{}, fmt.Errorf("read door %s: %w", id, e)
		}
		if seen[d.ID] {
			continue
		}
		seen[d.ID] = true
		name := d.Name
		if name == "" {
			name = "Door " + d.ID
		}
		pc, _ := json.Marshal(map[string]any{"remote_id": d.ID})
		list = append(list, sdk.DiscoveredDevice{DeviceName: name, DeviceNumber: stableDeviceNumber(req.ServiceIdentifier, stringValue(cfg["base_url"]), d.ID), Description: "Hikvision ISAPI access point; read-only", ProtocolConfig: string(pc)})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].DeviceNumber < list[j].DeviceNumber })
	page, size := req.Page, req.PageSize
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 50
	}
	start := (page - 1) * size
	if start >= len(list) {
		return sdk.DeviceListResponse{Total: len(list), List: []sdk.DiscoveredDevice{}}, nil
	}
	end := min(start+size, len(list))
	return sdk.DeviceListResponse{Total: len(list), List: list[start:end]}, nil
}
func (h *pluginHandler) OnDeviceAdd(_ context.Context, req sdk.DeviceAddRequest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropClientLocked(req.DeviceID)
	h.bound[req.DeviceID] = cloneMap(req.DeviceConfig)
	h.tokens[req.DeviceID] = req.AccessToken
	select {
	case h.wake <- struct{}{}:
	default:
	}
	return nil
}
func (h *pluginHandler) OnConfigUpdate(_ context.Context, req sdk.ConfigUpdateRequest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropClientLocked(req.DeviceID)
	h.bound[req.DeviceID] = cloneMap(req.DeviceConfig)
	select {
	case h.wake <- struct{}{}:
	default:
	}
	return nil
}
func (h *pluginHandler) OnDeviceDelete(_ context.Context, req sdk.DeviceDeleteRequest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropClientLocked(req.DeviceID)
	delete(h.bound, req.DeviceID)
	delete(h.tokens, req.DeviceID)
	delete(h.commandSubs, req.DeviceID)
	h.commandMu.Lock()
	delete(h.commandResults, req.DeviceID)
	delete(h.commandLocks, req.DeviceID)
	h.commandMu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
	return nil
}
func (h *pluginHandler) OnEvent(context.Context, sdk.EventNotification) error {
	select {
	case h.reconcile <- struct{}{}:
	default:
	}
	return nil
}
func (h *pluginHandler) dropClientLocked(id string) {
	if c := h.clients[id]; c != nil {
		c.Disconnect(250)
		delete(h.clients, id)
	}
}
func (h *pluginHandler) snapshot() (map[string]map[string]any, map[string]string) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	cfg := map[string]map[string]any{}
	tok := map[string]string{}
	for id, c := range h.bound {
		cfg[id] = cloneMap(c)
		tok[id] = h.tokens[id]
	}
	return cfg, tok
}
func (h *pluginHandler) runTelemetry(ctx context.Context) {
	for {
		configs, _ := h.snapshot()
		seconds := 30
		for _, cfg := range configs {
			if n, _ := integer(cfg["poll_seconds"]); n >= 10 && (seconds == 30 || n < seconds) {
				seconds = n
			}
		}
		timer := time.NewTimer(time.Duration(seconds) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			h.mu.Lock()
			for id := range h.clients {
				h.dropClientLocked(id)
			}
			h.mu.Unlock()
			return
		case <-h.wake:
			timer.Stop()
			h.publishTelemetry(ctx)
		case <-timer.C:
			h.publishTelemetry(ctx)
		}
	}
}
func (h *pluginHandler) publishTelemetry(ctx context.Context) {
	configs, tokens := h.snapshot()
	if h.info.MQTTBroker == "" {
		return
	}
	for id, cfg := range configs {
		if ctx.Err() != nil {
			return
		}
		remote := stringValue(cfg["remote_id"])
		if remote == "" {
			continue
		}
		c, err := clientFromConfig(cfg)
		if err != nil {
			h.publishStatus(id, tokens[id], false)
			continue
		}
		if m := h.mqttClient(id, tokens[id]); m != nil {
			h.ensureCommandSubscription(id, tokens[id], configs[id], m)
		}
		call, cancel := context.WithTimeout(ctx, 20*time.Second)
		door, err := c.ReadDoor(call, remote)
		if err != nil {
			cancel()
			h.publishStatus(id, tokens[id], false)
			continue
		}
		now := time.Now()
		lookback := 300
		if n, e := integer(cfg["lookback_seconds"]); e == nil && n > 0 {
			lookback = n
		}
		events, err := c.SearchEvents(call, now.Add(-time.Duration(lookback)*time.Second), now, 100, 100)
		cancel()
		if err != nil {
			h.publishStatus(id, tokens[id], false)
			continue
		}
		metrics := map[string]any{"reachable": true, "door_id": door.ID, "magnetic_type": door.MagneticType, "event_count": 0}
		if door.Name != "" {
			metrics["door_name"] = door.Name
		}
		count := 0
		for _, ev := range events {
			if ev.DoorID != remote {
				continue
			}
			count++
			if ev.Time != "" {
				metrics["last_event_time"] = ev.Time
			}
			metrics["last_event_major"] = ev.Major
			metrics["last_event_minor"] = ev.Minor
			if ev.SerialNo != 0 {
				metrics["last_event_serial_no"] = ev.SerialNo
			}
		}
		metrics["event_count"] = count
		payload, e := json.Marshal(metrics)
		if e != nil {
			continue
		}
		if m := h.mqttClient(id, tokens[id]); m != nil {
			t := m.Publish("devices/telemetry", 0, false, payload)
			if t.WaitTimeout(5*time.Second) && t.Error() == nil {
				h.publishStatus(id, tokens[id], true)
			}
		}
	}
}
func (h *pluginHandler) publishStatus(id, token string, online bool) {
	if m := h.mqttClient(id, token); m != nil {
		b := []byte("0")
		if online {
			b = []byte("1")
		}
		t := m.Publish("devices/status/"+id, 0, false, b)
		t.WaitTimeout(3 * time.Second)
	}
}
func (h *pluginHandler) mqttClient(id, token string) mqtt.Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	if token == "" || h.tokens[id] != token {
		return nil
	}
	if c := h.clients[id]; c != nil {
		if c.IsConnected() {
			return c
		}
		c.Disconnect(250)
		delete(h.clients, id)
	}
	opts := mqtt.NewClientOptions().AddBroker(h.info.MQTTBroker).SetClientID("hikvision-isapi-" + id).SetUsername(token).SetConnectTimeout(5 * time.Second).SetAutoReconnect(false)
	if p := stringValue(h.bound[id]["_tp_password"]); p != "" {
		opts.SetPassword(p)
	}
	c := mqtt.NewClient(opts)
	t := c.Connect()
	if !t.WaitTimeout(6*time.Second) || t.Error() != nil {
		return nil
	}
	h.clients[id] = c
	return c
}
func clientFromConfig(cfg map[string]any) (*Client, error) {
	timeout := 8 * time.Second
	if n, e := integer(cfg["timeout_ms"]); e == nil && n > 0 {
		timeout = time.Duration(n) * time.Millisecond
	}
	return NewClient(stringValue(cfg["base_url"]), stringValue(cfg["username"]), stringValue(cfg["password"]), timeout)
}
func doorIDs(cfg map[string]any) ([]string, error) {
	raw := stringValue(cfg["door_ids"])
	if raw == "" {
		return nil, errors.New("door_ids is required")
	}
	seen := map[string]bool{}
	out := []string{}
	for _, s := range strings.Split(raw, ",") {
		id := strings.TrimSpace(s)
		if id == "" {
			continue
		}
		if _, e := strconv.Atoi(id); e != nil {
			return nil, fmt.Errorf("invalid door ID %q", id)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("door_ids is empty")
	}
	return out, nil
}
func stableDeviceNumber(service, voucher, door string) string {
	sum := sha256.Sum256([]byte(service + "|" + voucher + "|" + door))
	return fmt.Sprintf("hik-%x", sum[:12])
}
func parseVoucher(raw string) (map[string]any, error) {
	var cfg map[string]any
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, fmt.Errorf("invalid service voucher: %w", err)
	}
	return cfg, nil
}
func stringValue(v any) string { s, _ := v.(string); return strings.TrimSpace(s) }
func integer(v any) (int, error) {
	switch n := v.(type) {
	case int:
		return n, nil
	case int64:
		return int(n), nil
	case float64:
		return int(n), nil
	case json.Number:
		return strconv.Atoi(n.String())
	case string:
		return strconv.Atoi(strings.TrimSpace(n))
	}
	return 0, fmt.Errorf("not an integer")
}
func cloneMap(m map[string]any) map[string]any {
	o := map[string]any{}
	for k, v := range m {
		o[k] = v
	}
	return o
}

func runPlugin() error {
	info := sdk.FromEnv()
	if info.ServiceIdentifier == "" || info.InstanceID == "" {
		return errors.New("CONNECTOR_SERVICE_IDENTIFIER and CONNECTOR_INSTANCE_ID are required")
	}
	h := newPluginHandler(info)
	server := sdk.NewServer(info, h)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go h.runTelemetry(ctx)
	go startPluginReconciliation(ctx, server.Platform(), h)
	return server.Run(ctx)
}
