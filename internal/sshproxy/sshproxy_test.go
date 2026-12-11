package sshproxy

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// startSSH runs a tiny SSH server that only forwards TCP (like sshd with
// AllowTcpForwarding yes).
func startSSH(t *testing.T) (addr, fingerprint string) {
	t.Helper()
	_, pk, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(pk)
	cfg := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
		if c.User() == "u" && string(pw) == "pw" {
			return nil, nil
		}
		return nil, io.EOF
	}}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					if ch.ChannelType() != "direct-tcpip" {
						ch.Reject(ssh.UnknownChannelType, "no")
						continue
					}
					d := ch.ExtraData()
					hl := binary.BigEndian.Uint32(d[:4])
					host := string(d[4 : 4+hl])
					port := binary.BigEndian.Uint32(d[4+hl : 8+hl])
					up, err := net.Dial("tcp", net.JoinHostPort(host, itoa(port)))
					if err != nil {
						ch.Reject(ssh.ConnectionFailed, err.Error())
						continue
					}
					c, r, _ := ch.Accept()
					go ssh.DiscardRequests(r)
					go func() { io.Copy(c, up); c.Close() }()
					go func() { io.Copy(up, c); up.Close() }()
				}
			}()
		}
	}()
	return ln.Addr().String(), ssh.FingerprintSHA256(signer.PublicKey())
}

func itoa(n uint32) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestTunnel(t *testing.T) {
	addr, fp := startSSH(t)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hello") }))
	defer web.Close()

	c, err := Parse("ssh://u@" + addr)
	if err != nil {
		t.Fatal(err)
	}
	c.Password = "pw"
	var seen string
	c.OnHostKey = func(f string) { seen = f }
	hc := &http.Client{Transport: &http.Transport{DialContext: DialContext(c)}}
	resp, err := hc.Get(web.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "hello" || seen != fp {
		t.Fatalf("body %q, host key %q want %q", b, seen, fp)
	}

	// A different remembered key must be refused.
	Close()
	c.HostKey = "SHA256:nottheone"
	_, err = DialContext(c)(context.Background(), "tcp", strings.TrimPrefix(web.URL, "http://"))
	if err == nil || !strings.Contains(err.Error(), "host key changed") {
		t.Fatalf("want host key error, got %v", err)
	}

	// Wrong password.
	Close()
	c.HostKey, c.Password = fp, "bad"
	if _, err := DialContext(c)(context.Background(), "tcp", strings.TrimPrefix(web.URL, "http://")); err == nil {
		t.Fatal("wrong password accepted")
	}
}

func TestParse(t *testing.T) {
	c, err := Parse("ssh://me:secret@example.com")
	if err != nil || c.Addr != "example.com:22" || c.User != "me" || c.Password != "secret" {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := Parse("socks5://x"); err == nil {
		t.Fatal("non-ssh accepted")
	}
}
