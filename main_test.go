package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func testServer(t *testing.T, vars map[string]string) *mcp.Server {
	t.Helper()
	cfg, err := configFrom(env(vars))
	if err != nil {
		t.Fatal(err)
	}
	return newServer(cfg, slog.New(slog.DiscardHandler))
}

// connect attaches an in-memory client to s; both sessions close at the end of the test.
func connect(t *testing.T, s *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		_ = ss.Wait()
	})
	return cs
}

// TestToolsGolden pins the tool as the model sees it: name, description, hints and both schemas.
// testdata/tools.golden.json is the tool the cheshire hub served in process before it moved here;
// a model prompt that names it keeps working only while this matches.
func TestToolsGolden(t *testing.T) {
	res, err := connect(t, testServer(t, nil)).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	gotRaw, err := json.Marshal(res.Tools)
	if err != nil {
		t.Fatal(err)
	}
	wantRaw, err := os.ReadFile("testdata/tools.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(gotRaw, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wantRaw, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		pretty, _ := json.MarshalIndent(got, "", "  ")
		t.Fatalf("tools differ from testdata/tools.golden.json:\n%s", pretty)
	}
}

// Over HTTP with a token: 401 without it, the tools with it.
func TestHTTPWithToken(t *testing.T) {
	h := httptest.NewServer(handler(testServer(t, nil), "s3cret"))
	defer h.Close()

	resp, err := http.Post(h.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without token: %d", resp.StatusCode)
	}
	resp, err = http.Get(h.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "ok\n" {
		t.Fatalf("healthz needs no token: %d %q", resp.StatusCode, body)
	}

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: h.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{"s3cret"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil || len(res.Tools) != 1 || res.Tools[0].Name != "transport" {
		t.Fatalf("tools %+v %v", res, err)
	}
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestConfig(t *testing.T) {
	c, err := configFrom(env(map[string]string{"BVG_STOPS": " 900100003, ,900120005", "HOME_LAT": "52.3", "HOME_LON": "13.3"}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Stops, []string{"900100003", "900120005"}) || !c.HasCoords || c.Lat != 52.3 ||
		c.Location.String() != "Europe/Berlin" || c.APIURL != "https://v6.bvg.transport.rest" {
		t.Fatalf("%+v", c)
	}
	for _, bad := range []map[string]string{
		{"HOME_LAT": "north"},
		{"HOME_LAT": "52.3"},
		{"HASS_URL": "http://ha.example.lan:8123"},
		{"HOME_TIMEZONE": "Mars/Olympus"},
		{"IPV4_ONLY": "maybe"},
	} {
		if _, err := configFrom(env(bad)); err == nil {
			t.Errorf("%v: no error", bad)
		}
	}
	if code := run([]string{"-nope"}, env(nil), io.Discard); code != 2 {
		t.Fatalf("bad flag: %d", code)
	}
	if code := run(nil, env(map[string]string{"HOME_LAT": "x"}), io.Discard); code != 2 {
		t.Fatalf("bad config: %d", code)
	}
}

// Home Assistant first, then HOME_LAT/HOME_LON, and nothing without either.
func TestHomeLocator(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/states/zone.home" || r.Header.Get("Authorization") != "Bearer t" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"attributes":{"latitude":52.1,"longitude":13.2}}`)
	}))
	defer srv.Close()
	ctx := context.Background()
	l := &homeLocator{hass: &hass{url: srv.URL, token: "t", http: srv.Client()}, coords: true, lat: 52.3, lon: 13.3}
	if lat, lon, ok := l.locate(ctx); !ok || lat != 52.1 || lon != 13.2 {
		t.Fatalf("HA first: %v %v %v", lat, lon, ok)
	}
	down := &homeLocator{hass: &hass{url: srv.URL, token: "wrong", http: srv.Client()}, coords: true, lat: 52.3, lon: 13.3,
		log: slog.New(slog.DiscardHandler)}
	if lat, _, ok := down.locate(ctx); !ok || lat != 52.3 {
		t.Fatalf("then HOME_LAT: %v %v", lat, ok)
	}
	if _, _, ok := (&homeLocator{}).locate(ctx); ok {
		t.Fatal("nothing known")
	}
}
