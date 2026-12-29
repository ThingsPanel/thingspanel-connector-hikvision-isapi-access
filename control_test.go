package main

import (
	"testing"
)

func TestParseDoorCommandStrict(t *testing.T) {
	for _, raw := range []string{
		`{"method":"open","params":{}}`,
		`{"method":"resume","params":{}}`,
	} {
		if _, err := parseDoorCommand([]byte(raw)); err != nil {
			t.Fatalf("valid command rejected: %v", err)
		}
	}
	for _, raw := range []string{
		`{"method":"open","params":{"door_id":"2"}}`,
		`{"method":"open","params":{},"params":{}}`,
		`{"method":"open","params":{},"target":"other"}`,
		`{"method":"hack","params":{}}`,
		`{"method":"open","params":{}} {}`,
		`{"method":"open","params":{`,
	} {
		if _, err := parseDoorCommand([]byte(raw)); err == nil {
			t.Errorf("unsafe command accepted: %s", raw)
		}
	}
	if _, err := parseDoorCommand(make([]byte, commandPayloadLimit+1)); err == nil {
		t.Fatal("oversized command accepted")
	}
}

func TestDoorControlCapabilityAndReadback(t *testing.T) {
	if !capabilityAllows("open,alwaysOpen,resume", "resume") || capabilityAllows("open,alwaysOpen,resume", "close") {
		t.Fatal("capability gate mismatch")
	}
	cases := []struct {
		method      string
		mode, relay int
	}{
		{"open", 4, 1}, {"close", 4, 0}, {"alwaysOpen", 2, 1}, {"alwaysClose", 3, 0}, {"resume", 4, 0},
	}
	for _, tc := range cases {
		status := map[string]any{"door_status_code": tc.mode, "door_lock_status_code": tc.relay}
		if !desiredDoorState(status, tc.method) {
			t.Errorf("expected readback for %s", tc.method)
		}
		status["door_lock_status_code"] = 4
		if desiredDoorState(status, tc.method) {
			t.Errorf("alarm status falsely confirmed %s", tc.method)
		}
	}
}

func TestPlatformBindingFieldsAreAuthoritative(t *testing.T) {
	voucher := map[string]any{"base_url": "http://127.0.0.1", "control_enabled": true, "_platform_enabled": "enabled", "_platform_device_number": "spoofed"}
	access := map[string]any{"tenant_id": "t1", "id": "a1"}
	device := map[string]any{"id": "d1", "device_number": "svc-abc123", "is_enabled": "enabled", "activate_flag": "active", "protocol_config": `{"remote_id":"1","device_number":"spoofed"}`, "voucher": map[string]any{"username": "mqtt-user", "password": "secret"}}
	cfg := platformDoorConfig(voucher, access, device)
	if cfg["_platform_device_number"] != "svc-abc123" || cfg["remote_id"] != "1" || cfg["_platform_enabled"] != "enabled" || cfg["_platform_active"] != "active" || cfg["_tp_password"] != "secret" {
		t.Fatalf("platform fields not loaded as expected: %#v", cfg)
	}
	if cfg["_platform_device_number"] == "spoofed" || !controlBinding(cfg) {
		t.Fatal("untrusted voucher or protocol scope controlled binding")
	}
}
