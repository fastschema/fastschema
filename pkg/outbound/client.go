// Package outbound sends HTTP requests to addresses that are not trusted, such as
// those of plugins or of users. A request can not reach the machine, the private
// network or the metadata service of a cloud, unless the operator allows it.
package outbound

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

const (
	DefaultTimeout         = 30 * time.Second
	DefaultMaxResponseSize = 5 << 20
	DefaultMaxHeaderSize   = 64 << 10

	connectTimeout = 10 * time.Second
)

// Config is the configuration of a Client.
type Config struct {
	// AllowedNetworks can be reached although they are not public. See ParseNetworks.
	AllowedNetworks []netip.Prefix
	// MaxHeaderSize limits the bytes of the response headers, 0 for the default.
	MaxHeaderSize int64
}

// Options are the limits of one request. A limit of 0 means the default.
type Options struct {
	// Timeout is the time for everything, from the DNS query to the end of the body.
	// The context of the request can end it earlier.
	Timeout time.Duration
	// MaxResponseSize limits the bytes of the body, after decompression.
	MaxResponseSize int64
	// MaxRedirects is how many redirects are followed. With 0, the response is the
	// redirect itself.
	MaxRedirects int
	// CheckURL can refuse the URL of the request and of every redirect. The text of
	// its error is a part of the returned one.
	CheckURL func(*url.URL) error
}

// Client keeps connections for the next requests, so it should be shared. It is safe
// for concurrent use.
type Client struct {
	allowedNetworks []netip.Prefix
	transport       *http.Transport
	resolver        *net.Resolver
}

func New(config Config) *Client {
	c := &Client{allowedNetworks: config.AllowedNetworks}
	if config.MaxHeaderSize <= 0 {
		config.MaxHeaderSize = DefaultMaxHeaderSize
	}

	c.transport = &http.Transport{
		// A proxy would connect to the target instead of dial, without any check.
		Proxy:                  nil,
		DialContext:            c.dial,
		ForceAttemptHTTP2:      true,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    connectTimeout,
		MaxResponseHeaderBytes: config.MaxHeaderSize,
		MaxIdleConns:           32,
		MaxIdleConnsPerHost:    2,
		IdleConnTimeout:        30 * time.Second,
	}

	return c
}

// CloseIdleConnections closes the connections that are kept for the next requests.
func (c *Client) CloseIdleConnections() {
	c.transport.CloseIdleConnections()
}

// dial checks the address right before the connection is made, so it does not matter
// what the name of the host resolved to before.
func (c *Client) dial(ctx context.Context, network, address string) (net.Conn, error) {
	// Two addresses of a host can be tried at the same time.
	allowed := make(chan struct{}, 1)
	dialer := &net.Dialer{
		Timeout:  connectTimeout,
		Resolver: c.resolver,
		ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
			addrPort, err := netip.ParseAddrPort(address)
			if err != nil || !c.isAllowed(addrPort.Addr()) {
				return ErrAddressNotAllowed
			}

			select {
			case allowed <- struct{}{}:
			default:
			}

			return nil
		},
	}

	conn, err := dialer.DialContext(ctx, network, address)
	// The error is the one of the first address.
	if err != nil && len(allowed) > 0 && errors.Is(err, ErrAddressNotAllowed) {
		return nil, errUnreachable
	}

	return conn, err
}

// Do sends the request. The caller must close the body of the response. All errors,
// also those of reading the body, are of the type *Error.
func (c *Client) Do(req *http.Request, options Options) (*http.Response, error) {
	host := req.URL.Hostname()
	if err := checkURL(req.URL, options); err != nil {
		return nil, &Error{Host: host, Err: err}
	}
	if err := checkHeaders(req.Header); err != nil {
		return nil, &Error{Host: host, Err: err}
	}

	if options.Timeout <= 0 {
		options.Timeout = DefaultTimeout
	}
	if options.MaxResponseSize <= 0 {
		options.MaxResponseSize = DefaultMaxResponseSize
	}

	ctx, cancel := context.WithTimeout(req.Context(), options.Timeout)
	client := &http.Client{Transport: c.transport, CheckRedirect: checkRedirect(options)}
	res, err := client.Do(req.WithContext(ctx)) //nolint:gosec // dial checks the address
	if err != nil {
		cancel()
		return nil, &Error{Host: host, Err: err}
	}

	res.Body = &limitedBody{
		body:      res.Body,
		remaining: options.MaxResponseSize,
		host:      host,
		cancel:    cancel,
	}

	return res, nil
}
