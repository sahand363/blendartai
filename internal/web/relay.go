package web

import (
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/sahand363/blendartai/internal/config"
	"github.com/sahand363/blendartai/internal/relay"
	"github.com/sahand363/blendartai/internal/sshproxy"
)

// RelayScriptURL is where the foreign server gets the relay installer.
const RelayScriptURL = "https://raw.githubusercontent.com/sahand363/blendartai/main/scripts/relay.sh"

var (
	releaseVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$`)
	hostName       = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$`)
)

// relayView is what the panel shows for the foreign-server route.
func (s *Server) relayView(set config.Settings) map[string]any {
	out := map[string]any{"active": false}
	if !relay.IsRelay(set.ProxyURL) || !relay.ValidToken(set.RelayToken) {
		return out
	}
	addr, err := relay.Parse(set.ProxyURL)
	if err != nil {
		return out
	}
	host, port, _ := net.SplitHostPort(addr)
	cmd := "curl -fsSL " + RelayScriptURL + " | bash -s -- install --token " + set.RelayToken + " --port " + port
	if v := s.opt.Version; releaseVersion.MatchString(v) {
		cmd += " --version v" + v // the relay runs the same release as this panel
	}
	out["active"] = true
	out["host"] = host
	out["port"], _ = strconv.Atoi(port)
	out["command"] = cmd
	out["uninstall"] = "curl -fsSL " + RelayScriptURL + " | bash -s -- uninstall"
	return out
}

func (s *Server) handleGetRelay(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.relayView(s.settings.Get()))
}

// handleSetRelay points AI calls at a relay on host:port and returns the
// command to run there. The connect code is kept when only the port
// changes or the same server is asked again, unless new_code is set.
func (s *Server) handleSetRelay(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Host    string `json:"host"`
		Port    int    `json:"port"`
		NewCode bool   `json:"new_code"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	host := strings.TrimSpace(req.Host)
	host = strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")
	host = strings.Trim(strings.TrimSuffix(host, "/"), "[]")
	if ip := net.ParseIP(host); ip == nil && !hostName.MatchString(host) {
		writeErr(w, http.StatusBadRequest, "enter the foreign server's IP address (like 203.0.113.7) or its domain")
		return
	}
	if req.Port == 0 {
		req.Port = relay.DefaultPort
	}
	if req.Port < 1 || req.Port > 65535 {
		writeErr(w, http.StatusBadRequest, "port must be 1 to 65535")
		return
	}
	url := relay.Scheme + net.JoinHostPort(host, strconv.Itoa(req.Port))
	next, err := s.settings.Update(func(c *config.Settings) error {
		if req.NewCode || !relay.ValidToken(c.RelayToken) {
			t, err := relay.NewToken()
			if err != nil {
				return err
			}
			c.RelayToken = t
		}
		c.ProxyURL = url
		c.SSHHostKey = ""
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sshproxy.Close()
	writeJSON(w, http.StatusOK, s.relayView(next))
}

// handleDeleteRelay stops using the relay; AI calls go out directly again.
func (s *Server) handleDeleteRelay(w http.ResponseWriter, r *http.Request) {
	next, err := s.settings.Update(func(c *config.Settings) error {
		if relay.IsRelay(c.ProxyURL) {
			c.ProxyURL = ""
		}
		c.RelayToken = ""
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.relayView(next))
}
