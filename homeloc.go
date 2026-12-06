package main

// homeloc.go answers "where is home": "near home" means near this point. Home Assistant is asked
// first (zone.home, which its owner has set up anyway), then HOME_LAT/HOME_LON. There are no
// default coordinates: without real ones "the nearest stops" would be anywhere but near home.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// homeLocTimeout: Home Assistant is on the local network; if it takes longer it is down, and
// the turn does not wait.
const homeLocTimeout = 2 * time.Second

// homeLocator remembers the home coordinates once Home Assistant has told them: home does not
// move between turns.
type homeLocator struct {
	hass *hass
	// coords says lat/lon are set (HOME_LAT/HOME_LON).
	coords   bool
	lat, lon float64
	log      *slog.Logger

	mu               sync.Mutex
	known            bool
	haLat, haLon     float64
	warnedAboutHAErr bool
}

// locate is a transport.Locator.
func (l *homeLocator) locate(ctx context.Context) (float64, float64, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.known {
		return l.haLat, l.haLon, true
	}
	if l.hass != nil {
		hctx, cancel := context.WithTimeout(ctx, homeLocTimeout)
		lat, lon, ok, err := l.hass.homeLocation(hctx)
		cancel()
		if err == nil && ok {
			l.known, l.haLat, l.haLon = true, lat, lon
			return lat, lon, true
		}
		if err != nil && l.log != nil && !l.warnedAboutHAErr {
			l.warnedAboutHAErr = true
			l.log.Warn("home assistant: no zone.home, falling back to HOME_LAT/HOME_LON", "err", err)
		}
	}
	// The configured coordinates are not remembered: Home Assistant may come back, and then its
	// zone wins.
	if l.coords {
		return l.lat, l.lon, true
	}
	return 0, 0, false
}

// hass is the little of the Home Assistant REST API this server needs.
type hass struct {
	url, token string
	http       *http.Client
}

// homeLocation reads the coordinates of zone.home; ok=false when the zone has none.
func (h *hass) homeLocation(ctx context.Context) (lat, lon float64, ok bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url+"/api/states/zone.home", nil)
	if err != nil {
		return 0, 0, false, err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Accept", "application/json")
	hc := h.http
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, 0, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return 0, 0, false, fmt.Errorf("home assistant: HTTP %d", resp.StatusCode)
	}
	var s struct {
		Attributes map[string]any `json:"attributes"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&s); err != nil {
		return 0, 0, false, fmt.Errorf("home assistant: %w", err)
	}
	lat, okLat := s.Attributes["latitude"].(float64)
	lon, okLon := s.Attributes["longitude"].(float64)
	if !okLat || !okLon || (lat == 0 && lon == 0) {
		return 0, 0, false, nil
	}
	return lat, lon, true, nil
}
