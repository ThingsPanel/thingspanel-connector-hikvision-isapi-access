package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	sdk "github.com/thingspanel/device-connector-sdk-go"
)

func startPluginReconciliation(ctx context.Context, p *sdk.PlatformClient, h *pluginHandler) {
	if h.info.BackendURL == "" {
		slog.Warn("binding reconciliation disabled: backend URL missing")
		return
	}
	interval := time.Minute
	if raw := strings.TrimSpace(getenv("SERVICE_SYNC_INTERVAL")); raw != "" {
		if d, e := time.ParseDuration(raw); e == nil && d >= time.Second {
			interval = d
		}
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := reconcilePluginOnce(ctx, p, h); err != nil {
			slog.Warn("binding reconciliation failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-h.reconcile:
		}
	}
}
func reconcilePluginOnce(ctx context.Context, p *sdk.PlatformClient, h *pluginHandler) error {
	raw, err := p.ServiceAccessList(ctx)
	if err != nil {
		return err
	}
	var accesses []map[string]any
	if len(raw) > 0 && string(raw) != "null" {
		if err = json.Unmarshal(raw, &accesses); err != nil {
			return err
		}
	}
	current, tokens := h.snapshot()
	seen := map[string]bool{}
	for _, a := range accesses {
		voucher := parseMap(a["voucher"])
		devices, _ := a["devices"].([]any)
		for _, x := range devices {
			d, ok := x.(map[string]any)
			if !ok {
				continue
			}
			id, _ := d["id"].(string)
			if id == "" {
				continue
			}
			cfg := cloneMap(voucher)
			cfg["_tp_scope"] = fmt.Sprint(a["tenant_id"], "/", a["id"])
			pc := parseMap(d["protocol_config"])
			cfg["remote_id"] = stringValue(pc["remote_id"])
			dv := parseMap(d["voucher"])
			token, _ := dv["username"].(string)
			cfg["_tp_password"], _ = dv["password"].(string)
			var e error
			if _, ok := current[id]; !ok || tokens[id] != token {
				e = h.OnDeviceAdd(ctx, sdk.DeviceAddRequest{DeviceID: id, DeviceConfig: cfg, AccessToken: token})
			} else if !sameConfig(current[id], cfg) {
				e = h.OnConfigUpdate(ctx, sdk.ConfigUpdateRequest{DeviceID: id, DeviceConfig: cfg})
			}
			if e != nil {
				slog.Warn("could not apply binding", "device_id", id, "error", e)
				continue
			}
			seen[id] = true
		}
	}
	for id := range current {
		if !seen[id] {
			_ = h.OnDeviceDelete(ctx, sdk.DeviceDeleteRequest{DeviceID: id})
		}
	}
	return nil
}
func parseMap(v any) map[string]any {
	out := map[string]any{}
	switch x := v.(type) {
	case string:
		_ = json.Unmarshal([]byte(x), &out)
	case map[string]any:
		for k, v := range x {
			out[k] = v
		}
	}
	return out
}
func getenv(key string) string { return strings.TrimSpace(os.Getenv(key)) }
func sameConfig(a, b map[string]any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
