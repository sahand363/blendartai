// Package sshproxy sends the AI calls through another server over SSH.
//
// Nothing has to be installed on that server: any Linux box you can log in
// to with SSH works, the same way `ssh -D` would. Blendartai keeps one SSH
// connection open, opens a channel per request through it, and reconnects
// when it drops.
//
// The proxy URL looks like ssh://user@host:22. The password or private key
// is kept separately in the settings. The server's host key is remembered on
// the first connection (trust on first use) and checked on every later one.
package sshproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Config is one SSH hop.
type Config struct {
	Addr     string // host:port
	User     string
	Password string
	Key      string // PEM private key (OpenSSH or PKCS#8), optional
	// HostKey is the SHA256 fingerprint ("SHA256:…") the server must show.
	// Empty means trust the first key seen and report it via OnHostKey.
	HostKey   string
	OnHostKey func(fingerprint string)
}

// IsSSH reports whether a proxy URL asks for an SSH hop.
func IsSSH(proxyURL string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(proxyURL)), "ssh://")
}

// Parse reads ssh://user[:password]@host[:port]. A password in the URL is
// accepted, but the panel keeps it in its own field.
func Parse(proxyURL string) (Config, error) {
	u, err := url.Parse(strings.TrimSpace(proxyURL))
	if err != nil || u.Scheme != "ssh" || u.Hostname() == "" {
		return Config{}, errors.New("SSH proxy must look like ssh://user@host:22")
	}
	c := Config{User: u.User.Username()}
	if c.User == "" {
		c.User = "root"
	}
	if pw, ok := u.User.Password(); ok {
		c.Password = pw
	}
	port := u.Port()
	if port == "" {
		port = "22"
	}
	c.Addr = net.JoinHostPort(u.Hostname(), port)
	return c, nil
}

func (c Config) poolKey() string {
	h := sha256.Sum256([]byte(c.Addr + "\x00" + c.User + "\x00" + c.Password + "\x00" + c.Key + "\x00" + c.HostKey))
	return hex.EncodeToString(h[:])
}

func (c Config) clientConfig() (*ssh.ClientConfig, error) {
	var auths []ssh.AuthMethod
	if k := strings.TrimSpace(c.Key); k != "" {
		var signer ssh.Signer
		var err error
		if c.Password != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(k), []byte(c.Password))
			if err != nil {
				signer, err = ssh.ParsePrivateKey([]byte(k))
			}
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(k))
		}
		if err != nil {
			return nil, fmt.Errorf("SSH private key: %w", err)
		}
		auths = append(auths, ssh.PublicKeys(signer))
	}
	if c.Password != "" {
		pw := c.Password
		auths = append(auths, ssh.Password(pw), ssh.KeyboardInteractive(func(_, _ string, qs []string, _ []bool) ([]string, error) {
			out := make([]string, len(qs))
			for i := range out {
				out[i] = pw
			}
			return out, nil
		}))
	}
	if len(auths) == 0 {
		return nil, errors.New("SSH proxy needs a password or a private key")
	}
	want := strings.TrimSpace(c.HostKey)
	onNew := c.OnHostKey
	return &ssh.ClientConfig{
		User: c.User,
		Auth: auths,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			got := ssh.FingerprintSHA256(key)
			if want == "" {
				if onNew != nil {
					onNew(got)
				}
				return nil
			}
			if got != want {
				return fmt.Errorf("SSH host key changed: expected %s, server shows %s (clear the saved key in Settings if you rebuilt that server)", want, got)
			}
			return nil
		},
		Timeout: 20 * time.Second,
	}, nil
}

type conn struct {
	mu     sync.Mutex
	client *ssh.Client
}

var (
	poolMu sync.Mutex
	pool   = map[string]*conn{}
)

func get(c Config) *conn {
	poolMu.Lock()
	defer poolMu.Unlock()
	k := c.poolKey()
	if p, ok := pool[k]; ok {
		return p
	}
	p := &conn{}
	pool[k] = p
	return p
}

// client returns the live SSH client, connecting when needed.
func (p *conn) get(ctx context.Context, c Config) (*ssh.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client != nil {
		return p.client, nil
	}
	cc, err := c.clientConfig()
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}
	raw, err := d.DialContext(ctx, "tcp", c.Addr)
	if err != nil {
		return nil, fmt.Errorf("SSH proxy %s: %w", c.Addr, err)
	}
	sc, chans, reqs, err := ssh.NewClientConn(raw, c.Addr, cc)
	if err != nil {
		raw.Close()
		return nil, fmt.Errorf("SSH proxy %s: %w", c.Addr, err)
	}
	cl := ssh.NewClient(sc, chans, reqs)
	p.client = cl
	go p.keepAlive(cl)
	return cl, nil
}

func (p *conn) keepAlive(cl *ssh.Client) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	done := make(chan struct{})
	go func() { _ = cl.Wait(); close(done) }()
	for {
		select {
		case <-done:
			p.drop(cl)
			return
		case <-t.C:
			if _, _, err := cl.SendRequest("keepalive@openssh.com", true, nil); err != nil {
				p.drop(cl)
				return
			}
		}
	}
}

func (p *conn) drop(cl *ssh.Client) {
	p.mu.Lock()
	if p.client == cl {
		p.client = nil
	}
	p.mu.Unlock()
	_ = cl.Close()
}

// DialContext returns a dial function for an http.Transport that opens
// every connection through the SSH server.
func DialContext(c Config) func(ctx context.Context, network, addr string) (net.Conn, error) {
	p := get(c)
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		var lastErr error
		for attempt := 0; attempt < 2; attempt++ {
			cl, err := p.get(ctx, c)
			if err != nil {
				return nil, err
			}
			nc, err := cl.DialContext(ctx, network, addr)
			if err == nil {
				return nc, nil
			}
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// The connection may have died quietly; reconnect once.
			p.drop(cl)
		}
		return nil, fmt.Errorf("through SSH proxy: %w", lastErr)
	}
}

// Close drops every open SSH connection (used when settings change).
func Close() {
	poolMu.Lock()
	old := pool
	pool = map[string]*conn{}
	poolMu.Unlock()
	for _, p := range old {
		p.mu.Lock()
		if p.client != nil {
			_ = p.client.Close()
			p.client = nil
		}
		p.mu.Unlock()
	}
}
