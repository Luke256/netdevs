package main

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeProbeBackend struct {
	mu        sync.Mutex
	neighbors map[netip.Addr]RawNeighbor
	udpCalls  atomic.Int32
	onUDP     func(ip netip.Addr)
	onList    func()
}

func newFakeProbeBackend() *fakeProbeBackend {
	return &fakeProbeBackend{
		neighbors: make(map[netip.Addr]RawNeighbor),
	}
}

func (f *fakeProbeBackend) setNeighbor(ipStr, macStr string, state NeighborState, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ip := netip.MustParseAddr(ipStr)
	var hw net.HardwareAddr
	if macStr != "" {
		hw, _ = net.ParseMAC(macStr)
	}
	f.neighbors[ip] = RawNeighbor{
		IP:           ip,
		HardwareAddr: hw,
		State:        state,
		Status:       status,
	}
}

func (f *fakeProbeBackend) ResolveLink(targetIP netip.Addr) (int, error) {
	return 1, nil
}

func (f *fakeProbeBackend) ListNeighbors(linkIndex int) ([]RawNeighbor, error) {
	if f.onList != nil {
		f.onList()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]RawNeighbor, 0, len(f.neighbors))
	for _, n := range f.neighbors {
		out = append(out, n)
	}
	return out, nil
}

func (f *fakeProbeBackend) SendUDPProbe(ctx context.Context, ip netip.Addr) error {
	f.udpCalls.Add(1)
	if f.onUDP != nil {
		f.onUDP(ip)
	}
	return nil
}

func TestScanConcurrentUDPAndPendingOnlyPhase2(t *testing.T) {
	backend := newFakeProbeBackend()
	// Already reachable before scan starts.
	backend.setNeighbor("192.168.10.1", "00:11:22:33:44:01", NeighborReachable, "Reachable")

	udpBlocked := make(chan struct{})
	udpStartedSecond := make(chan struct{}, 1)
	var listCountAfterUDP atomic.Int32
	udpFinished := atomic.Bool{}

	backend.onUDP = func(ip netip.Addr) {
		switch ip.String() {
		case "192.168.10.2":
			// Becomes reachable DURING UDP sending.
			backend.setNeighbor("192.168.10.2", "00:11:22:33:44:02", NeighborReachable, "Reachable")
			select {
			case udpStartedSecond <- struct{}{}:
			default:
			}
			// Hold UDP sending until test confirms .2 streamed concurrently before UDP finishes.
			<-udpBlocked
		case "192.168.10.3":
			// Pending when UDP finishes; will become Reachable in Phase 2.
			backend.setNeighbor("192.168.10.3", "", NeighborPending, "Incomplete")
		case "192.168.10.4":
			// Pending when UDP finishes; will become Failed in Phase 2.
			backend.setNeighbor("192.168.10.4", "", NeighborPending, "Incomplete")
		case "192.168.10.6":
			udpFinished.Store(true)
		}
	}

	backend.onList = func() {
		if !udpFinished.Load() {
			return
		}
		n := listCountAfterUDP.Add(1)
		if n == 2 {
			// In Phase 2: resolve .3 to Reachable, fail .4, and introduce an unrelated
			// .5 in Pending state AFTER UDP finished — .5 must NOT block completion.
			backend.setNeighbor("192.168.10.3", "00:11:22:33:44:03", NeighborReachable, "Reachable")
			backend.setNeighbor("192.168.10.4", "", NeighborOther, "Failed")
			backend.setNeighbor("192.168.10.5", "", NeighborPending, "Delay")
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := ScanConfig{
		Subnet:         netip.MustParsePrefix("192.168.10.0/29"), // 6 host IPs: .1 .. .6
		CacheTTL:       5 * time.Second,
		UDPInterval:    2 * time.Millisecond,
		PollInterval:   15 * time.Millisecond,
		PendingTimeout: 2 * time.Second,
	}
	mgr, err := NewScanManager(ctx, backend, cfg)
	if err != nil {
		t.Fatalf("NewScanManager failed: %v", err)
	}

	session, err := mgr.GetSession(ctx)
	if err != nil {
		t.Fatalf("GetSession failed: %v", err)
	}

	snapshot, _, done, _, ch, unsub := session.Subscribe()
	defer unsub()

	found := make(map[string]ScannedDevice)
	for _, d := range snapshot {
		found[d.IP] = d
	}

	// Wait until .2 is sent and confirm .2 streams BEFORE we unblock UDP sending!
	<-udpStartedSecond
	deadline := time.After(1 * time.Second)
	for !done {
		if _, ok := found["192.168.10.2"]; ok {
			break
		}
		select {
		case ev, ok := <-ch:
			if !ok {
				done = true
				break
			}
			if ev.Type == ScanEventDevice && ev.Device != nil {
				found[ev.Device.IP] = *ev.Device
			}
		case <-deadline:
			close(udpBlocked)
			t.Fatalf("expected 192.168.10.2 to stream concurrently while UDP was still running; found=%v", found)
		}
	}

	// Unblock remaining UDP probes and wait for scan to finish promptly (not timing out on .5).
	close(udpBlocked)
	finishStart := time.Now()
	for !done {
		select {
		case ev, ok := <-ch:
			if !ok {
				done = true
				break
			}
			if ev.Type == ScanEventDevice && ev.Device != nil {
				found[ev.Device.IP] = *ev.Device
			}
			if ev.Type == ScanEventDone {
				done = true
			}
		case <-time.After(1 * time.Second):
			t.Fatalf("scan did not finish promptly after original pending devices resolved (unrelated .5 may have blocked it)")
		}
	}

	if elapsed := time.Since(finishStart); elapsed > 800*time.Millisecond {
		t.Fatalf("Phase 2 took too long (%v); unrelated pending entry should have been ignored", elapsed)
	}

	for _, wantIP := range []string{"192.168.10.1", "192.168.10.2", "192.168.10.3"} {
		if _, ok := found[wantIP]; !ok {
			t.Errorf("missing expected device %s in found=%v", wantIP, found)
		}
	}
	if _, ok := found["192.168.10.4"]; ok {
		t.Errorf("failed device 192.168.10.4 should not be emitted")
	}
}

func TestScanCacheCoalescesConcurrentAndRepeatedCalls(t *testing.T) {
	backend := newFakeProbeBackend()
	backend.setNeighbor("192.168.10.1", "00:11:22:33:44:01", NeighborReachable, "Reachable")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := ScanConfig{
		Subnet:         netip.MustParsePrefix("192.168.10.0/29"), // 6 host IPs
		CacheTTL:       5 * time.Second,
		UDPInterval:    5 * time.Millisecond,
		PollInterval:   15 * time.Millisecond,
		PendingTimeout: 1 * time.Second,
	}
	mgr, err := NewScanManager(ctx, backend, cfg)
	if err != nil {
		t.Fatalf("NewScanManager failed: %v", err)
	}

	// Launch 5 concurrent callers: all must share the exact same ScanSession.
	var wg sync.WaitGroup
	sessions := make([]*ScanSession, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			s, err := mgr.GetSession(ctx)
			if err != nil {
				t.Errorf("GetSession[%d] error: %v", idx, err)
				return
			}
			sessions[idx] = s
			_, _, done, _, ch, unsub := s.Subscribe()
			defer unsub()
			if !done {
				for range ch {
				}
			}
		}(i)
	}
	wg.Wait()

	for i := 1; i < len(sessions); i++ {
		if sessions[i] != sessions[0] {
			t.Fatalf("expected concurrent callers to share one ScanSession, got different instances")
		}
	}

	if calls := backend.udpCalls.Load(); calls != 6 {
		t.Fatalf("expected exactly 6 UDP probes for /29 subnet, got %d", calls)
	}

	// Subsequent call within CacheTTL must return the cached completed session with 0 new UDP probes.
	cachedSession, err := mgr.GetSession(ctx)
	if err != nil {
		t.Fatalf("cached GetSession error: %v", err)
	}
	if cachedSession != sessions[0] {
		t.Fatalf("expected cached ScanSession within TTL")
	}
	snapshot, status, done, _, ch, unsub := cachedSession.Subscribe()
	defer unsub()
	if !done || !status.Cached || ch != nil {
		t.Fatalf("expected completed cached snapshot (done=%v cached=%v ch=%v)", done, status.Cached, ch)
	}
	if len(snapshot) != 1 || snapshot[0].IP != "192.168.10.1" {
		t.Fatalf("unexpected cached snapshot: %+v", snapshot)
	}
	if calls := backend.udpCalls.Load(); calls != 6 {
		t.Fatalf("cached call should not send additional UDP probes; total calls=%d", calls)
	}
}
