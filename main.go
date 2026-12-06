// mcp-berlin-transport is an MCP server for Berlin public transport (BVG/VBB): real-time
// departures near home and journeys, for a voice assistant.
//
//	mcp-berlin-transport                 # stdio
//	mcp-berlin-transport -http :8090     # Streamable HTTP on /mcp, GET /healthz
//
// Configuration is read from the environment; see README.md.
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	// Time zone tables are built in: distroless images have no zoneinfo.
	_ "time/tzdata"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// name is the server name in serverInfo and in logs.
const name = "mcp-berlin-transport"

// tokenEnv holds the bearer token HTTP clients must send; empty means no check.
const tokenEnv = "BERLIN_TRANSPORT_MCP_TOKEN"

// version is set at build time (-ldflags "-X main.version=…").
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stderr))
}

func run(args []string, getenv func(string) string, stderr io.Writer) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("http", "", "serve Streamable HTTP on this address (path /mcp) instead of stdio")
	level := fs.String("log-level", or(getenv("LOG_LEVEL"), "info"), "debug, info, warn, error")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// In stdio mode stdout carries the protocol: logs go to stderr only.
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(*level)); err != nil {
		lvl = slog.LevelInfo
	}
	log := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: lvl}))

	cfg, err := configFrom(getenv)
	if err != nil {
		log.Error("bad configuration", "err", err)
		return 2
	}
	srv := newServer(cfg, log)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *addr == "" {
		log.Info("serving MCP over stdio", "version", version)
		if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("stdio", "err", err)
			return 1
		}
		return 0
	}
	return serveHTTP(ctx, log, srv, *addr, strings.TrimSpace(getenv(tokenEnv)))
}

func serveHTTP(ctx context.Context, log *slog.Logger, srv *mcp.Server, addr, token string) int {
	hs := &http.Server{Addr: addr, Handler: handler(srv, token), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	log.Info("serving MCP over HTTP", "addr", addr, "path", "/mcp", "token", token != "", "version", version)
	if token == "" {
		log.Warn(tokenEnv + " is empty: anyone who reaches the port can call the tools")
	}
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("http", "err", err)
		return 1
	}
	return 0
}

// handler serves the MCP endpoint and a health check.
func handler(srv *mcp.Server, token string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", requireToken(token, mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	return mux
}

// requireToken checks the bearer token on every request; an empty token disables the check.
func requireToken(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// httpClient is the client for the upstream APIs. ipv4Only dials IPv4 only, for networks where
// DNS returns AAAA records but IPv6 traffic does not get out.
func httpClient(ipv4Only bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if ipv4Only && strings.HasPrefix(network, "tcp") && !strings.HasSuffix(network, "4") {
			network = "tcp4"
		}
		return dialer.DialContext(ctx, network, addr)
	}
	return &http.Client{Timeout: 15 * time.Second, Transport: tr}
}

func or(s, def string) string {
	if s = strings.TrimSpace(s); s == "" {
		return def
	}
	return s
}

// envBool reads a boolean variable; empty is def.
func envBool(getenv func(string) string, key string, def bool) (bool, error) {
	v := strings.TrimSpace(getenv(key))
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s: %q is not a boolean", key, v)
	}
	return b, nil
}

// envFloat reads a float variable; ok=false when it is empty.
func envFloat(getenv func(string) string, key string) (v float64, ok bool, err error) {
	s := strings.TrimSpace(getenv(key))
	if s == "" {
		return 0, false, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false, fmt.Errorf("%s: %q is not a number", key, s)
	}
	return f, true, nil
}
