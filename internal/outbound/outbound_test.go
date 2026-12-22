package outbound_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/outbound"
)

const token = "address-token-marker-5e1b"

// raw is a server that answers each request with what reply makes of its
// first line, which need not be HTTP.
func raw(t *testing.T, reply func(requestLine string) string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() }) //nolint:errcheck,gosec // test cleanup
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(c).ReadString('\n')
			_, _ = c.Write([]byte(reply(strings.TrimSpace(line))))
			c.Close() //nolint:errcheck,gosec // test cleanup
		}
	}()
	return "http://" + l.Addr().String()
}

// TestCauseNamesNothing: whatever goes wrong, the error has neither the
// address nor anything that the other end said.
func TestCauseNamesNothing(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	secure := httptest.NewTLSServer(http.NotFoundHandler())
	defer secure.Close()
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	const general = "the request failed, or its answer could not be read"

	for _, tt := range []struct{ name, base, want string }{
		{"a redirect to an address that cannot be parsed", raw(t, func(line string) string {
			return "HTTP/1.1 302 Found\r\nLocation: http://x" + strings.Fields(line)[1] + "%zz\r\nContent-Length: 0\r\n\r\n"
		}), general},
		{"an answer that repeats the request", raw(t, func(line string) string { return line + "\r\n\r\n" }), general},
		{"a header that repeats the request", raw(t, func(line string) string { return "HTTP/1.1 200 OK\r\n" + line + "\r\n\r\n" }), general},
		{"no answer", raw(t, func(string) string { return "" }), "the connection was closed before an answer came"},
		{"refused", closed.URL, "the connection was refused"},
		{"too slow", slow.URL, "the request timed out"},
		{"a certificate nobody vouches for", secure.URL, "the TLS certificate of the host is not signed by an authority that is trusted"},
		{"TLS to a server without it", strings.Replace(plain.URL, "http:", "https:", 1), "the host did not answer with TLS"},
		{"an unknown host", "http://" + token + ".invalid", "the name of the host could not be resolved"},
		{"a link-local address", "http://169.254.169.254", outbound.ErrBlockedAddress.Error()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, tt.base+"/"+token, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := outbound.NewClient().Do(req)
			if err == nil {
				resp.Body.Close() //nolint:errcheck,gosec // test cleanup
				t.Fatalf("the request succeeded with %d", resp.StatusCode)
			}
			got := outbound.Cause(err).Error()
			if got != tt.want {
				t.Errorf("Cause = %q, want %q (from %v)", got, tt.want, err)
			}
			if strings.Contains(got, token) {
				t.Errorf("Cause names the address: %q", got)
			}
		})
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	asked := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer s.Close()
	resp, err := outbound.NewClient().Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // test cleanup
	outbound.Discard(resp)
	if resp.StatusCode != http.StatusFound || asked != 1 {
		t.Errorf("status %d after %d requests, want the redirect itself after one", resp.StatusCode, asked)
	}
}

// TestCauseNamesARefusedHandshake: a real server that wants a client
// certificate ends the handshake with an alert, and that is not a host that
// does not speak TLS.
func TestCauseNamesARefusedHandshake(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	client := srv.Client()
	resp, err := client.Get(srv.URL + "/" + token)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("the request succeeded without a client certificate")
	}
	if got, want := outbound.Cause(err).Error(), "the host refused the TLS handshake"; got != want {
		t.Errorf("Cause(%v) = %q, want %q", err, got, want)
	}
}

// TestCauseTellsTLSFailuresApart: a certificate that is not trusted, one for
// another name and one that has expired need different fixes, and a host
// that refuses the handshake is not one that does not speak TLS.
func TestCauseTellsTLSFailuresApart(t *testing.T) {
	verification := func(err error) error {
		return &url.Error{Op: "Get", URL: "https://" + token, Err: &tls.CertificateVerificationError{Err: err}}
	}
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"unknown authority", verification(x509.UnknownAuthorityError{}), "the TLS certificate of the host is not signed by an authority that is trusted"},
		{"another name", verification(x509.HostnameError{Certificate: &x509.Certificate{}, Host: token}), "the TLS certificate of the host is not valid for its name"},
		{"expired", verification(x509.CertificateInvalidError{Reason: x509.Expired, Detail: token}), "the TLS certificate of the host has expired, or is not valid yet"},
		{"another fault of the certificate", verification(x509.CertificateInvalidError{Reason: x509.IncompatibleUsage}), "the TLS certificate of the host could not be verified"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := outbound.Cause(tt.err).Error()
			if got != tt.want {
				t.Errorf("Cause = %q, want %q", got, tt.want)
			}
			if strings.Contains(got, token) {
				t.Errorf("Cause names the address: %q", got)
			}
		})
	}
}
