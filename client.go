package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/icholy/digest"
)

const schemaNS = "http://www.isapi.org/ver20/XMLSchema"

type Client struct {
	base *url.URL
	http *http.Client
}

func NewClient(baseURL, user, password string, timeout time.Duration) (*Client, error) {
	u, e := url.Parse(strings.TrimRight(baseURL, "/"))
	if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("base_url must be an http(s) URL")
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	return &Client{base: u, http: &http.Client{Timeout: timeout, Transport: &digest.Transport{Username: user, Password: password, Transport: tr}}}, nil
}

func (c *Client) request(ctx context.Context, method, path string, body any, out any) error {
	var b io.Reader
	if body != nil {
		raw, e := json.Marshal(body)
		if e != nil {
			return e
		}
		b = bytes.NewReader(raw)
	}
	u := *c.base
	route := path
	if i := strings.IndexByte(route, '?'); i >= 0 {
		u.RawQuery = route[i+1:]
		route = route[:i]
	}
	u.Path = strings.TrimRight(c.base.Path, "/") + route
	req, e := http.NewRequestWithContext(ctx, method, u.String(), b)
	if e != nil {
		return e
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	resp, e := c.http.Do(req)
	if e != nil {
		return fmt.Errorf("ISAPI %s %s: %w", method, path, e)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("ISAPI %s %s returned HTTP %d", method, path, resp.StatusCode)
	}
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	if e = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out); e != nil {
		return fmt.Errorf("decode ISAPI response: %w", e)
	}
	return nil
}

type Door struct {
	ID           string `json:"id"`
	Name         string `json:"name,omitempty"`
	MagneticType string `json:"magnetic_type,omitempty"`
}
type doorEnvelope struct {
	DoorParam struct {
		DoorNo       int    `json:"doorNo"`
		DoorName     string `json:"doorName"`
		MagneticType string `json:"magneticType"`
	} `json:"DoorParam"`
}

func (c *Client) ReadDoor(ctx context.Context, id string) (Door, error) {
	n, e := strconv.Atoi(id)
	if e != nil || n < 1 || n > 64 {
		return Door{}, fmt.Errorf("door id %q outside supported documented range 1..64", id)
	}
	var v doorEnvelope
	e = c.request(ctx, "GET", "/ISAPI/AccessControl/Door/param/"+url.PathEscape(id)+"?format=json", nil, &v)
	if e != nil {
		return Door{}, e
	}
	if v.DoorParam.DoorNo != 0 && v.DoorParam.DoorNo != n {
		return Door{}, fmt.Errorf("door response ID mismatch: requested %d got %d", n, v.DoorParam.DoorNo)
	}
	return Door{ID: id, Name: v.DoorParam.DoorName, MagneticType: v.DoorParam.MagneticType}, nil
}

type eventCondition struct {
	SearchID             string `json:"searchID"`
	SearchResultPosition int    `json:"searchResultPosition"`
	MaxResults           int    `json:"maxResults"`
	Major                int    `json:"major"`
	Minor                int    `json:"minor"`
	StartTime            string `json:"startTime"`
	EndTime              string `json:"endTime"`
}
type eventRequest struct {
	AcsEventCond eventCondition `json:"AcsEventCond"`
}
type Event struct {
	ID       string `json:"id"`
	Time     string `json:"time"`
	DoorID   string `json:"door_id,omitempty"`
	Major    int    `json:"major"`
	Minor    int    `json:"minor"`
	SerialNo int64  `json:"serial_no,omitempty"`
}
type eventEnvelope struct {
	AcsEvent struct {
		SearchID           string `json:"searchID"`
		ResponseStatusStrg string `json:"responseStatusStrg"`
		NumOfMatches       int    `json:"numOfMatches"`
		TotalMatches       int    `json:"totalMatches"`
		InfoList           []struct {
			Time     string `json:"time"`
			DoorNo   int    `json:"doorNo"`
			Major    int    `json:"major"`
			Minor    int    `json:"minor"`
			SerialNo int64  `json:"serialNo"`
		} `json:"InfoList"`
	} `json:"AcsEvent"`
}

func (c *Client) SearchEvents(ctx context.Context, start, end time.Time, pageSize, maxPages int) ([]Event, error) {
	if !end.After(start) {
		return nil, errors.New("end must be after start")
	}
	if pageSize < 1 || pageSize > 1000 {
		return nil, errors.New("page size must be 1..1000")
	}
	if maxPages < 1 || maxPages > 1000 {
		return nil, errors.New("max pages must be 1..1000")
	}
	id := "tp-readonly"
	seen := map[string]bool{}
	out := []Event{}
	for page := 0; page < maxPages; page++ {
		var r eventEnvelope
		cond := eventCondition{SearchID: id, SearchResultPosition: page * pageSize, MaxResults: pageSize, Major: 5, Minor: 0, StartTime: start.Format(time.RFC3339), EndTime: end.Format(time.RFC3339)}
		if e := c.request(ctx, "POST", "/ISAPI/AccessControl/AcsEvent?format=json", eventRequest{cond}, &r); e != nil {
			return nil, e
		}
		a := r.AcsEvent
		if a.SearchID != "" && a.SearchID != id {
			return nil, fmt.Errorf("event response searchID mismatch")
		}
		for _, x := range a.InfoList {
			ev := Event{Time: x.Time, DoorID: strconv.Itoa(x.DoorNo), Major: x.Major, Minor: x.Minor, SerialNo: x.SerialNo}
			ev.ID = eventID(ev)
			if !seen[ev.ID] {
				seen[ev.ID] = true
				out = append(out, ev)
			}
		}
		if len(a.InfoList) == 0 || strings.EqualFold(a.ResponseStatusStrg, "NO MATCH") || (a.TotalMatches > 0 && page*pageSize+len(a.InfoList) >= a.TotalMatches) || len(a.InfoList) < pageSize {
			return out, nil
		}
	}
	return out, nil
}

func eventID(e Event) string {
	if e.SerialNo != 0 {
		return fmt.Sprintf("%s:%d", e.DoorID, e.SerialNo)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{e.Time, e.DoorID, strconv.Itoa(e.Major), strconv.Itoa(e.Minor)}, "|")))
	return hex.EncodeToString(sum[:])
}
