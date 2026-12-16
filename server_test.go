package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setupTestServer(t *testing.T, backend ProbeBackend) (*Store, *ScanManager, http.Handler) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore failed: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	// Seed an OUI entry so vendor lookup is exercised.
	if _, err := store.db.Exec("INSERT INTO ouis (prefix, vendor) VALUES ('001122', 'Acme Networking Inc.')"); err != nil {
		t.Fatalf("seed OUI failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	cfg := ScanConfig{
		Subnet:         netip.MustParsePrefix("192.168.10.0/29"),
		CacheTTL:       5 * time.Second,
		UDPInterval:    1 * time.Millisecond,
		PollInterval:   10 * time.Millisecond,
		PendingTimeout: 1 * time.Second,
	}
	scanner, err := NewScanManager(ctx, backend, cfg)
	if err != nil {
		t.Fatalf("NewScanManager failed: %v", err)
	}

	e := NewEchoServer(store, scanner)
	return store, scanner, e
}

type sseMessage struct {
	Event string
	Data  string
}

func parseSSEStream(t *testing.T, body string) []sseMessage {
	t.Helper()
	var msgs []sseMessage
	var cur sseMessage
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if cur.Event != "" || cur.Data != "" {
				msgs = append(msgs, cur)
				cur = sseMessage{}
			}
			continue
		}
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			cur.Event = v
		} else if v, ok := strings.CutPrefix(line, "data: "); ok {
			cur.Data = v
		}
	}
	return msgs
}

func TestKnownDeviceCRUDAndWebUI(t *testing.T) {
	backend := newFakeProbeBackend()
	_, _, handler := setupTestServer(t, backend)

	// 1. Embedded WebUI index.html is served at /.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "netdevs") {
		t.Fatalf("expected index.html at /, got status=%d", rec.Code)
	}

	// 2. Invalid MAC returns 400.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/known-devices", bytes.NewBufferString(`{"mac":"not-a-mac","label":"Bad","is_tracked":true}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid MAC, got %d", rec.Code)
	}

	// 3. Create Known device with uppercase hyphen MAC -> normalized to lowercase colon MAC + vendor lookup.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/known-devices", bytes.NewBufferString(`{"mac":"00-11-22-AA-BB-CC","label":"Main Router","is_tracked":true}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST known-devices failed: %d %s", rec.Code, rec.Body.String())
	}
	var createResp struct {
		Device KnownDevice `json:"device"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if createResp.Device.MAC != "00:11:22:aa:bb:cc" || createResp.Device.Vendor != "Acme Networking Inc." || !createResp.Device.IsTracked {
		t.Fatalf("unexpected created device: %+v", createResp.Device)
	}

	// 4. Update via PUT /api/known-devices/:mac.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/known-devices/00:11:22:aa:bb:cc", bytes.NewBufferString(`{"label":"Core Router","is_tracked":false}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT known-devices failed: %d %s", rec.Code, rec.Body.String())
	}

	// 5. List Known devices.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/known-devices", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET known-devices failed: %d", rec.Code)
	}
	var listResp struct {
		Devices []KnownDevice `json:"devices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(listResp.Devices) != 1 || listResp.Devices[0].Label != "Core Router" || listResp.Devices[0].IsTracked {
		t.Fatalf("unexpected known devices list: %+v", listResp.Devices)
	}

	// 6. Delete Known device.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/known-devices/00:11:22:aa:bb:cc", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE known-devices failed: %d %s", rec.Code, rec.Body.String())
	}

	// 7. Deleting again returns 404.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/known-devices/00:11:22:aa:bb:cc", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting missing device, got %d", rec.Code)
	}
}

func TestSSEScanStreamAndLiveReEnrichmentOnCachedRead(t *testing.T) {
	backend := newFakeProbeBackend()
	backend.setNeighbor("192.168.10.1", "00:11:22:33:44:55", NeighborReachable, "Reachable")
	backend.setNeighbor("192.168.10.2", "02:aa:bb:cc:dd:ee", NeighborReachable, "Reachable") // locally administered -> Random MAC

	store, _, handler := setupTestServer(t, backend)

	// First SSE request triggers the scan.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/scan/stream", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/scan/stream failed: %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	msgs := parseSSEStream(t, rec.Body.String())
	devices := make(map[string]Device)
	sawDone := false
	for _, m := range msgs {
		switch m.Event {
		case "device":
			var d Device
			if err := json.Unmarshal([]byte(m.Data), &d); err != nil {
				t.Fatalf("decode device event: %v", err)
			}
			devices[d.IP] = d
		case "done":
			sawDone = true
		}
	}
	if !sawDone {
		t.Fatalf("expected done SSE event")
	}
	if d := devices["192.168.10.1"]; d.Vendor != "Acme Networking Inc." || d.IsKnown || d.IsRandomMAC {
		t.Fatalf("unexpected device .1: %+v", d)
	}
	if d := devices["192.168.10.2"]; !d.IsRandomMAC || d.Vendor != "Random MAC" {
		t.Fatalf("expected Random MAC for .2, got %+v", d)
	}

	// Register .1 as Known, then hit /api/scan/stream again within CacheTTL:
	// it must serve from sc cache (0 extra UDP probes) AND include the newly saved label!
	if _, err := store.SaveKnownDevice(context.Background(), "00:11:22:33:44:55", "Gateway", true); err != nil {
		t.Fatalf("SaveKnownDevice failed: %v", err)
	}

	callsBefore := backend.udpCalls.Load()
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/scan/stream", nil)
	handler.ServeHTTP(rec2, req2)

	if backend.udpCalls.Load() != callsBefore {
		t.Fatalf("expected cached SSE stream to send 0 additional UDP probes")
	}

	msgs2 := parseSSEStream(t, rec2.Body.String())
	var cachedDone ScanStatusPayload
	var dev1 Device
	for _, m := range msgs2 {
		if m.Event == "device" {
			var d Device
			_ = json.Unmarshal([]byte(m.Data), &d)
			if d.IP == "192.168.10.1" {
				dev1 = d
			}
		} else if m.Event == "done" {
			_ = json.Unmarshal([]byte(m.Data), &cachedDone)
		}
	}
	if !cachedDone.Cached {
		t.Fatalf("expected cached=true on second SSE call within TTL")
	}
	if !dev1.IsKnown || dev1.Label != "Gateway" || !dev1.IsTracked {
		t.Fatalf("expected cached scan replay to reflect freshly saved Known label, got %+v", dev1)
	}
}
