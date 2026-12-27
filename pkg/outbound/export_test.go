package outbound

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/netip"
)

func (c *Client) IsAllowed(addr netip.Addr) bool { return c.isAllowed(addr) }

func (c *Client) SetResolver(resolver *net.Resolver) { c.resolver = resolver }

func (c *Client) UsesProxy() bool { return c.transport.Proxy != nil }

func (c *Client) TrustCertificate(cert *x509.Certificate) {
	if c.transport.TLSClientConfig == nil {
		c.transport.TLSClientConfig = &tls.Config{}
	}
	c.transport.TLSClientConfig.RootCAs = x509.NewCertPool()
	c.transport.TLSClientConfig.RootCAs.AddCert(cert)
}
