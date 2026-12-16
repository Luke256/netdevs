//go:build linux

package main

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/vishvananda/netlink"
)

const pendingState = netlink.NUD_DELAY | netlink.NUD_PROBE | netlink.NUD_INCOMPLETE

type linuxProbeBackend struct{}

func NewProbeBackend() ProbeBackend {
	return &linuxProbeBackend{}
}

func (b *linuxProbeBackend) ResolveLink(targetIP netip.Addr) (int, error) {
	routes, err := netlink.RouteGet(net.IP(targetIP.AsSlice()))
	if err != nil || len(routes) == 0 {
		return 0, fmt.Errorf("error getting route for %s: %w", targetIP, err)
	}
	return routes[0].LinkIndex, nil
}

func (b *linuxProbeBackend) ListNeighbors(linkIndex int) ([]RawNeighbor, error) {
	neighs, err := netlink.NeighList(linkIndex, netlink.FAMILY_V4)
	if err != nil {
		return nil, fmt.Errorf("error retrieving ARP table: %w", err)
	}

	result := make([]RawNeighbor, 0, len(neighs))
	for _, neigh := range neighs {
		addr, ok := netip.AddrFromSlice(neigh.IP.To4())
		if !ok {
			continue
		}

		state, status := classifyNetlinkState(neigh.State)
		hw := make(net.HardwareAddr, len(neigh.HardwareAddr))
		copy(hw, neigh.HardwareAddr)

		result = append(result, RawNeighbor{
			IP:           addr,
			HardwareAddr: hw,
			State:        state,
			Status:       status,
		})
	}
	return result, nil
}

func (b *linuxProbeBackend) SendUDPProbe(ctx context.Context, ip netip.Addr) error {
	dialer := net.Dialer{Timeout: 80 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "udp4", net.JoinHostPort(ip.String(), "9"))
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write([]byte{0})
	return err
}

func classifyNetlinkState(nud int) (NeighborState, string) {
	switch {
	case nud&netlink.NUD_REACHABLE != 0:
		return NeighborReachable, "Reachable"
	case nud&pendingState != 0:
		switch {
		case nud&netlink.NUD_DELAY != 0:
			return NeighborPending, "Delay"
		case nud&netlink.NUD_PROBE != 0:
			return NeighborPending, "Probe"
		default:
			return NeighborPending, "Incomplete"
		}
	case nud&netlink.NUD_STALE != 0:
		return NeighborOther, "Stale"
	case nud&netlink.NUD_FAILED != 0:
		return NeighborOther, "Failed"
	default:
		return NeighborOther, "Unknown"
	}
}
