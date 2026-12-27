package outbound_test

import (
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// literalURL returns a URL with the address as host. A zone is escaped in a URL.
func literalURL(address string) *url.URL {
	host := strings.ReplaceAll(address, "%", "%25")
	if netip.MustParseAddr(address).Is6() {
		host = "[" + host + "]"
	}
	u, err := url.Parse("https://" + host + ":8443/hook?token=secret")
	if err != nil {
		panic(err)
	}
	return u
}

func TestCheckURLForbiddenAddresses(t *testing.T) {
	client := outbound.New(outbound.Config{})
	for name, addresses := range forbiddenAddresses {
		for _, address := range addresses {
			err := client.CheckURL(literalURL(address))
			require.ErrorIs(t, err, outbound.ErrAddressNotAllowed, "%s: %s", name, address)
			assert.NotContains(t, err.Error(), "secret")
		}
	}

	for _, address := range []string{"8.8.8.8", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		assert.NoError(t, client.CheckURL(literalURL(address)), address)
	}
}

func TestCheckURLAllowedNetworks(t *testing.T) {
	networks, err := outbound.ParseNetworks([]string{"127.0.0.1", "10.1.0.0/16", "fd00::/8"})
	require.NoError(t, err)
	client := outbound.New(outbound.Config{AllowedNetworks: networks})

	for address, allowed := range map[string]bool{
		"127.0.0.1": true, "::ffff:127.0.0.1": true, "10.1.2.3": true, "fd12::1": true,
		"127.0.0.2": false, "10.2.0.1": false, "::1": false, "169.254.169.254": false,
	} {
		err := client.CheckURL(literalURL(address))
		assert.Equal(t, allowed, err == nil, "%s: %v", address, err)
	}
}

func TestCheckURLRefusedURLs(t *testing.T) {
	client := localClient(t, outbound.Config{})
	for _, target := range []string{
		"ftp://example.com/", "file:///etc/passwd", "//example.com/", "/path", "", "http://", "https://:443/", "http:opaque",
		"https://user@example.com/", "https://user:pass@example.com/", "https://@example.com/",
	} {
		u, err := url.Parse(target)
		require.NoError(t, err)
		err = client.CheckURL(u)
		require.ErrorIs(t, err, outbound.ErrURLNotAllowed, target)
		assert.NotContains(t, err.Error(), "pass@")
	}
}

// Names are not resolved. Other forms of an IPv4 address are names here too. When
// connecting, the resolver of Go does not find those with only digits and dots, but the
// one of the system can return the address, which is refused then.
func TestCheckURLNames(t *testing.T) {
	var calls atomic.Int32
	server := startServer(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	dns := newDNSServer(t, map[string][]string{"internal.example": {"127.0.0.1"}, "0x7f.1": {"127.0.0.1"}})
	withDNS, withSystem := outbound.New(outbound.Config{}), outbound.New(outbound.Config{})
	withDNS.SetResolver(dns.resolver())

	for name, resolved := range map[string]bool{
		"internal.example": true, "0x7f.1": true,
		"2130706433": false, "127.1": false, "0177.0.0.1": false, "127.0.0.1.": false,
	} {
		target := "http://" + name + ":" + portOf(t, server) + "/"
		u, err := url.Parse(target)
		require.NoError(t, err)
		require.NoError(t, withDNS.CheckURL(u), name)

		_, _, err = get(withDNS, target, outbound.Options{Timeout: 5 * time.Second})
		require.Error(t, err, name)
		assert.Equal(t, resolved, errors.Is(err, outbound.ErrAddressNotAllowed), "%s: %v", name, err)

		if name != "internal.example" {
			_, _, err = get(withSystem, target, outbound.Options{Timeout: 5 * time.Second})
			assert.Error(t, err, name)
			t.Logf("%s with the resolver of the system: %v", name, err)
		}
	}
	assert.Zero(t, calls.Load())
}
