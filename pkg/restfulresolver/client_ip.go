package restfulresolver

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/gofiber/fiber/v2"
)

const localClientIP = "client_ip"

// ParseTrustedProxies parses IP addresses and CIDR ranges of reverse proxies.
func ParseTrustedProxies(values []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if addr, err := netip.ParseAddr(value); err == nil {
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}

		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted proxy %q: must be an IP address or a CIDR range", value)
		}
		prefixes = append(prefixes, prefix.Masked())
	}

	return prefixes, nil
}

// clientIP returns the address of the client behind trusted proxies.
//
// Every proxy appends the address it received the request from, and a client can
// send any X-Forwarded-For itself. So the header is read from the right, and the
// first address that is not a trusted proxy is the client.
func clientIP(remote netip.Addr, forwardedFor []string, trusted []netip.Prefix) netip.Addr {
	isTrusted := func(addr netip.Addr) bool {
		for _, prefix := range trusted {
			if prefix.Contains(addr) {
				return true
			}
		}
		return false
	}

	client := remote.Unmap()
	hops := strings.Split(strings.Join(forwardedFor, ","), ",")
	for i := len(hops) - 1; i >= 0 && isTrusted(client); i-- {
		hop := strings.TrimSpace(hops[i])
		addr, err := netip.ParseAddr(hop)
		if err != nil {
			addrPort, err := netip.ParseAddrPort(hop)
			if err != nil {
				break
			}
			addr = addrPort.Addr()
		}
		client = addr.Unmap().WithZone("")
	}

	return client
}

func createMiddlewareClientIP(trusted []netip.Prefix) fiber.Handler {
	return func(c *fiber.Ctx) error {
		if remote, ok := netip.AddrFromSlice(c.Context().RemoteIP()); ok {
			forwardedFor := []string{}
			for _, value := range c.Request().Header.PeekAll(fiber.HeaderXForwardedFor) {
				forwardedFor = append(forwardedFor, string(value))
			}
			c.Locals(localClientIP, clientIP(remote, forwardedFor, trusted).String())
		}

		return c.Next()
	}
}
