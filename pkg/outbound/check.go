package outbound

import (
	"net/netip"
	"net/url"
)

// CheckURL returns the error that Do would return for the URL, as far as it is known
// without a connection: ErrURLNotAllowed, or ErrAddressNotAllowed if the host is an IP
// address that is not allowed.
//
// It is only for an early answer, such as when a URL is saved. The host can be a name,
// or another form of an address such as 127.1, that leads to a forbidden address. Do
// checks the address again when it connects.
func (c *Client) CheckURL(u *url.URL) error {
	host := u.Hostname()
	if err := checkURL(u, Options{}); err != nil {
		return &Error{Host: host, Err: err}
	}

	if addr, err := netip.ParseAddr(host); err == nil && !c.isAllowed(addr) {
		return &Error{Host: host, Err: ErrAddressNotAllowed}
	}

	return nil
}
