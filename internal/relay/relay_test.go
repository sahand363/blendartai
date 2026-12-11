package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func startRelay(t *testing.T, token string, allowPrivate bool) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := &Server{Addr: "127.0.0.1:0", Token: token, CertDir: t.TempDir(), AllowPrivate: allowPrivate}
	go func() { _ = s.Serve(ctx) }()
	for i := 0; i < 200; i++ {
		if a := s.ListenAddr(); a != "" {
			return a
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("relay did not start")
	return ""
}

func client(addr, token string) *http.Client {
	d := &Dialer{Addr: addr, Token: token, Timeout: 5 * time.Second}
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext:     d.DialContext,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // the test target's own cert
	}}
}

func TestRelayCarriesHTTPS(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hello "+r.URL.Path)
	}))
	defer target.Close()
	tok, _ := NewToken()
	addr := startRelay(t, tok, true)

	resp, err := client(addr, tok).Get(target.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "hello /v1/models" {
		t.Fatalf("got %q", b)
	}
}

func TestWrongTokenRefused(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer target.Close()
	tok, _ := NewToken()
	other, _ := NewToken()
	addr := startRelay(t, tok, true)
	_, err := client(addr, other).Get(target.URL)
	if err == nil || !errors.Is(err, ErrAuth) && !strings.Contains(err.Error(), "connect code") {
		t.Fatalf("want auth error, got %v", err)
	}
}

func TestLooksLikeAWebServer(t *testing.T) {
	tok, _ := NewToken()
	addr := startRelay(t, tok, true)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := hc.Get("https://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 404 || !strings.Contains(string(b), "nginx") {
		t.Fatalf("status %d body %q", resp.StatusCode, b)
	}
}

func TestPrivateTargetsRefused(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer target.Close()
	tok, _ := NewToken()
	addr := startRelay(t, tok, false)
	_, err := client(addr, tok).Get(target.URL)
	if err == nil || !strings.Contains(err.Error(), "private address") {
		t.Fatalf("want private address refusal, got %v", err)
	}
}

func TestParse(t *testing.T) {
	cases := map[string]string{
		"relay://1.2.3.4":        "1.2.3.4:443",
		"relay://1.2.3.4:8443":   "1.2.3.4:8443",
		"relay://example.com:22": "example.com:22",
	}
	for in, want := range cases {
		got, err := Parse(in)
		if err != nil || got != want {
			t.Fatalf("%s: got %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"relay://", "relay://1.2.3.4:0", "http://1.2.3.4"} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("%s should fail", bad)
		}
	}
	if !ValidToken(strings.Repeat("a", 43)) || ValidToken("a b") || ValidToken("short") {
		t.Fatal("ValidToken")
	}
}

// A machine in the middle that decrypts and re-encrypts with its own
// certificate must not get through, even though it forwards every byte.
func TestManInTheMiddleRefused(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer target.Close()
	tok, _ := NewToken()
	real := startRelay(t, tok, true)
	cert, err := loadOrMakeCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lis, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	go func() {
		for {
			c, err := lis.Accept()
			if err != nil {
				return
			}
			go func() {
				up, err := tls.Dial("tcp", real, &tls.Config{InsecureSkipVerify: true})
				if err != nil {
					c.Close()
					return
				}
				go io.Copy(up, c)
				io.Copy(c, up)
				c.Close()
				up.Close()
			}()
		}
	}()
	_, err = client(lis.Addr().String(), tok).Get(target.URL)
	if err == nil || !strings.Contains(err.Error(), "connect code") {
		t.Fatalf("want refusal, got %v", err)
	}
}
