// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// isShellCompletion reports whether this run is cobra's hidden completion
// command, which a shell runs to complete a word rather than a person running
// a command.
func isShellCompletion() bool {
	return len(os.Args) > 1 && (os.Args[1] == cobra.ShellCompRequestCmd || os.Args[1] == cobra.ShellCompNoDescRequestCmd)
}

// plainHTTPToRemoteHost reports whether rawURL is plain HTTP to a host other
// than this machine, where a credential sent to it crosses a network
// unencrypted. A URL that does not parse is not reported: whatever uses it
// fails on its own.
func plainHTTPToRemoteHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	return !hostIsLocal(u.Hostname())
}

// hostIsLocal reports whether host names this machine: localhost and the names
// under it (a local server names its registry oci.localhost), a loopback or
// unspecified address, an address of one of this machine's interfaces (on
// Linux, the docker network gateway a kind cluster reaches the server by), or
// host.docker.internal, by which a container reaches the machine it runs on.
func hostIsLocal(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || h == dockerInternalHost {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsUnspecified() || isInterfaceAddress(ip)
}

// isInterfaceAddress reports whether ip is assigned to one of this machine's
// network interfaces. An error listing them leaves ip unrecognized, which
// costs only a warning.
func isInterfaceAddress(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.Equal(ip) {
			return true
		}
	}
	return false
}
