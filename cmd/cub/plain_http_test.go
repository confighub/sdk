// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"net"
	"testing"
)

// An address of one of this machine's interfaces, such as the docker gateway
// a kind cluster reaches a local server by, is this machine.
func TestPlainHTTPToInterfaceAddressIsLocal(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skipf("list interface addresses: %v", err)
	}
	checked := 0
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP.IsLoopback() || ipNet.IP.IsLinkLocalUnicast() {
			continue
		}
		u := "http://" + net.JoinHostPort(ipNet.IP.String(), "9092")
		if plainHTTPToRemoteHost(u) {
			t.Errorf("plainHTTPToRemoteHost(%q) = true for an address of this machine", u)
		}
		checked++
	}
	if checked == 0 {
		t.Skip("no non-loopback interface address to check")
	}
}

func TestPlainHTTPToRemoteHost(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"http://localhost:9090", false},
		{"http://LOCALHOST:9090", false},
		{"http://localhost.:9090", false},
		{"http://oci.localhost:9092", false},
		{"http://127.0.0.1:9090", false},
		{"http://127.0.0.2:9090", false},
		{"http://0.0.0.0:9090", false},
		{"http://[::1]:9090", false},
		{"http://host.docker.internal:9090", false},
		{"https://hub.confighub.com", false},
		{"https://203.0.113.7:9090", false},
		{"http://hub.example.com", true},
		{"HTTP://hub.example.com", true},
		{"http://my-internal-cub:9090", true},
		{"http://10.0.0.5:9090", true},
		{"http://notlocalhost:9090", true},
		{"http://localhost.example.com", true},
		{"", false},
		{"://bad", false},
	}
	for _, c := range cases {
		if got := plainHTTPToRemoteHost(c.url); got != c.want {
			t.Errorf("plainHTTPToRemoteHost(%q) = %v, want %v", c.url, got, c.want)
		}
	}
}
