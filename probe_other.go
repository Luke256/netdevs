//go:build !linux

package main

import (
	"context"
	"errors"
	"net/netip"
)

var errLinuxOnly = errors.New("ARP neighbor scanning via netlink is only supported on Linux")

type unsupportedProbeBackend struct{}

func NewProbeBackend() ProbeBackend {
	return &unsupportedProbeBackend{}
}

func (b *unsupportedProbeBackend) ResolveLink(targetIP netip.Addr) (int, error) {
	return 0, errLinuxOnly
}

func (b *unsupportedProbeBackend) ListNeighbors(linkIndex int) ([]RawNeighbor, error) {
	return nil, errLinuxOnly
}

func (b *unsupportedProbeBackend) SendUDPProbe(ctx context.Context, ip netip.Addr) error {
	return errLinuxOnly
}
