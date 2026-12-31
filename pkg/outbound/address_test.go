package outbound_test

import (
	"net/netip"
	"testing"

	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var forbiddenAddresses = map[string][]string{
	"unspecified":            {"0.0.0.0", "0.1.2.3", "::"},
	"loopback":               {"127.0.0.1", "127.255.255.254", "::1"},
	"private":                {"10.0.0.0", "10.255.255.255", "172.16.0.1", "172.31.255.255", "192.168.0.1", "192.168.255.255", "fc00::1", "fdff::1"},
	"link-local":             {"169.254.0.1", "169.254.255.255", "fe80::1", "fe80::1%eth0", "febf::1"},
	"site-local":             {"fec0::1"},
	"cloud metadata":         {"169.254.169.254", "fd00:ec2::254", "168.63.129.16", "100.100.100.200", "192.0.0.192"},
	"carrier-grade NAT":      {"100.64.0.0", "100.127.255.255"},
	"multicast":              {"224.0.0.1", "239.255.255.255", "ff02::1", "ff0e::1"},
	"broadcast":              {"255.255.255.255"},
	"reserved":               {"240.0.0.1", "254.255.255.255", "192.0.0.1", "192.88.99.1", "100::1", "2001:10::1", "2001:20::1", "4000::1", "5f00::1"},
	"documentation":          {"192.0.2.1", "198.51.100.1", "203.0.113.1", "2001:db8::1", "3fff::1"},
	"benchmarking":           {"198.18.0.1", "198.19.255.255", "2001:2::1"},
	"IPv4-mapped":            {"::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254"},
	"IPv4-compatible":        {"::127.0.0.1", "::10.0.0.1", "::8.8.8.8"},
	"NAT64":                  {"64:ff9b::127.0.0.1", "64:ff9b::10.0.0.1", "64:ff9b::169.254.169.254"},
	"local NAT64":            {"64:ff9b:1::1", "64:ff9b:1:a00:0:100::", "64:ff9b:1::8.8.8.8"},
	"6to4":                   {"2002:7f00:1::1", "2002:a00:1::1", "2002:a9fe:a9fe::1"},
	"Teredo":                 {"2001:0:a00:1::1", "2001:0:808:808:0:0:80ff:fffe", "2001::1"},
	"IPv4-translated (SIIT)": {"::ffff:0:127.0.0.1"},
}

func TestForbiddenAddresses(t *testing.T) {
	client := outbound.New(outbound.Config{})
	for name, addresses := range forbiddenAddresses {
		for _, address := range addresses {
			assert.False(t, client.IsAllowed(netip.MustParseAddr(address)), "%s: %s", name, address)
		}
	}
	assert.False(t, client.IsAllowed(netip.Addr{}))
}

func TestPublicAddresses(t *testing.T) {
	client := outbound.New(outbound.Config{})
	for _, address := range []string{
		"1.1.1.1", "8.8.8.8", "9.255.255.255", "11.0.0.0", "100.63.255.255", "100.128.0.0", "126.255.255.255",
		"128.0.0.1", "169.253.255.255", "169.255.0.0", "172.15.255.255", "172.32.0.0", "192.167.255.255",
		"192.169.0.0", "198.17.255.255", "198.20.0.0", "223.255.255.255",
		"2606:4700:4700::1111", "2001:4860:4860::8888", "2a00:1450:4001::1",
		// Networks with only IPv6 reach IPv4 through these addresses.
		"::ffff:8.8.8.8", "64:ff9b::8.8.8.8",
	} {
		assert.True(t, client.IsAllowed(netip.MustParseAddr(address)), address)
	}
}

func TestAllowedNetworks(t *testing.T) {
	networks, err := outbound.ParseNetworks([]string{" 10.1.0.0/16 ", "127.0.0.1", "fd00::/8", "::1", "::ffff:192.168.1.0/120"})
	require.NoError(t, err)
	client := outbound.New(outbound.Config{AllowedNetworks: networks})

	for address, allowed := range map[string]bool{
		"10.1.2.3":            true,
		"10.2.0.1":            false,
		"127.0.0.1":           true,
		"127.0.0.2":           false,
		"::1":                 true,
		"fd12::1":             true,
		"fc00::1":             false,
		"192.168.1.9":         true,
		"192.168.2.9":         false,
		"::ffff:10.1.2.3":     true,
		"::ffff:10.2.2.3":     false,
		"64:ff9b::10.1.2.3":   true,
		"64:ff9b::10.2.2.3":   false,
		"169.254.169.254":     false,
		"8.8.8.8":             true,
		"2002:a01:203::1":     false,
		"64:ff9b:1::10.1.2.3": false,
	} {
		assert.Equal(t, allowed, client.IsAllowed(netip.MustParseAddr(address)), address)
	}
}

func TestParseNetworksErrors(t *testing.T) {
	for _, value := range []string{"", "localhost", "10.0.0.0/33", "10.0.0", "fe80::1%eth0", "10.0.0.0-10.0.0.9", "::ffff:0:0/90"} {
		_, err := outbound.ParseNetworks([]string{"10.0.0.1", value})
		assert.ErrorContains(t, err, "must be an IP address or a CIDR range", value)
	}
}
