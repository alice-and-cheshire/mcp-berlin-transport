package main

// server.go builds the MCP server from the configuration: one tool, transport.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/alice-and-cheshire/mcp-berlin-transport/internal/transport"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// config is what the server reads from the environment (README.md lists the variables).
type config struct {
	// Stops are preferred BVG stop ids (BVG_STOPS): asked instead of the stops near home.
	Stops []string
	// Lat, Lon are the home coordinates (HOME_LAT, HOME_LON); HasCoords says they are set.
	Lat, Lon  float64
	HasCoords bool
	// HassURL, HassToken: Home Assistant, asked for zone.home before the coordinates above.
	HassURL, HassToken string
	// Location is the home time zone (HOME_TIMEZONE).
	Location *time.Location
	// APIURL is the BVG REST API (BVG_API_URL).
	APIURL string
	// HTTP is the client for BVG and Home Assistant.
	HTTP *http.Client
}

func configFrom(getenv func(string) string) (config, error) {
	c := config{APIURL: or(getenv("BVG_API_URL"), transport.DefaultBaseURL)}
	for _, s := range strings.Split(getenv("BVG_STOPS"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			c.Stops = append(c.Stops, s)
		}
	}
	lat, okLat, err := envFloat(getenv, "HOME_LAT")
	if err != nil {
		return config{}, err
	}
	lon, okLon, err := envFloat(getenv, "HOME_LON")
	if err != nil {
		return config{}, err
	}
	if okLat != okLon {
		return config{}, fmt.Errorf("HOME_LAT and HOME_LON go together")
	}
	c.Lat, c.Lon, c.HasCoords = lat, lon, okLat
	c.HassURL = strings.TrimRight(strings.TrimSpace(getenv("HASS_URL")), "/")
	c.HassToken = strings.TrimSpace(getenv("HASS_TOKEN"))
	if (c.HassURL == "") != (c.HassToken == "") {
		return config{}, fmt.Errorf("HASS_URL and HASS_TOKEN go together")
	}
	tz := or(getenv("HOME_TIMEZONE"), "Europe/Berlin")
	if c.Location, err = time.LoadLocation(tz); err != nil {
		return config{}, fmt.Errorf("HOME_TIMEZONE: %w", err)
	}
	ipv4, err := envBool(getenv, "IPV4_ONLY", false)
	if err != nil {
		return config{}, err
	}
	c.HTTP = httpClient(ipv4)
	return c, nil
}

// newServer builds the MCP server with the transport tool.
func newServer(c config, log *slog.Logger) *mcp.Server {
	loc := c.Location
	if loc == nil {
		loc = time.Local
	}
	home := &homeLocator{coords: c.HasCoords, lat: c.Lat, lon: c.Lon, log: log}
	if c.HassURL != "" {
		home.hass = &hass{url: c.HassURL, token: c.HassToken, http: c.HTTP}
	}
	t := &transport.Transport{
		API:   &transport.Client{HTTP: c.HTTP, BaseURL: c.APIURL},
		Home:  home.locate,
		Stops: c.Stops,
		Now:   func() time.Time { return time.Now().In(loc) },
	}
	s := mcp.NewServer(&mcp.Implementation{Name: name, Title: "Berlin public transport", Version: version}, nil)
	addTool(s, transport.ToolName, transport.Description, true, func(ctx context.Context, a transport.Args) (transport.Result, error) {
		return t.Run(ctx, a), nil
	})
	return s
}

// addTool registers a typed tool; the SDK derives the input and output schemas from A and R.
// readOnly is a hint to clients that the tool changes nothing.
func addTool[A, R any](s *mcp.Server, name, description string, readOnly bool, run func(context.Context, A) (R, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly}},
		func(ctx context.Context, _ *mcp.CallToolRequest, args A) (*mcp.CallToolResult, R, error) {
			r, err := run(ctx, args)
			return nil, r, err
		})
}
