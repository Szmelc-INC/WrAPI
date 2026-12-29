package driver

import (
	"net/url"
	"strings"
)

// Host is the host name of an address, in lower case ("": none).
func Host(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// OnHosts tells whether an address is on one of the hosts or a subdomain.
func OnHosts(raw string, hosts []string) bool {
	h := Host(raw)
	for _, want := range hosts {
		if h == want || strings.HasSuffix(h, "."+want) {
			return true
		}
	}
	return false
}
