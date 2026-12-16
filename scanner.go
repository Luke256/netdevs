package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/motoki317/sc"
)

const scanCacheKey = "network-scan"

type NeighborState int

const (
	NeighborOther NeighborState = iota
	NeighborReachable
	NeighborPending
)

type RawNeighbor struct {
	IP           netip.Addr
	HardwareAddr net.HardwareAddr
	State        NeighborState
	Status       string
}

type ProbeBackend interface {
	ResolveLink(targetIP netip.Addr) (int, error)
	ListNeighbors(linkIndex int) ([]RawNeighbor, error)
	SendUDPProbe(ctx context.Context, ip netip.Addr) error
}

type ScannedDevice struct {
	IP     string
	MAC    string
	Status string
}

type ScanConfig struct {
	Subnet         netip.Prefix
	CacheTTL       time.Duration
	UDPInterval    time.Duration
	PollInterval   time.Duration
	PendingTimeout time.Duration
}

func DefaultScanConfig() ScanConfig {
	return ScanConfig{
		Subnet:         netip.MustParsePrefix("192.168.10.0/24"),
		CacheTTL:       30 * time.Second,
		UDPInterval:    5 * time.Millisecond,
		PollInterval:   200 * time.Millisecond,
		PendingTimeout: 15 * time.Second,
	}
}

type ScanEventType string

const (
	ScanEventStatus ScanEventType = "status"
	ScanEventDevice ScanEventType = "device"
	ScanEventDone   ScanEventType = "done"
	ScanEventError  ScanEventType = "error"
)

type ScanStatusPayload struct {
	SessionID    string    `json:"session_id"`
	Phase        string    `json:"phase"`
	UDPSent      int       `json:"udp_sent"`
	UDPTotal     int       `json:"udp_total"`
	PendingCount int       `json:"pending_count"`
	FoundCount   int       `json:"found_count"`
	Cached       bool      `json:"cached"`
	StartedAt    time.Time `json:"started_at"`
	CompletedAt  time.Time `json:"completed_at,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type ScanEvent struct {
	Type   ScanEventType
	Device *ScannedDevice
	Status *ScanStatusPayload
	Error  string
}

type ScanSession struct {
	ID        string
	StartedAt time.Time
	ExpiresAt time.Time

	mu          sync.Mutex
	devices     []ScannedDevice
	deviceIdx   map[string]int
	phase       string
	udpSent     int
	udpTotal    int
	pendingCnt  int
	done        bool
	completedAt time.Time
	err         error
	subscribers map[chan ScanEvent]struct{}
}

func newScanSession(id string, udpTotal int, ttl time.Duration) *ScanSession {
	now := time.Now()
	return &ScanSession{
		ID:          id,
		StartedAt:   now,
		ExpiresAt:   now.Add(ttl),
		deviceIdx:   make(map[string]int),
		phase:       "scanning_udp",
		udpTotal:    udpTotal,
		subscribers: make(map[chan ScanEvent]struct{}),
	}
}

func (s *ScanSession) statusLocked(cached bool) ScanStatusPayload {
	return ScanStatusPayload{
		SessionID:    s.ID,
		Phase:        s.phase,
		UDPSent:      s.udpSent,
		UDPTotal:     s.udpTotal,
		PendingCount: s.pendingCnt,
		FoundCount:   len(s.devices),
		Cached:       cached,
		StartedAt:    s.StartedAt,
		CompletedAt:  s.completedAt,
		ExpiresAt:    s.ExpiresAt,
	}
}

// Subscribe returns a consistent snapshot of devices found so far, the current status,
// whether the session is already done (plus any error), and a live channel for subsequent events.
// If the session is already finished, ch is nil.
func (s *ScanSession) Subscribe() (snapshot []ScannedDevice, status ScanStatusPayload, done bool, scanErr error, ch <-chan ScanEvent, unsubscribe func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	snapshot = make([]ScannedDevice, len(s.devices))
	copy(snapshot, s.devices)

	cached := s.done
	status = s.statusLocked(cached)
	done = s.done
	scanErr = s.err

	if s.done {
		return snapshot, status, true, scanErr, nil, func() {}
	}

	sub := make(chan ScanEvent, 512)
	s.subscribers[sub] = struct{}{}
	unsubscribe = func() {
		s.mu.Lock()
		delete(s.subscribers, sub)
		s.mu.Unlock()
	}
	return snapshot, status, false, nil, sub, unsubscribe
}

func (s *ScanSession) recordDevice(n RawNeighbor) {
	if len(n.HardwareAddr) == 0 {
		return
	}

	dev := ScannedDevice{
		IP:     n.IP.String(),
		MAC:    strings.ToLower(n.HardwareAddr.String()),
		Status: n.Status,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}

	if idx, exists := s.deviceIdx[dev.IP]; exists {
		prev := s.devices[idx]
		if prev.MAC == dev.MAC && prev.Status == dev.Status {
			return
		}
		s.devices[idx] = dev
	} else {
		s.deviceIdx[dev.IP] = len(s.devices)
		s.devices = append(s.devices, dev)
	}

	devCopy := dev
	s.broadcastLocked(ScanEvent{
		Type:   ScanEventDevice,
		Device: &devCopy,
	})
}

func (s *ScanSession) updateStatus(phase string, udpSent, udpTotal, pendingCnt int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}

	if s.phase == phase && s.udpSent == udpSent && s.udpTotal == udpTotal && s.pendingCnt == pendingCnt {
		return
	}

	s.phase = phase
	s.udpSent = udpSent
	s.udpTotal = udpTotal
	s.pendingCnt = pendingCnt

	st := s.statusLocked(false)
	s.broadcastLocked(ScanEvent{
		Type:   ScanEventStatus,
		Status: &st,
	})
}

func (s *ScanSession) finish(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}

	s.done = true
	s.completedAt = time.Now()
	s.err = err
	if err != nil {
		s.phase = "error"
		s.broadcastLocked(ScanEvent{
			Type:  ScanEventError,
			Error: err.Error(),
		})
	} else {
		s.phase = "done"
		s.pendingCnt = 0
		st := s.statusLocked(false)
		s.broadcastLocked(ScanEvent{
			Type:   ScanEventDone,
			Status: &st,
		})
	}

	for ch := range s.subscribers {
		close(ch)
		delete(s.subscribers, ch)
	}
}

func (s *ScanSession) broadcastLocked(ev ScanEvent) {
	for ch := range s.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
}

type ScanManager struct {
	baseCtx context.Context
	backend ProbeBackend
	cfg     ScanConfig
	ips     []netip.Addr
	cache   *sc.Cache[string, *ScanSession]
}

func NewScanManager(baseCtx context.Context, backend ProbeBackend, cfg ScanConfig) (*ScanManager, error) {
	ips, err := enumerateHostIPs(cfg.Subnet)
	if err != nil {
		return nil, err
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 30 * time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 200 * time.Millisecond
	}
	if cfg.PendingTimeout <= 0 {
		cfg.PendingTimeout = 15 * time.Second
	}

	m := &ScanManager{
		baseCtx: baseCtx,
		backend: backend,
		cfg:     cfg,
		ips:     ips,
	}

	cache, err := sc.New(func(_ context.Context, _ string) (*ScanSession, error) {
		session := newScanSession(randomSessionID(), len(m.ips), m.cfg.CacheTTL)
		go m.runSession(session)
		return session, nil
	}, cfg.CacheTTL, cfg.CacheTTL)
	if err != nil {
		return nil, fmt.Errorf("create scan cache: %w", err)
	}
	m.cache = cache

	return m, nil
}

func (m *ScanManager) Config() ScanConfig {
	return m.cfg
}

// GetSession returns the currently active or recently cached ScanSession via sc.
// Concurrent requests share the same scan without triggering duplicate UDP sweeps.
func (m *ScanManager) GetSession(ctx context.Context) (*ScanSession, error) {
	return m.cache.Get(ctx, scanCacheKey)
}

func (m *ScanManager) runSession(session *ScanSession) {
	err := m.executeScan(m.baseCtx, session)
	if err != nil {
		// Do not keep a failed scan stuck in the cache for the entire TTL.
		m.cache.Forget(scanCacheKey)
	}
	session.finish(err)
}

func (m *ScanManager) executeScan(ctx context.Context, session *ScanSession) error {
	linkIndex, err := m.backend.ResolveLink(m.ips[0])
	if err != nil {
		return err
	}

	// Phase 1: Send UDP probes concurrently while polling the ARP table for REACHABLE devices.
	var udpSent atomic.Int32
	udpDone := make(chan struct{})
	go func() {
		defer close(udpDone)
		for i, ip := range m.ips {
			if ctx.Err() != nil {
				return
			}
			_ = m.backend.SendUDPProbe(ctx, ip)
			udpSent.Store(int32(i + 1))

			if m.cfg.UDPInterval > 0 && i < len(m.ips)-1 {
				timer := time.NewTimer(m.cfg.UDPInterval)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}
	}()

	emitReachable := func(neighs []RawNeighbor) {
		for _, n := range neighs {
			if n.State == NeighborReachable && len(n.HardwareAddr) > 0 {
				session.recordDevice(n)
			}
		}
	}

	// Immediate ARP snapshot so devices already REACHABLE in the kernel cache stream right away.
	if neighs, err := m.backend.ListNeighbors(linkIndex); err != nil {
		return err
	} else {
		emitReachable(neighs)
	}

	ticker := time.NewTicker(m.cfg.PollInterval)
	defer ticker.Stop()

phase1:
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-udpDone:
			break phase1
		case <-ticker.C:
			neighs, err := m.backend.ListNeighbors(linkIndex)
			if err != nil {
				return err
			}
			emitReachable(neighs)
			session.updateStatus("scanning_udp", int(udpSent.Load()), len(m.ips), 0)
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	// Transition: UDP sending is finished. Snapshot ARP table once more, emit any newly
	// reachable devices, and collect ONLY devices currently in PENDING state for Phase 2.
	neighs, err := m.backend.ListNeighbors(linkIndex)
	if err != nil {
		return err
	}
	emitReachable(neighs)

	pending := make(map[netip.Addr]struct{})
	for _, n := range neighs {
		if n.State == NeighborPending {
			pending[n.IP] = struct{}{}
		}
	}
	session.updateStatus("resolving_pending", len(m.ips), len(m.ips), len(pending))

	if len(pending) == 0 {
		return nil
	}

	// Phase 2: Poll ONLY the devices that were PENDING when UDP finished.
	deadline := time.NewTimer(m.cfg.PendingTimeout)
	defer deadline.Stop()

	for len(pending) > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return nil
		case <-ticker.C:
		}

		neighs, err := m.backend.ListNeighbors(linkIndex)
		if err != nil {
			return err
		}

		stillPending := make(map[netip.Addr]struct{})
		for _, n := range neighs {
			if _, ok := pending[n.IP]; !ok {
				continue
			}
			switch n.State {
			case NeighborReachable:
				if len(n.HardwareAddr) > 0 {
					session.recordDevice(n)
				}
			case NeighborPending:
				stillPending[n.IP] = struct{}{}
			}
		}

		pending = stillPending
		session.updateStatus("resolving_pending", len(m.ips), len(m.ips), len(pending))
	}

	return nil
}

func enumerateHostIPs(prefix netip.Prefix) ([]netip.Addr, error) {
	if !prefix.IsValid() || !prefix.Addr().Is4() {
		return nil, fmt.Errorf("invalid IPv4 subnet: %s", prefix)
	}
	masked := prefix.Masked()
	bits := masked.Bits()
	if bits < 16 {
		return nil, fmt.Errorf("subnet %s is too large (minimum prefix length /16)", masked)
	}

	addr := masked.Addr()
	if bits == 32 {
		return []netip.Addr{addr}, nil
	}
	if bits == 31 {
		return []netip.Addr{addr, addr.Next()}, nil
	}

	// Exclude network (.0) and broadcast (.255 for /24) addresses.
	total := (1 << (32 - bits)) - 2
	ips := make([]netip.Addr, 0, total)
	cur := addr.Next()
	for i := 0; i < total; i++ {
		ips = append(ips, cur)
		cur = cur.Next()
	}
	return ips, nil
}

func randomSessionID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
