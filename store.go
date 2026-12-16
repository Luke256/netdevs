package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	defaultDBPath = "data.db"
	initSQL       = `
	CREATE TABLE IF NOT EXISTS ouis (
		prefix TEXT PRIMARY KEY,
		vendor TEXT NOT NULL
	) WITHOUT ROWID;

	CREATE TABLE IF NOT EXISTS metadata (
		key        TEXT PRIMARY KEY,
		value      TEXT NOT NULL,
		updated_at INTEGER NOT NULL
	) WITHOUT ROWID;

	CREATE TABLE IF NOT EXISTS devices (
		mac           TEXT PRIMARY KEY,
		label         TEXT NOT NULL DEFAULT '',
		is_tracked    INTEGER NOT NULL DEFAULT 1
	);
	`
	ouiURL = "https://standards-oui.ieee.org/oui/oui.txt"
)

var (
	ErrInvalidMAC       = errors.New("invalid MAC address")
	ErrOUIUpdateRunning = errors.New("OUI update is already in progress")
)

type Device struct {
	MAC         string `json:"mac"`
	IP          string `json:"ip"`
	Label       string `json:"label"`
	IsTracked   bool   `json:"is_tracked"`
	Vendor      string `json:"vendor"`
	IsKnown     bool   `json:"is_known"`
	IsRandomMAC bool   `json:"is_random_mac"`
	Status      string `json:"status"`
}

type KnownDevice struct {
	MAC         string `json:"mac"`
	Label       string `json:"label"`
	IsTracked   bool   `json:"is_tracked"`
	Vendor      string `json:"vendor"`
	IsRandomMAC bool   `json:"is_random_mac"`
}

type OUIStatus struct {
	Count     int    `json:"count"`
	ETag      string `json:"etag"`
	UpdatedAt int64  `json:"updated_at"`
}

type OUIUpdateResult struct {
	Updated     bool  `json:"updated"`
	NotModified bool  `json:"not_modified"`
	Count       int   `json:"count"`
	UpdatedAt   int64 `json:"updated_at"`
}

type Store struct {
	db      *sql.DB
	ouiLock sync.Mutex
}

func OpenStore(dbPath string) (*Store, error) {
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db directory: %w", err)
		}
	}

	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}

	// SQLite works best with a single writer connection to avoid SQLITE_BUSY under concurrent writes.
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(initSQL); err != nil {
		db.Close()
		return nil, err
	}

	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func NormalizeMAC(raw string) (string, net.HardwareAddr, error) {
	trimmed := strings.TrimSpace(raw)
	hw, err := net.ParseMAC(trimmed)
	if err != nil || len(hw) != 6 {
		return "", nil, ErrInvalidMAC
	}
	return strings.ToLower(hw.String()), hw, nil
}

func isRandomMAC(mac net.HardwareAddr) bool {
	return len(mac) > 0 && mac[0]&0x02 != 0
}

func (s *Store) lookupVendor(ctx context.Context, mac net.HardwareAddr) (string, bool) {
	random := isRandomMAC(mac)
	if random {
		return "Random MAC", true
	}
	if len(mac) < 3 {
		return "Unknown", false
	}

	prefix := fmt.Sprintf("%02X%02X%02X", mac[0], mac[1], mac[2])
	var vendor string
	if err := s.db.QueryRowContext(ctx, "SELECT vendor FROM ouis WHERE prefix = ?", prefix).Scan(&vendor); err != nil {
		return "Unknown", false
	}
	return vendor, false
}

func (s *Store) EnrichDevice(ctx context.Context, raw ScannedDevice) Device {
	hw, _ := net.ParseMAC(raw.MAC)
	macStr := strings.ToLower(raw.MAC)
	if len(hw) > 0 {
		macStr = strings.ToLower(hw.String())
	}

	vendor, random := s.lookupVendor(ctx, hw)
	dev := Device{
		MAC:         macStr,
		IP:          raw.IP,
		Vendor:      vendor,
		IsRandomMAC: random,
		Status:      raw.Status,
	}

	var tracked int
	err := s.db.QueryRowContext(ctx, "SELECT label, is_tracked FROM devices WHERE mac = ?", macStr).Scan(&dev.Label, &tracked)
	if err == nil {
		dev.IsTracked = tracked != 0
		dev.IsKnown = true
	}

	return dev
}

func (s *Store) ListKnownDevices(ctx context.Context) ([]KnownDevice, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT mac, label, is_tracked FROM devices ORDER BY LOWER(label) ASC, mac ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type rowItem struct {
		mac     string
		label   string
		tracked int
	}
	var items []rowItem
	for rows.Next() {
		var item rowItem
		if err := rows.Scan(&item.mac, &item.label, &item.tracked); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	result := make([]KnownDevice, 0, len(items))
	for _, item := range items {
		hw, _ := net.ParseMAC(item.mac)
		vendor, random := s.lookupVendor(ctx, hw)
		result = append(result, KnownDevice{
			MAC:         strings.ToLower(item.mac),
			Label:       item.label,
			IsTracked:   item.tracked != 0,
			Vendor:      vendor,
			IsRandomMAC: random,
		})
	}
	return result, nil
}

func (s *Store) SaveKnownDevice(ctx context.Context, mac, label string, isTracked bool) (KnownDevice, error) {
	normMAC, hw, err := NormalizeMAC(mac)
	if err != nil {
		return KnownDevice{}, err
	}

	tracked := 0
	if isTracked {
		tracked = 1
	}

	label = strings.TrimSpace(label)
	_, err = s.db.ExecContext(ctx,
		"INSERT OR REPLACE INTO devices (mac, label, is_tracked) VALUES (?, ?, ?)",
		normMAC, label, tracked,
	)
	if err != nil {
		return KnownDevice{}, err
	}

	vendor, random := s.lookupVendor(ctx, hw)
	return KnownDevice{
		MAC:         normMAC,
		Label:       label,
		IsTracked:   isTracked,
		Vendor:      vendor,
		IsRandomMAC: random,
	}, nil
}

func (s *Store) DeleteKnownDevice(ctx context.Context, mac string) (bool, error) {
	normMAC, _, err := NormalizeMAC(mac)
	if err != nil {
		// Fall back to lowercased raw MAC so legacy malformed keys (if any) can still be deleted.
		normMAC = strings.ToLower(strings.TrimSpace(mac))
		if normMAC == "" {
			return false, ErrInvalidMAC
		}
	}

	res, err := s.db.ExecContext(ctx, "DELETE FROM devices WHERE mac = ?", normMAC)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

func (s *Store) GetOUIStatus(ctx context.Context) (OUIStatus, error) {
	var status OUIStatus
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ouis").Scan(&status.Count); err != nil {
		return OUIStatus{}, err
	}
	_ = s.db.QueryRowContext(ctx, "SELECT value, updated_at FROM metadata WHERE key = 'oui_etag'").Scan(&status.ETag, &status.UpdatedAt)
	return status, nil
}

func (s *Store) UpdateOUI(ctx context.Context) (OUIUpdateResult, error) {
	if !s.ouiLock.TryLock() {
		return OUIUpdateResult{}, ErrOUIUpdateRunning
	}
	defer s.ouiLock.Unlock()

	var etag string
	var prevUpdatedAt int64
	_ = s.db.QueryRowContext(ctx, "SELECT value, updated_at FROM metadata WHERE key = 'oui_etag'").Scan(&etag, &prevUpdatedAt)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ouiURL, nil)
	if err != nil {
		return OUIUpdateResult{}, fmt.Errorf("create HTTP request: %w", err)
	}
	req.Header.Set("User-Agent", "device-tester/1.0")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return OUIUpdateResult{}, fmt.Errorf("fetch OUI data: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		var count int
		_ = s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ouis").Scan(&count)
		return OUIUpdateResult{
			Updated:     false,
			NotModified: true,
			Count:       count,
			UpdatedAt:   prevUpdatedAt,
		}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return OUIUpdateResult{}, fmt.Errorf("fetch OUI data: HTTP status %d", resp.StatusCode)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return OUIUpdateResult{}, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "DELETE FROM ouis"); err != nil {
		return OUIUpdateResult{}, fmt.Errorf("clear OUI table: %w", err)
	}

	stmt, err := tx.PrepareContext(ctx, "INSERT OR REPLACE INTO ouis (prefix, vendor) VALUES (?, ?)")
	if err != nil {
		return OUIUpdateResult{}, fmt.Errorf("prepare insert statement: %w", err)
	}
	defer stmt.Close()

	count := 0
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		prefix, vendor, ok := strings.Cut(scanner.Text(), "(base 16)")
		if !ok {
			continue
		}
		prefix = strings.TrimSpace(prefix)
		vendor = strings.TrimSpace(vendor)
		if len(prefix) == 6 {
			if _, err := stmt.ExecContext(ctx, prefix, vendor); err != nil {
				return OUIUpdateResult{}, fmt.Errorf("insert OUI entry: %w", err)
			}
			count++
		}
	}
	if err := scanner.Err(); err != nil {
		return OUIUpdateResult{}, fmt.Errorf("read OUI data: %w", err)
	}

	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx,
		"INSERT OR REPLACE INTO metadata (key, value, updated_at) VALUES ('oui_etag', ?, ?)",
		resp.Header.Get("ETag"), now,
	); err != nil {
		return OUIUpdateResult{}, fmt.Errorf("update metadata: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return OUIUpdateResult{}, fmt.Errorf("commit transaction: %w", err)
	}

	return OUIUpdateResult{
		Updated:   true,
		Count:     count,
		UpdatedAt: now,
	}, nil
}
