package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
)

//go:embed web/*
var webAssets embed.FS

type Server struct {
	store   *Store
	scanner *ScanManager
}

func NewEchoServer(store *Store, scanner *ScanManager) *echo.Echo {
	s := &Server{
		store:   store,
		scanner: scanner,
	}

	e := echo.New()
	e.Use(middleware.RequestLogger())
	e.Use(middleware.Recover())

	api := e.Group("/api")
	api.GET("/info", s.handleInfo)
	api.GET("/scan/stream", s.handleScanStream)
	api.GET("/known-devices", s.handleListKnownDevices)
	api.POST("/known-devices", s.handleUpsertKnownDevice)
	api.PUT("/known-devices/:mac", s.handleUpdateKnownDevice)
	api.DELETE("/known-devices/:mac", s.handleDeleteKnownDevice)
	api.GET("/oui/status", s.handleOUIStatus)
	api.POST("/oui/update", s.handleOUIUpdate)

	webFS := echo.MustSubFS(webAssets, "web")
	e.StaticFS("/", webFS)

	return e
}

func (s *Server) handleInfo(c *echo.Context) error {
	ouiStatus, err := s.store.GetOUIStatus(c.Request().Context())
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}

	cfg := s.scanner.Config()
	return c.JSON(http.StatusOK, map[string]any{
		"subnet":            cfg.Subnet.String(),
		"cache_ttl_seconds": int(cfg.CacheTTL.Seconds()),
		"oui":               ouiStatus,
	})
}

func (s *Server) handleScanStream(c *echo.Context) error {
	ctx := c.Request().Context()

	session, err := s.scanner.GetSession(ctx)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}

	w := c.Response()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)

	writeSSE := func(eventName string, payload any) error {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, data); err != nil {
			return err
		}
		return rc.Flush()
	}

	snapshot, status, done, scanErr, ch, unsubscribe := session.Subscribe()
	defer unsubscribe()

	if err := writeSSE(string(ScanEventStatus), status); err != nil {
		return nil
	}

	for _, raw := range snapshot {
		dev := s.store.EnrichDevice(ctx, raw)
		if err := writeSSE(string(ScanEventDevice), dev); err != nil {
			return nil
		}
	}

	if done {
		if scanErr != nil {
			_ = writeSSE(string(ScanEventError), map[string]string{"message": scanErr.Error()})
			return nil
		}
		_ = writeSSE(string(ScanEventDone), status)
		return nil
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-ch:
			if !ok {
				return nil
			}
			switch ev.Type {
			case ScanEventDevice:
				if ev.Device != nil {
					dev := s.store.EnrichDevice(ctx, *ev.Device)
					if err := writeSSE(string(ScanEventDevice), dev); err != nil {
						return nil
					}
				}
			case ScanEventStatus:
				if ev.Status != nil {
					if err := writeSSE(string(ScanEventStatus), ev.Status); err != nil {
						return nil
					}
				}
			case ScanEventDone:
				if ev.Status != nil {
					_ = writeSSE(string(ScanEventDone), ev.Status)
				}
				return nil
			case ScanEventError:
				_ = writeSSE(string(ScanEventError), map[string]string{"message": ev.Error})
				return nil
			}
		}
	}
}

type knownDeviceRequest struct {
	MAC       string `json:"mac"`
	Label     string `json:"label"`
	IsTracked bool   `json:"is_tracked"`
}

func (s *Server) handleListKnownDevices(c *echo.Context) error {
	devices, err := s.store.ListKnownDevices(c.Request().Context())
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]any{"devices": devices})
}

func (s *Server) handleUpsertKnownDevice(c *echo.Context) error {
	var req knownDeviceRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
	}

	dev, err := s.store.SaveKnownDevice(c.Request().Context(), req.MAC, req.Label, req.IsTracked)
	if err != nil {
		if errors.Is(err, ErrInvalidMAC) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid MAC address format (e.g. aa:bb:cc:dd:ee:ff)"})
		}
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]any{"device": dev})
}

func (s *Server) handleUpdateKnownDevice(c *echo.Context) error {
	macParam, err := url.PathUnescape(c.Param("mac"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid MAC parameter"})
	}

	var req knownDeviceRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
	}

	dev, err := s.store.SaveKnownDevice(c.Request().Context(), macParam, req.Label, req.IsTracked)
	if err != nil {
		if errors.Is(err, ErrInvalidMAC) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid MAC address format"})
		}
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]any{"device": dev})
}

func (s *Server) handleDeleteKnownDevice(c *echo.Context) error {
	macParam, err := url.PathUnescape(c.Param("mac"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid MAC parameter"})
	}

	deleted, err := s.store.DeleteKnownDevice(c.Request().Context(), macParam)
	if err != nil {
		if errors.Is(err, ErrInvalidMAC) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid MAC address"})
		}
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	if !deleted {
		return c.JSON(http.StatusNotFound, map[string]string{"error": "device not found"})
	}
	return c.JSON(http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleOUIStatus(c *echo.Context) error {
	status, err := s.store.GetOUIStatus(c.Request().Context())
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, status)
}

func (s *Server) handleOUIUpdate(c *echo.Context) error {
	res, err := s.store.UpdateOUI(c.Request().Context())
	if err != nil {
		if errors.Is(err, ErrOUIUpdateRunning) {
			return c.JSON(http.StatusConflict, map[string]string{"error": err.Error()})
		}
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, res)
}
