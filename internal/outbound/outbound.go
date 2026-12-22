// Package outbound is the HTTP client for addresses that the operator names:
// the outbound webhooks and the dead man's switch.
package outbound

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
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

// Cause says why a request failed, in words of its own.
//
// The errors of net/http are never passed on: they name the address, which
// can hold a token, and they quote what the other end answered, which can
// repeat it. What is not recognised is therefore said in general terms.
func Cause(err error) error {
	var (
		dns       *net.DNSError
		timeout   net.Error
		cert      *tls.CertificateVerificationError
		authority x509.UnknownAuthorityError
		hostname  x509.HostnameError
		invalid   x509.CertificateInvalidError
		record    tls.RecordHeaderError
		op        *net.OpError
	)
	switch {
	case errors.Is(err, ErrBlockedAddress):
		return ErrBlockedAddress
	case errors.Is(err, context.Canceled):
		return errors.New("the request was cancelled")
	case errors.As(err, &dns):
		return errors.New("the name of the host could not be resolved")
	case errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("the request timed out")
	case errors.As(err, &cert) && errors.As(err, &authority):
		return errors.New("the TLS certificate of the host is not signed by an authority that is trusted")
	case errors.As(err, &cert) && errors.As(err, &hostname):
		return errors.New("the TLS certificate of the host is not valid for its name")
	case errors.As(err, &cert) && errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return errors.New("the TLS certificate of the host has expired, or is not valid yet")
	case errors.As(err, &cert):
		return errors.New("the TLS certificate of the host could not be verified")
	case errors.As(err, &record), errors.Is(err, http.ErrSchemeMismatch):
		return errors.New("the host did not answer with TLS")
	case errors.As(err, &op) && op.Op == "remote error":
		// The other end sent a TLS alert, which crypto/tls reports this way
		// over TCP: it wants a client certificate, or shares no version or
		// cipher with Beacon.
		return errors.New("the host refused the TLS handshake")
	case errors.Is(err, syscall.ECONNREFUSED):
		return errors.New("the connection was refused")
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("the connection was closed before an answer came")
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return errors.New("the host is not reachable")
	}
	return errors.New("the request failed, or its answer could not be read")
}

// Discard reads a little of an answer, so that the connection can be used
// again. What the other end says is not kept. The caller closes the body.
func Discard(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
}
