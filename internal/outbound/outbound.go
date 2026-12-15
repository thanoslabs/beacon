// Package outbound is the HTTP client for addresses that the operator names:
// the outbound webhooks and the dead man's switch.
package outbound

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"
)

// ErrBlockedAddress is why a connection was not made.
var ErrBlockedAddress = errors.New("the address is a link-local one, such as the metadata service of a cloud, which Beacon does not send to")

// maxResponseBytes is how much of a response is read before the connection
// is given up.
const maxResponseBytes = 64 << 10

// NewClient returns a client for such an address.
//
// The address comes from the configuration, which is as trusted as whoever
// may change it, and it is often an internal one: a ticket system, an
// automation. So private and loopback addresses are allowed. What is not:
//
//   - Redirects are not followed. The request goes to the address in the
//     file and nowhere else, with its signature and its headers.
//   - Link-local addresses are refused when the connection is made, after
//     the name was resolved: that is where clouds serve instance
//     credentials, and nothing that takes such requests lives there.
//   - Every attempt is bounded in time. Discard bounds what is read.
func NewClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
				return ErrBlockedAddress
			}
			return nil
		},
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	transport.MaxIdleConnsPerHost = 2
	transport.ResponseHeaderTimeout = 10 * time.Second
	return &http.Client{
		Transport: transport,
		// The pipeline also bounds each attempt; this covers other callers.
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Cause returns why a request failed without the address it was made to,
// which can hold a token.
func Cause(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	if errors.Is(err, ErrBlockedAddress) {
		return ErrBlockedAddress
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Err != nil {
		err = opErr.Err
	}
	return err
}

// Discard reads a little of an answer, so that the connection can be used
// again. What the other end says is not kept. The caller closes the body.
func Discard(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
}
