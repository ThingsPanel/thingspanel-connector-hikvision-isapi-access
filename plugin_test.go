package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	sdk "github.com/thingspanel/device-connector-sdk-go"
)

func TestPluginFormAndDoorDiscovery(t *testing.T) {
	h := newPluginHandler(sdk.ConnectorInfo{})
	form, err := h.FormConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	props := form.Schema["properties"].(map[string]any)
	for _, key := range []string{"base_url", "username", "password", "door_ids", "poll_seconds", "lookback_seconds"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("form missing %s", key)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/ISAPI/AccessControl/Door/param/2" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"DoorParam":{"doorNo":2,"doorName":"Lobby","magneticType":"alwaysClose"}}`))
	}))
	defer server.Close()
	voucher, _ := json.Marshal(map[string]any{"base_url": server.URL, "username": "reader", "password": "secret", "door_ids": "2"})
	got, err := h.ListDevices(context.Background(), sdk.DeviceListRequest{Voucher: string(voucher), ServiceIdentifier: "hikvision-isapi-access", Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != 1 || len(got.List) != 1 || got.List[0].DeviceName != "Lobby" {
		t.Fatalf("unexpected discovery result: %+v", got)
	}
	var pc map[string]string
	if err := json.Unmarshal([]byte(got.List[0].ProtocolConfig), &pc); err != nil || pc["remote_id"] != "2" {
		t.Fatalf("unexpected protocol config %q %v", got.List[0].ProtocolConfig, err)
	}
	if got.List[0].DeviceNumber == "" {
		t.Fatal("empty stable device number")
	}
}
func TestPluginConfigValidation(t *testing.T) {
	if _, err := doorIDs(map[string]any{"door_ids": "1,abc"}); err == nil {
		t.Fatal("expected invalid door ID error")
	}
	a := stableDeviceNumber("svc", "http://device", "1")
	b := stableDeviceNumber("svc", "http://device", "1")
	if a != b {
		t.Fatal("device number is not stable")
	}
}
