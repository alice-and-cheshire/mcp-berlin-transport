// Package transport is Berlin public transport for a voice assistant: the next departures near
// home ("when is the next S-Bahn?") and journeys ("how do I get to Alexanderplatz?").
//
// The source is the open BVG/VBB REST API (v6.bvg.transport.rest, a wrapper around the BVG
// HAFAS): free, no key, with real-time data, delays and cancellations. Stops near home are found
// from the home coordinates rather than hard-coded, so moving house needs no code change.
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// DefaultBaseURL is the public instance of the API.
const DefaultBaseURL = "https://v6.bvg.transport.rest"

// A voice turn does not wait: four seconds per request, and half a minute of cache so that
// "and the next one?" right after an answer does not cost another trip to HAFAS. Stops near home
// do not move, so their cache is long.
const (
	requestTimeout = 4 * time.Second
	cacheTTL       = 30 * time.Second
	nearbyTTL      = 24 * time.Hour
	// nearbyRadius is "near home": seven or eight minutes on foot.
	nearbyRadius = 600
	// maxStops is how many of the nearest stops to ask: further away the same lines show up
	// again in the other direction of the block.
	maxStops = 4
)

// Locator returns the home coordinates; ok=false means they are unknown.
type Locator func(ctx context.Context) (lat, lon float64, ok bool)

// Client is an API client with a response cache.
type Client struct {
	HTTP *http.Client
	// BaseURL is overridden by tests and by BVG_API_URL; "" means DefaultBaseURL.
	BaseURL string

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	at   time.Time
	ttl  time.Duration
	body []byte
}

// errUnavailable is what the model tells the person when the API is down.
var errUnavailable = errors.New("сервис BVG не отвечает, попробуй позже")

// apiError is an error answer of the API: HAFAS explains what is wrong.
type apiError struct {
	Message string `json:"message"`
}

// get fetches path with the query; the answer is cached for ttl.
func (c *Client) get(ctx context.Context, path string, q url.Values, ttl time.Duration, out any) error {
	base := c.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	u := strings.TrimRight(base, "/") + path + "?" + q.Encode()
	c.mu.Lock()
	if hit, ok := c.cache[u]; ok && time.Since(hit.at) < hit.ttl {
		c.mu.Unlock()
		return json.Unmarshal(hit.body, out)
	}
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w (%v)", errUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("%w (%v)", errUnavailable, err)
	}
	if resp.StatusCode != http.StatusOK {
		var e apiError
		if json.Unmarshal(body, &e) == nil && e.Message != "" && resp.StatusCode < 500 {
			return fmt.Errorf("BVG: %s", e.Message)
		}
		return fmt.Errorf("%w (HTTP %d)", errUnavailable, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%w (непонятный ответ: %v)", errUnavailable, err)
	}
	c.mu.Lock()
	if c.cache == nil {
		c.cache = map[string]cached{}
	}
	for k, v := range c.cache {
		if time.Since(v.at) > v.ttl {
			delete(c.cache, k)
		}
	}
	c.cache[u] = cached{at: time.Now(), ttl: ttl, body: body}
	c.mu.Unlock()
	return nil
}

// Stop is a stop, an address or a place.
type Stop struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Distance int    `json:"distance"`
	// Addresses and places (type location) are journey destinations.
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Address   string  `json:"address"`
	POI       bool    `json:"poi"`
	Location  *struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
	} `json:"location"`
}

// Nearby returns the stops within radius metres, nearest first.
func (c *Client) Nearby(ctx context.Context, lat, lon float64, radius int) ([]Stop, error) {
	q := url.Values{}
	q.Set("latitude", fmt.Sprintf("%.6f", lat))
	q.Set("longitude", fmt.Sprintf("%.6f", lon))
	q.Set("distance", fmt.Sprint(radius))
	q.Set("results", "8")
	q.Set("linesOfStops", "false")
	var out []Stop
	if err := c.get(ctx, "/locations/nearby", q, nearbyTTL, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Search finds places by name: stops, addresses, points of interest.
func (c *Client) Search(ctx context.Context, query string, stopsOnly bool) ([]Stop, error) {
	q := url.Values{}
	q.Set("query", query)
	q.Set("results", "3")
	q.Set("linesOfStops", "false")
	if stopsOnly {
		q.Set("addresses", "false")
		q.Set("poi", "false")
	}
	var out []Stop
	if err := c.get(ctx, "/locations", q, nearbyTTL, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Line is the line of a departure or a journey leg.
type Line struct {
	Name    string `json:"name"`
	Product string `json:"product"`
}

// Departure is a departure from a stop.
type Departure struct {
	TripID      string `json:"tripId"`
	Stop        Stop   `json:"stop"`
	When        string `json:"when"`
	PlannedWhen string `json:"plannedWhen"`
	// Delay is in seconds; nil means no real-time data.
	Delay     *int   `json:"delay"`
	Platform  string `json:"platform"`
	Direction string `json:"direction"`
	Line      Line   `json:"line"`
	Cancelled bool   `json:"cancelled"`
}

// Products says which kinds of transport to ask for; nil means all.
type Products map[string]bool

// productNames are the kinds of transport of the BVG HAFAS.
var productNames = []string{"suburban", "subway", "tram", "bus", "ferry", "express", "regional"}

// Departures returns the departures from a stop in the next minutes.
func (c *Client) Departures(ctx context.Context, stopID string, minutes int, products Products) ([]Departure, error) {
	q := url.Values{}
	q.Set("duration", fmt.Sprint(minutes))
	q.Set("results", "12")
	q.Set("remarks", "false")
	q.Set("linesOfStops", "false")
	if products != nil {
		for _, p := range productNames {
			q.Set(p, fmt.Sprint(products[p]))
		}
	}
	var out struct {
		Departures []Departure `json:"departures"`
	}
	if err := c.get(ctx, "/stops/"+url.PathEscape(stopID)+"/departures", q, cacheTTL, &out); err != nil {
		return nil, err
	}
	return out.Departures, nil
}

// Leg is one part of a journey: a ride or a walk.
type Leg struct {
	Origin           Stop   `json:"origin"`
	Destination      Stop   `json:"destination"`
	Departure        string `json:"departure"`
	PlannedDeparture string `json:"plannedDeparture"`
	DepartureDelay   *int   `json:"departureDelay"`
	Arrival          string `json:"arrival"`
	PlannedArrival   string `json:"plannedArrival"`
	Line             *Line  `json:"line"`
	Direction        string `json:"direction"`
	Walking          bool   `json:"walking"`
	Distance         int    `json:"distance"`
	Cancelled        bool   `json:"cancelled"`
}

// Journey is one journey option.
type Journey struct {
	Legs []Leg `json:"legs"`
}

// Place is a journey origin or destination: a stop by id or a point (address, place).
type Place struct {
	StopID   string
	Lat, Lon float64
	Name     string
	// PoiID is the HAFAS id of a place (type location, poi): with it the route is more precise
	// than with the point alone.
	PoiID string
}

func (p Place) set(q url.Values, key string) {
	switch {
	case p.StopID != "":
		q.Set(key, p.StopID)
	case p.PoiID != "":
		q.Set(key+".id", p.PoiID)
		q.Set(key+".name", p.Name)
		q.Set(key+".latitude", fmt.Sprintf("%.6f", p.Lat))
		q.Set(key+".longitude", fmt.Sprintf("%.6f", p.Lon))
	default:
		q.Set(key+".latitude", fmt.Sprintf("%.6f", p.Lat))
		q.Set(key+".longitude", fmt.Sprintf("%.6f", p.Lon))
		// HAFAS geocodes the address name itself: "Berlin" would move the start to the city
		// centre, a neutral name keeps the point as it is.
		name := p.Name
		if name == "" {
			name = "Start"
		}
		q.Set(key+".address", name)
	}
}

// Journeys returns journey options; a zero departure means now.
func (c *Client) Journeys(ctx context.Context, from, to Place, departure time.Time) ([]Journey, error) {
	q := url.Values{}
	from.set(q, "from")
	to.set(q, "to")
	q.Set("results", "2")
	q.Set("stopovers", "false")
	q.Set("remarks", "false")
	if !departure.IsZero() {
		q.Set("departure", departure.Format(time.RFC3339))
	}
	var out struct {
		Journeys []Journey `json:"journeys"`
	}
	if err := c.get(ctx, "/journeys", q, cacheTTL, &out); err != nil {
		return nil, err
	}
	return out.Journeys, nil
}
