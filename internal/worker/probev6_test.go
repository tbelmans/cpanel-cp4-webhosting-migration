package worker

import (
	"context"
	"net"
	"testing"
)

func TestProbeV6(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback:", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	_, open, _ := net.SplitHostPort(ln.Addr().String())

	// A port nobody listens on: take one and let it go.
	ln2, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Fatal(err)
	}
	_, closed, _ := net.SplitHostPort(ln2.Addr().String())
	ln2.Close()

	saved := probeV6Ports
	defer func() { probeV6Ports = saved }()

	probeV6Ports = []string{open}
	if err := probeV6(context.Background(), "::1"); err != nil {
		t.Fatalf("listening port: %v", err)
	}
	probeV6Ports = []string{open, closed}
	if err := probeV6(context.Background(), "::1"); err == nil {
		t.Fatal("closed second port: want an error")
	}
}
