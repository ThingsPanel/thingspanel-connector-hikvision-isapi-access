package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	sdk "github.com/thingspanel/device-connector-sdk-go"
)

const commandTopicPrefix = "plugin/hikvision-isapi-access/devices/command/"
const commandPayloadLimit = 1024
const commandCacheLimit = 4096

var commandAtom = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

type commandOutcome struct {
	done chan struct{}
	ok   bool
}
type doorCommand struct {
	Method string
	Params map[string]json.RawMessage
}

func controlOptIn(cfg map[string]any) bool { v, ok := cfg["control_enabled"].(bool); return ok && v }
func controlBinding(cfg map[string]any) bool {
	return stringValue(cfg["_platform_enabled"]) == "enabled" && stringValue(cfg["_platform_active"]) == "active" && commandAtom.MatchString(stringValue(cfg["_platform_device_number"]))
}

func (h *pluginHandler) ensureCommandSubscription(id, token string, cfg map[string]any, m mqtt.Client) {
	if !controlOptIn(cfg) || !controlBinding(cfg) || h.info.ServiceIdentifier != "hikvision-isapi-access" || !m.IsConnected() {
		slog.Info("door command subscription unavailable", "opt_in", controlOptIn(cfg), "binding_valid", controlBinding(cfg), "service_valid", h.info.ServiceIdentifier == "hikvision-isapi-access", "mqtt_connected", m.IsConnected())
		return
	}
	h.commandMu.Lock()
	if h.commandSubs[id] == m {
		h.commandMu.Unlock()
		return
	}
	h.commandMu.Unlock()
	topic := commandTopicPrefix + stringValue(cfg["_platform_device_number"]) + "/+"
	t := m.Subscribe(topic, 1, func(client mqtt.Client, msg mqtt.Message) { go h.handleDoorCommand(id, token, cfg, m, client, msg) })
	if !t.WaitTimeout(5*time.Second) || t.Error() != nil {
		slog.Warn("door command subscription not confirmed")
		return
	}
	grant, ok := t.(*mqtt.SubscribeToken)
	if !ok {
		slog.Warn("door command subscription result unavailable")
		return
	}
	qos, present := grant.Result()[topic]
	if !present || qos > 1 {
		slog.Warn("door command subscription denied")
		return
	}
	slog.Info("door command subscription ready", "qos", qos)
	h.commandMu.Lock()
	h.commandSubs[id] = m
	h.commandMu.Unlock()
}

func parseDoorCommand(payload []byte) (doorCommand, error) {
	bad := errors.New("invalid command")
	if len(payload) == 0 || len(payload) > commandPayloadLimit {
		return doorCommand{}, bad
	}
	d := json.NewDecoder(bytes.NewReader(payload))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return doorCommand{}, bad
	}
	seen := map[string]bool{}
	var out doorCommand
	for d.More() {
		t, e := d.Token()
		k, ok := t.(string)
		if e != nil || !ok || seen[k] {
			return doorCommand{}, bad
		}
		seen[k] = true
		switch k {
		case "method":
			if e = d.Decode(&out.Method); e != nil {
				return doorCommand{}, bad
			}
		case "params":
			if e = d.Decode(&out.Params); e != nil || out.Params == nil || len(out.Params) != 0 {
				return doorCommand{}, bad
			}
		default:
			return doorCommand{}, bad
		}
	}
	if !seen["method"] || !seen["params"] {
		return doorCommand{}, bad
	}
	if t, e := d.Token(); e != nil || t != json.Delim('}') {
		return doorCommand{}, bad
	}
	if _, e := d.Token(); e != io.EOF {
		return doorCommand{}, bad
	}
	if !validDoorMethod(out.Method) {
		return doorCommand{}, bad
	}
	return out, nil
}

func (h *pluginHandler) handleDoorCommand(id, token string, subscribedCfg map[string]any, subscribedClient, client mqtt.Client, msg mqtt.Message) {
	slog.Info("door command received", "retained", msg.Retained())
	if msg.Retained() || client != subscribedClient || !commandOptedInAndBound(id, token, subscribedCfg, h) {
		return
	}
	base := commandTopicPrefix + stringValue(subscribedCfg["_platform_device_number"]) + "/"
	if !strings.HasPrefix(msg.Topic(), base) {
		return
	}
	messageID := strings.TrimPrefix(msg.Topic(), base)
	if !commandAtom.MatchString(messageID) {
		return
	}
	ack := func(ok bool) {
		result := map[string]any{"result": 1, "errcode": "not_confirmed"}
		if ok {
			result = map[string]any{"result": 0}
		}
		b, _ := json.Marshal(result)
		t := client.Publish("devices/command/response/"+messageID, 1, false, b)
		t.WaitTimeout(3 * time.Second)
	}
	// Reserve message ID before any vendor operation. Replays receive the saved result and never repeat the PUT.
	h.commandMu.Lock()
	results := h.commandResults[id]
	if results == nil {
		results = map[string]*commandOutcome{}
		h.commandResults[id] = results
	}
	if prior := results[messageID]; prior != nil {
		h.commandMu.Unlock()
		select {
		case <-prior.done:
			ack(prior.ok)
		case <-time.After(20 * time.Second):
			ack(false)
		}
		return
	}
	if len(results) >= commandCacheLimit {
		h.commandMu.Unlock()
		ack(false)
		return
	}
	outcome := &commandOutcome{done: make(chan struct{})}
	results[messageID] = outcome
	h.commandMu.Unlock()
	ok := h.executeDoorCommand(id, token, subscribedCfg, msg.Payload())
	slog.Info("door command completed", "confirmed", ok)
	h.commandMu.Lock()
	outcome.ok = ok
	close(outcome.done)
	h.commandMu.Unlock()
	ack(ok)
}
func commandOptedInAndBound(id, token string, cfg map[string]any, h *pluginHandler) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.tokens[id] == token && sameConfig(h.bound[id], cfg) && controlOptIn(cfg) && controlBinding(cfg)
}

func (h *pluginHandler) executeDoorCommand(id, token string, cfg map[string]any, payload []byte) bool {
	cmd, err := parseDoorCommand(payload)
	if err != nil {
		return false
	}
	// Serialize vendor operations per bound device. No queued or retried writes.
	h.commandMu.Lock()
	lock := h.commandLocks[id]
	if lock == nil {
		lock = &sync.Mutex{}
		h.commandLocks[id] = lock
	}
	h.commandMu.Unlock()
	if !lock.TryLock() {
		return false
	}
	defer lock.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if h.info.ServiceIdentifier != "hikvision-isapi-access" || !controlOptIn(cfg) || !controlBinding(cfg) || !h.freshControlBinding(ctx, id, token, cfg) {
		return false
	}
	c, err := clientFromConfig(cfg)
	if err != nil {
		return false
	}
	remote := stringValue(cfg["remote_id"])
	doorNo, err := strconv.Atoi(remote)
	if err != nil || doorNo < 1 || doorNo > 64 {
		return false
	}
	caps, err := c.ReadDoorControlCapabilities(ctx)
	if err != nil || doorNo < caps.DoorNo.Min || doorNo > caps.DoorNo.Max || !capabilityAllows(caps.Cmd.Options, cmd.Method) {
		return false
	}
	before, err := c.ReadDoorWorkStatus(ctx, remote)
	if err != nil {
		return false
	}
	if desiredDoorState(before, cmd.Method) {
		return true
	}
	if !h.freshControlBinding(ctx, id, token, cfg) {
		return false
	}
	if err := c.SendDoorControl(ctx, remote, cmd.Method); err != nil {
		return false
	}
	for i := 0; i < 5; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(250 * time.Millisecond):
			}
		}
		if !h.freshControlBinding(ctx, id, token, cfg) {
			return false
		}
		status, e := c.ReadDoorWorkStatus(ctx, remote)
		if e == nil && desiredDoorState(status, cmd.Method) {
			payload, _ := json.Marshal(status)
			if m := h.mqttClient(id, token); m != nil {
				t := m.Publish("devices/telemetry", 1, false, payload)
				if !t.WaitTimeout(3*time.Second) || t.Error() != nil {
					return false
				}
			}
			return true
		}
	}
	return false
}
func capabilityAllows(raw, method string) bool {
	for _, v := range strings.Split(raw, ",") {
		if strings.TrimSpace(v) == method {
			return true
		}
	}
	return false
}
func statusCode(s map[string]any, key string) int { n, _ := integer(s[key+"_code"]); return n }
func desiredDoorState(s map[string]any, method string) bool {
	mode, relay := statusCode(s, "door_status"), statusCode(s, "door_lock_status")
	switch method {
	case "open":
		return relay == 1
	case "close":
		return relay == 0
	case "alwaysOpen":
		return mode == 2 && relay == 1
	case "alwaysClose":
		return mode == 3 && relay == 0
	case "resume":
		return mode == 4 && relay == 0
	}
	return false
}

func (h *pluginHandler) freshControlBinding(ctx context.Context, id, token string, cfg map[string]any) bool {
	p := sdk.NewPlatformClient(h.info, nil)
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := p.ServiceAccessList(call)
	if err != nil {
		return false
	}
	var accesses []map[string]any
	if json.Unmarshal(raw, &accesses) != nil {
		return false
	}
	count := 0
	for _, a := range accesses {
		voucher := parseMap(a["voucher"])
		devices, _ := a["devices"].([]any)
		for _, item := range devices {
			d, ok := item.(map[string]any)
			if !ok || stringValue(d["id"]) != id {
				continue
			}
			count++
			if count != 1 {
				return false
			}
			fresh := platformDoorConfig(voucher, a, d)
			dv := parseMap(d["voucher"])
			if stringValue(dv["username"]) != token || !sameConfig(fresh, cfg) {
				return false
			}
		}
	}
	return count == 1
}

// platformDoorConfig trusts platform-managed device identity and status only after the authenticated list call.
func platformDoorConfig(voucher map[string]any, access, device map[string]any) map[string]any {
	cfg := cloneMap(voucher)
	for _, key := range []string{"_platform_device_number", "_platform_enabled", "_platform_active", "_tp_scope", "_tp_password", "remote_id", "device_number"} {
		delete(cfg, key)
	}
	pc := parseMap(device["protocol_config"])
	cfg["remote_id"] = stringValue(pc["remote_id"])
	cfg["_platform_device_number"] = stringValue(device["device_number"])
	cfg["_platform_enabled"] = stringValue(device["is_enabled"])
	cfg["_platform_active"] = stringValue(device["activate_flag"])
	cfg["_tp_scope"] = fmt.Sprint(access["tenant_id"], "/", access["id"])
	dv := parseMap(device["voucher"])
	cfg["_tp_password"] = stringValue(dv["password"])
	return cfg
}
