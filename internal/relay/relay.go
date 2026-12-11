// Package relay is the "foreign server" outbound route: a tiny TLS relay
// that runs on a server abroad, and the client side the panel dials it with.
//
// The panel makes a random token and shows one command; the user runs it on
// the foreign server, which installs `blendartai-server relay` as a service.
// From then on the panel opens a TLS connection to the relay (it looks like
// any HTTPS site) and asks it, with an HTTP CONNECT, to open a TCP stream to
// the AI provider. TLS to the provider runs inside that stream, end to end.
//
// Both sides prove they know the token without sending it: the panel sends
// HMAC(token, "c|"+nonce+"|"+certFP) and the relay answers with
// HMAC(token, "r|"+nonce+"|"+certFP), where certFP is the SHA-256 of the
// relay's certificate as the panel saw it. A machine in the middle shows a
// different certificate, so its proof can never match, and a stranger
// without the token gets a plain 404 like any web server.
package relay

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Scheme is how the outbound setting names a relay: relay://host:port.
const Scheme = "relay://"

// DefaultPort is the port the relay listens on unless the user picks another.
const DefaultPort = 443

// IsRelay says whether a proxy setting is a relay.
func IsRelay(raw string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), Scheme)
}

// NewToken makes a random token (43 URL-safe characters).
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// ValidToken checks a token's shape so it is safe inside a shell command.
func ValidToken(t string) bool {
	if len(t) < 32 || len(t) > 128 {
		return false
	}
	for _, c := range t {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// Parse reads relay://host:port and returns host:port (port 443 when empty).
func Parse(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "relay") || u.Hostname() == "" {
		return "", fmt.Errorf("bad relay address %q, want relay://IP:port", raw)
	}
	port := u.Port()
	if port == "" {
		port = strconv.Itoa(DefaultPort)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("bad relay port %q", port)
	}
	return net.JoinHostPort(u.Hostname(), port), nil
}

func proof(token, side, nonce, fp string) string {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte(side + "|" + nonce + "|" + fp))
	return hex.EncodeToString(m.Sum(nil))
}

func certFP(der []byte) string {
	s := sha256.Sum256(der)
	return hex.EncodeToString(s[:])
}

// ---------- client (the panel) ----------

// Dialer opens streams through a relay. It is safe for concurrent use.
type Dialer struct {
	Addr  string // relay host:port
	Token string
	// Timeout for reaching the relay and getting its answer.
	Timeout time.Duration
}

// ErrAuth means the relay did not accept the token, or did not prove it
// holds it (a wrong token, an old relay, or someone in the middle).
var ErrAuth = errors.New("the foreign server did not accept the connect code: run the newest command from the panel on it again")

// DialContext is a net.Dialer-style function for http.Transport.
func (d *Dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if !strings.HasPrefix(network, "tcp") {
		return nil, fmt.Errorf("relay: %s is not supported", network)
	}
	to := d.Timeout
	if to <= 0 {
		to = 20 * time.Second
	}
	nd := &net.Dialer{Timeout: to, KeepAlive: 30 * time.Second}
	raw, err := nd.DialContext(ctx, "tcp", d.Addr)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the foreign server %s: %w", d.Addr, err)
	}
	host, _, _ := net.SplitHostPort(d.Addr)
	cfg := &tls.Config{
		// The relay's certificate is self-signed; it is checked by the
		// token proof below instead of by a CA.
		InsecureSkipVerify: true, //nolint:gosec
		MinVersion:         tls.VersionTLS12,
		NextProtos:         []string{"http/1.1"},
	}
	if net.ParseIP(host) == nil {
		cfg.ServerName = host
	}
	tc := tls.Client(raw, cfg)
	deadline := time.Now().Add(to)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = tc.SetDeadline(deadline)
	if err := tc.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, fmt.Errorf("TLS to the foreign server failed: %w", err)
	}
	certs := tc.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		tc.Close()
		return nil, ErrAuth
	}
	fp := certFP(certs[0].Raw)
	nb := make([]byte, 16)
	if _, err := rand.Read(nb); err != nil {
		tc.Close()
		return nil, err
	}
	nonce := hex.EncodeToString(nb)
	req := "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\nX-Relay-Nonce: " + nonce +
		"\r\nX-Relay-Auth: " + proof(d.Token, "c", nonce, fp) + "\r\n\r\n"
	if _, err := io.WriteString(tc, req); err != nil {
		tc.Close()
		return nil, err
	}
	br := bufio.NewReader(tc)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		tc.Close()
		return nil, fmt.Errorf("foreign server answer: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		tc.Close()
		return nil, ErrAuth
	}
	got := resp.Header.Get("X-Relay-Proof")
	if subtle.ConstantTimeCompare([]byte(got), []byte(proof(d.Token, "r", nonce, fp))) != 1 {
		tc.Close()
		return nil, ErrAuth
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(resp.Header.Get("X-Relay-Error"))
		tc.Close()
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("foreign server could not open %s: %s", addr, msg)
	}
	_ = tc.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufConn{Conn: tc, r: br}, nil
	}
	return tc, nil
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// ---------- server (the foreign side) ----------

// Server is the relay that runs on the foreign server.
type Server struct {
	Addr    string // listen address, like :443
	Token   string
	CertDir string // where relay.crt and relay.key live (made on first start)
	Logger  *slog.Logger
	// AllowPrivate lets the relay open private and loopback addresses.
	// Only tests set it.
	AllowPrivate bool

	mu  sync.Mutex
	fp  string
	lis net.Listener
}

// Serve listens until ctx ends.
func (s *Server) Serve(ctx context.Context) error {
	if !ValidToken(s.Token) {
		return errors.New("relay token is missing or malformed")
	}
	if s.Logger == nil {
		s.Logger = slog.Default()
	}
	cert, err := loadOrMakeCert(s.CertDir)
	if err != nil {
		return err
	}
	s.fp = certFP(cert.Certificate[0])
	lis, err := net.Listen("tcp", s.Addr)
	if err != nil {
		return err
	}
	tl := tls.NewListener(lis, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
	s.mu.Lock()
	s.lis = tl
	s.mu.Unlock()
	hs := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       90 * time.Second,
		TLSNextProto:      map[string]func(*http.Server, *tls.Conn, http.Handler){}, // HTTP/1.1 only, so CONNECT can be hijacked
		ErrorLog:          slog.NewLogLogger(s.Logger.Handler(), slog.LevelDebug),
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	s.Logger.Info("relay listening", "addr", lis.Addr().String(), "cert_sha256", s.fp)
	err = hs.Serve(tl)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// ListenAddr is the address the relay listens on once Serve has started.
func (s *Server) ListenAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lis == nil {
		return ""
	}
	return s.lis.Addr().String()
}

func notFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, "<html><head><title>404 Not Found</title></head><body><center><h1>404 Not Found</h1></center><hr><center>nginx</center></body></html>\n")
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Server", "nginx")
	if r.Method != http.MethodConnect {
		notFound(w)
		return
	}
	nonce := r.Header.Get("X-Relay-Nonce")
	auth := r.Header.Get("X-Relay-Auth")
	if len(nonce) != 32 || subtle.ConstantTimeCompare([]byte(auth), []byte(proof(s.Token, "c", nonce, s.fp))) != 1 {
		s.Logger.Warn("relay: refused a connection without the right code", "from", r.RemoteAddr)
		notFound(w)
		return
	}
	w.Header().Set("X-Relay-Proof", proof(s.Token, "r", nonce, s.fp))
	target := r.Host
	if target == "" {
		target = r.RequestURI
	}
	upstream, err := s.dialTarget(r.Context(), target)
	if err != nil {
		s.Logger.Info("relay: could not open target", "target", target, "error", err)
		w.Header().Set("X-Relay-Error", strings.ReplaceAll(err.Error(), "\n", " "))
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\nX-Relay-Proof: "+proof(s.Token, "r", nonce, s.fp)+"\r\n\r\n"); err != nil {
		conn.Close()
		upstream.Close()
		return
	}
	pipe(conn, brw.Reader, upstream)
}

// dialTarget opens the TCP stream to the AI provider. Addresses inside the
// relay's own network are refused, so the relay can only reach the internet.
func (s *Server) dialTarget(ctx context.Context, target string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil || host == "" {
		return nil, fmt.Errorf("bad target %q", target)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, fmt.Errorf("bad port %q", port)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	var lastErr error = fmt.Errorf("no address for %s", host)
	d := &net.Dialer{KeepAlive: 30 * time.Second}
	for _, ip := range ips {
		if !s.AllowPrivate && !publicIP(ip.IP) {
			lastErr = fmt.Errorf("%s is a private address", host)
			continue
		}
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func publicIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		// 100.64.0.0/10 (carrier NAT) and 169.254/16 are not the internet either.
		if v4[0] == 100 && v4[1]&0xc0 == 64 || v4[0] == 0 {
			return false
		}
	}
	return true
}

func pipe(client net.Conn, clientBuf *bufio.Reader, upstream net.Conn) {
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(upstream, clientBuf)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		done <- struct{}{}
	}()
	<-done
	// Give the other direction a moment to finish, then close both.
	select {
	case <-done:
	case <-time.After(30 * time.Second):
	}
	client.Close()
	upstream.Close()
}

// loadOrMakeCert keeps one self-signed certificate for the relay, so its
// fingerprint stays the same across restarts.
func loadOrMakeCert(dir string) (tls.Certificate, error) {
	if dir == "" {
		dir = "."
	}
	crt, key := filepath.Join(dir, "relay.crt"), filepath.Join(dir, "relay.key")
	if c, err := tls.LoadX509KeyPair(crt, key); err == nil {
		return c, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tls.Certificate{}, err
	}
	pk, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(20, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &pk.PublicKey, pk)
	if err != nil {
		return tls.Certificate{}, err
	}
	kb, err := x509.MarshalECPrivateKey(pk)
	if err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, err
	}
	return tls.LoadX509KeyPair(crt, key)
}
