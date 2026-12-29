package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSearchEventsPagingDedupAndPIIRedaction(t *testing.T) {
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/ISAPI/AccessControl/AcsEvent" || r.URL.Query().Get("format") != "json" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL)
		}
		var req eventRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.AcsEventCond.Major != 5 || req.AcsEventCond.Minor != 0 || req.AcsEventCond.MaxResults != 2 {
			t.Fatalf("unexpected search condition: %+v", req.AcsEventCond)
		}
		calls++
		var payload string
		if req.AcsEventCond.SearchResultPosition == 0 {
			payload = `{"AcsEvent":{"searchID":"tp-readonly","totalMatches":3,"InfoList":[{"time":"2026-12-29T10:00:00+08:00","doorNo":1,"major":5,"minor":1,"serialNo":11,"name":"PRIVATE","cardNo":"SECRET"},{"time":"2026-12-29T10:01:00+08:00","doorNo":1,"major":5,"minor":2,"serialNo":12}]}}`
		} else {
			payload = `{"AcsEvent":{"searchID":"tp-readonly","totalMatches":3,"InfoList":[{"time":"2026-12-29T10:01:00+08:00","doorNo":1,"major":5,"minor":2,"serialNo":12},{"time":"2026-12-29T10:02:00+08:00","doorNo":2,"major":5,"minor":1,"serialNo":13}]}}`
		}
		fmt.Fprint(w, payload)
	}))
	defer s.Close()
	c, e := NewClient(s.URL, "u", "p", time.Second)
	if e != nil {
		t.Fatal(e)
	}
	got, e := c.SearchEvents(context.Background(), time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), 2, 5)
	if e != nil {
		t.Fatal(e)
	}
	if calls != 2 || len(got) != 3 {
		t.Fatalf("calls=%d events=%d", calls, len(got))
	}
	raw, _ := json.Marshal(got)
	if string(raw) == "" || contains(string(raw), "PRIVATE") || contains(string(raw), "SECRET") {
		t.Fatalf("PII leaked: %s", raw)
	}
}
func TestReadDoorAndErrors(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ISAPI/AccessControl/Door/param/1" || r.URL.Query().Get("format") != "json" {
			t.Fatalf("path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"DoorParam":{"doorNo":1,"doorName":"North","magneticType":"alwaysClose"}}`)
	}))
	defer s.Close()
	c, _ := NewClient(s.URL, "u", "p", time.Second)
	d, e := c.ReadDoor(context.Background(), "1")
	if e != nil || d.Name != "North" || d.MagneticType != "alwaysClose" {
		t.Fatalf("door=%+v err=%v", d, e)
	}
	if _, e = c.ReadDoor(context.Background(), "0"); e == nil {
		t.Fatal("expected invalid door ID")
	}
}
func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
