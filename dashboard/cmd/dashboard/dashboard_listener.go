package main

import (
	"context"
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
