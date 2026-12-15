//go:build !agentcompat

package main

import (
	"net"
	"net/http"
)

func openReceiptGateListener() (net.Listener, error) { return nil, nil }

func openDashboardListener(network, address string, _ dashboardListenerKind) (net.Listener, error) {
	return dashboardListen(network, address)
}

func serveDashboardHTTPS(server *http.Server, certificatePath, keyPath string) error {
	addr := server.Addr
	if addr == "" {
		addr = ":https"
	}
	listener, err := openDashboardListener("tcp", addr, dashboardHTTPSListener)
	if err != nil {
		return err
	}
	defer listener.Close()
	return server.ServeTLS(listener, certificatePath, keyPath)
}
