package desktop

import (
	"context"
	stderrors "errors"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"

	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
)

func TestDesktopPortConflict(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real service opens databases")
	}
	for _, tc := range []struct {
		name              string
		desktop, explicit bool
	}{{"app default", true, false}, {"app explicit", true, true}, {"server default", false, false}, {"server explicit", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			home, err := os.MkdirTemp("", "m400-bind-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(home)
			cfg := conf.Config{Home: home}
			v := viper.New()
			cfg.SetDefaults(v)
			if err := v.Unmarshal(&cfg); err != nil {
				t.Fatal(err)
			}
			_, portStr, err := net.SplitHostPort(listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			portNum, err := strconv.Atoi(portStr)
			if err != nil {
				t.Fatal(err)
			}
			cfg.HTTP.Addr = net.JoinHostPort("127.0.0.1", portStr)
			cfg.HTTPAddrExplicit = tc.explicit
			cfg.Log.Level = "disabled"
			cfg.PublicURL = "https://console.example.invalid"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ready := make(chan *morning.Service, 1)
			done := make(chan error, 1)
			run := morning.RunReady
			if tc.desktop {
				run = morning.RunDesktop
			}
			go func() { done <- run(ctx, cfg, func(s *morning.Service) { ready <- s }) }()
			select {
			case err := <-done:
				if tc.desktop && !tc.explicit {
					t.Fatalf("app stopped on occupied port: %v", err)
				}
				if err == nil || !strings.Contains(err.Error(), "bind") {
					t.Fatalf("startup did not report bind failure: %v", err)
				}
			case service := <-ready:
				defer func() {
					cancel()
					if err := <-done; err != nil {
						t.Error(err)
					}
				}()
				if !tc.desktop || tc.explicit {
					t.Fatal("strict startup reported ready without its listener")
				}
				client := socketClient(home)
				defer client.CloseIdleConnections()
				var channels struct {
					Items []any `json:"items"`
				}
				if err := socketJSON(ctx, client, "GET", "/api/v1/channels", nil, &channels); err != nil {
					t.Fatal(err)
				}
				if len(channels.Items) != 0 {
					t.Fatalf("socket API unavailable: %+v", channels)
				}

				var sharing struct {
					Enabled       bool   `json:"enabled"`
					HTTPEnabled   bool   `json:"httpEnabled"`
					CanToggleHTTP bool   `json:"canToggleHTTP"`
					Port          int    `json:"port"`
					ReadOnly      bool   `json:"readOnly"`
					Reason        string `json:"reason"`
					PublicURL     string `json:"publicURL"`
				}
				if err := socketJSON(ctx, client, "GET", "/api/v1/lan-sharing", nil, &sharing); err != nil {
					t.Fatal(err)
				}
				if sharing.HTTPEnabled || !sharing.CanToggleHTTP || sharing.Enabled || sharing.Port != portNum || sharing.ReadOnly {
					t.Fatalf("desktop default gateway state: %+v", sharing)
				}
				if _, err := service.BrowserAddress(ctx); err == nil || !strings.Contains(err.Error(), "HTTP gateway is turned off") {
					t.Fatalf("browser status when HTTP off: %v", err)
				}

				if err := socketJSON(ctx, client, "PUT", "/api/v1/lan-sharing", map[string]any{"httpEnabled": true}, nil); err == nil {
					t.Fatal("enabling HTTP claimed success with occupied port")
				}
				if err := socketJSON(ctx, client, "GET", "/api/v1/lan-sharing", nil, &sharing); err != nil {
					t.Fatal(err)
				}
				if sharing.HTTPEnabled {
					t.Fatalf("failed enable persisted httpEnabled=true: %+v", sharing)
				}

				if err := listener.Close(); err != nil {
					t.Fatal(err)
				}
				if err := socketJSON(ctx, client, "PUT", "/api/v1/lan-sharing", map[string]any{"httpEnabled": true}, &sharing); err != nil {
					t.Fatal(err)
				}
				if !sharing.HTTPEnabled || sharing.Port != portNum {
					t.Fatalf("gateway after enabling HTTP: %+v", sharing)
				}
				if address, err := service.BrowserAddress(ctx); err != nil || address != "http://127.0.0.1:"+portStr+"/" {
					t.Fatalf("browser address did not recover after enabling HTTP: %q %v", address, err)
				}

				for _, enabled := range []bool{true, false} {
					if err := socketJSON(ctx, client, "PUT", "/api/v1/lan-sharing", map[string]bool{"enabled": enabled}, &sharing); err != nil {
						t.Fatal(err)
					}
					if sharing.Enabled != enabled || !sharing.HTTPEnabled || sharing.ReadOnly || sharing.PublicURL == "" {
						t.Fatalf("sharing update lost: %+v", sharing)
					}
				}

				if err := socketJSON(ctx, client, "PUT", "/api/v1/lan-sharing", map[string]any{"httpEnabled": false}, &sharing); err != nil {
					t.Fatal(err)
				}
				if sharing.HTTPEnabled {
					t.Fatalf("gateway stayed enabled after turning off: %+v", sharing)
				}
				if _, err := service.BrowserAddress(ctx); err == nil || !strings.Contains(err.Error(), "HTTP gateway is turned off") {
					t.Fatalf("browser address after turning HTTP off: %v", err)
				}
				tcpClient := &http.Client{Timeout: time.Second}
				if resp, err := tcpClient.Get("http://127.0.0.1:" + portStr + "/health"); err == nil {
					resp.Body.Close()
					t.Fatal("TCP listener still served requests after turning HTTP off")
				}
				if err := socketJSON(ctx, client, "GET", "/api/v1/channels", nil, &channels); err != nil {
					t.Fatalf("Unix socket stopped working after turning HTTP off: %v", err)
				}
			case <-time.After(5 * time.Second):
				cancel()
				t.Fatal("startup did not finish")
			}
		})
	}
}

func TestServerModeGatewayLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real service opens databases")
	}
	probe1, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port1Str, _ := net.SplitHostPort(probe1.Addr().String())
	port1, _ := strconv.Atoi(port1Str)
	probe1.Close()

	probe2, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port2Str, _ := net.SplitHostPort(probe2.Addr().String())
	port2, _ := strconv.Atoi(port2Str)
	probe2.Close()

	home, err := os.MkdirTemp("", "m400-srv-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	cfg := conf.Config{Home: home}
	v := viper.New()
	cfg.SetDefaults(v)
	if err := v.Unmarshal(&cfg); err != nil {
		t.Fatal(err)
	}
	cfg.HTTP.Addr = net.JoinHostPort("127.0.0.1", port1Str)
	cfg.HTTPAddrExplicit = false
	cfg.Log.Level = "disabled"
	cfg.PublicURL = "https://console.example.invalid"

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan *morning.Service, 1)
	done := make(chan error, 1)
	go func() { done <- morning.RunReady(ctx, cfg, func(s *morning.Service) { ready <- s }) }()

	var service *morning.Service
	select {
	case err := <-done:
		t.Fatalf("server exited early: %v", err)
	case service = <-ready:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("server startup timed out")
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	client := socketClient(home)
	defer client.CloseIdleConnections()

	var sharing struct {
		Enabled       bool `json:"enabled"`
		HTTPEnabled   bool `json:"httpEnabled"`
		CanToggleHTTP bool `json:"canToggleHTTP"`
		Port          int  `json:"port"`
	}
	if err := socketJSON(ctx, client, "GET", "/api/v1/lan-sharing", nil, &sharing); err != nil {
		t.Fatal(err)
	}
	if !sharing.HTTPEnabled || sharing.CanToggleHTTP || sharing.Enabled || sharing.Port != port1 {
		t.Fatalf("unexpected initial server state: %+v (want port %d)", sharing, port1)
	}
	err = socketJSON(ctx, client, "PUT", "/api/v1/lan-sharing", map[string]any{"httpEnabled": false}, nil)
	if e, ok := stderrors.AsType[*socketError](err); !ok || e.status != http.StatusConflict {
		t.Fatalf("server mode disabling HTTP = %v, want 409 Conflict", err)
	}
	if err := socketJSON(ctx, client, "PUT", "/api/v1/lan-sharing", map[string]any{"port": port2, "enabled": true}, &sharing); err != nil {
		t.Fatalf("server live port+LAN rebind: %v", err)
	}
	if !sharing.HTTPEnabled || sharing.CanToggleHTTP || !sharing.Enabled || sharing.Port != port2 {
		t.Fatalf("unexpected server state after rebind: %+v", sharing)
	}
	if addr, err := service.BrowserAddress(ctx); err != nil || addr != "http://127.0.0.1:"+port2Str+"/" {
		t.Fatalf("BrowserAddress after port rebind = %q %v", addr, err)
	}
	tcpClient := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second}
	resp, err := tcpClient.Get("http://127.0.0.1:" + port2Str + "/health")
	if err != nil {
		t.Fatalf("new port %d health failed: %v", port2, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("new port %d status = %d", port2, resp.StatusCode)
	}
	if err := socketJSON(ctx, client, "PUT", "/api/v1/lan-sharing", map[string]any{"enabled": false}, &sharing); err != nil {
		t.Fatalf("server back to local: %v", err)
	}
	if sharing.Enabled || sharing.Port != port2 {
		t.Fatalf("unexpected server state back to local: %+v", sharing)
	}
}
