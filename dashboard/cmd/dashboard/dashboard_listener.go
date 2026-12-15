package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"time"
)

type dashboardListenerKind string

const (
	dashboardHTTPListener    dashboardListenerKind = "http"
	dashboardHTTPSListener   dashboardListenerKind = "https"
	dashboardReceiptListener dashboardListenerKind = "receipt"
)

var dashboardListenConfig = net.ListenConfig{
	KeepAliveConfig: net.KeepAliveConfig{
		Enable:   true,
		Idle:     30 * time.Second,
		Interval: 10 * time.Second,
		Count:    3,
	},
}

func dashboardListen(network, address string) (net.Listener, error) {
	return dashboardListenConfig.Listen(context.Background(), network, address)
}

func dashboardListenerAddress(host string, port uint16) string {
	return fmt.Sprintf("%s:%d", host, port)
}

func openDashboardHTTPS(address string, port uint16, certPath, keyPath string) (net.Listener, *tls.Certificate, error) {
	if port == 0 {
		return nil, nil, nil
	}
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, nil, fmt.Errorf("https: load certificate: %w", err)
	}
	l, err := openDashboardListener("tcp", address, dashboardHTTPSListener)
	if err != nil {
		return nil, nil, fmt.Errorf("https: %w", err)
	}
	return l, &cert, nil
}
