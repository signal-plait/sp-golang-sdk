package connection

import (
	"net/http"
	"testing"
	"time"
)

// The default client must not set http.Client.Timeout: it covers reading the
// body, so it would cut a large woven export or a slow upload off partway.
func TestDefaultHTTPClientBoundsEachPhaseButNotTheWholeCall(t *testing.T) {
	c := newDefaultHTTPClient()
	if c.Timeout != 0 {
		t.Errorf("Timeout = %s; an overall timeout cuts long streams off", c.Timeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport = %T, want *http.Transport", c.Transport)
	}
	if tr.TLSHandshakeTimeout <= 0 || tr.TLSHandshakeTimeout > time.Minute {
		t.Errorf("TLSHandshakeTimeout = %s, want a bound", tr.TLSHandshakeTimeout)
	}
	if tr.ResponseHeaderTimeout <= 0 {
		t.Errorf("ResponseHeaderTimeout = %s, want a bound", tr.ResponseHeaderTimeout)
	}
	if tr.DialContext == nil {
		t.Error("DialContext must carry a dial timeout")
	}
	if http.DefaultTransport.(*http.Transport) == tr {
		t.Error("the default client must clone the shared transport, not mutate it")
	}
}

type fakeTransport struct{}

func (fakeTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, nil }

// A host program that replaced http.DefaultTransport (tracing, a test double)
// must not make signalplait.New panic.
func TestDefaultHTTPClientSurvivesAReplacedDefaultTransport(t *testing.T) {
	old := http.DefaultTransport
	http.DefaultTransport = fakeTransport{}
	defer func() { http.DefaultTransport = old }()

	c := newDefaultHTTPClient()
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.TLSHandshakeTimeout <= 0 || tr.ResponseHeaderTimeout <= 0 || tr.DialContext == nil {
		t.Errorf("Transport = %#v, want a bounded *http.Transport", c.Transport)
	}
}
