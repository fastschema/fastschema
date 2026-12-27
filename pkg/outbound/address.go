package outbound

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// reservedNetworks are the ranges that do not belong to a public host. For IPv6 they
// are only the ones inside of globalIPv6, everything else is refused anyway.
var reservedNetworks = mustParseNetworks(
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10", // carrier-grade NAT
	"127.0.0.0/8",
	"168.63.129.16", // public, but it is the platform service inside of Azure
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.0.2.0/24",   // documentation
	"192.88.99.0/24", // 6to4 relays
	"192.168.0.0/16",
	"198.18.0.0/15",   // benchmarks
	"198.51.100.0/24", // documentation
	"203.0.113.0/24",  // documentation
	"224.0.0.0/4",     // multicast
	"240.0.0.0/4",     // reserved and broadcast

	"2001::/23",     // Teredo, benchmarks and other protocols
	"2001:db8::/32", // documentation
	"2002::/16",     // 6to4, which contains an IPv4 address
	"3fff::/20",     // documentation
)

var (
	// globalIPv6 is the only part of IPv6 with addresses of public hosts.
	globalIPv6 = netip.MustParsePrefix("2000::/3")
	// nat64 is how a network with only IPv6 reaches an IPv4 address.
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
)

// ParseNetworks parses IP addresses and CIDR ranges for Config.AllowedNetworks.
func ParseNetworks(values []string) ([]netip.Prefix, error) {
	networks := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		network, ok := parseNetwork(strings.TrimSpace(value))
		if !ok {
			return nil, fmt.Errorf("invalid network %q: must be an IP address or a CIDR range", value)
		}
		networks = append(networks, network)
	}

	return networks, nil
}

func parseNetwork(value string) (netip.Prefix, bool) {
	if addr, err := netip.ParseAddr(value); err == nil {
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()), addr.Zone() == ""
	}

	network, err := netip.ParsePrefix(value)
	if err != nil {
		return netip.Prefix{}, false
	}

	// Addresses are compared without the prefix ::ffff:0:0/96 of mapped IPv4 addresses.
	if network.Addr().Is4In6() {
		network = netip.PrefixFrom(network.Addr().Unmap(), network.Bits()-96)
	}

	return network.Masked(), network.IsValid()
}

func mustParseNetworks(values ...string) []netip.Prefix {
	networks, err := ParseNetworks(values)
	if err != nil {
		panic(err)
	}

	return networks
}

// isAllowed returns whether the client can connect to the address: it is public, or
// in a network that the operator allows.
func (c *Client) isAllowed(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if contains(c.allowedNetworks, addr) {
		return true
	}

	if nat64.Contains(addr) {
		bytes := addr.As16()
		return c.isAllowed(netip.AddrFrom4([4]byte(bytes[12:])))
	}

	return (addr.Is4() || globalIPv6.Contains(addr)) && !contains(reservedNetworks, addr)
}

func contains(networks []netip.Prefix, addr netip.Addr) bool {
	return slices.ContainsFunc(networks, func(network netip.Prefix) bool {
		return network.Contains(addr)
	})
}
