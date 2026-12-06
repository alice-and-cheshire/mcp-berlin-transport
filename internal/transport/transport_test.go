package transport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Recordings of the real API (2026-11-29, about 19:52, Alexanderplatz; public data):
// testdata/*.json. dep-cancelled.json is an S5 departure of the same recording marked as
// cancelled the way HAFAS returns them (cancelled, without when/delay).

type fakeAPI struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []string
	hits     atomic.Int32
}

func newFakeAPI(t *testing.T, routes map[string]string) *fakeAPI {
	t.Helper()
	f := &fakeAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.String())
		f.mu.Unlock()
		file, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"LOCATION: location/stop not found","isHafasError":true}`))
			return
		}
		if file == "503" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		raw, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(raw)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) client() *Client { return &Client{HTTP: f.srv.Client(), BaseURL: f.srv.URL} }

var berlin = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		panic(err)
	}
	return loc
}()

func at1952() time.Time { return time.Date(2026, 11, 29, 19, 52, 0, 0, berlin) }

func alex(context.Context) (float64, float64, bool) { return 52.5219, 13.4132, true }

var homeRoutes = map[string]string{
	"/locations/nearby":           "nearby.json",
	"/stops/900100005/departures": "dep-900100005.json",
	"/stops/900100024/departures": "dep-900100005.json",
	"/stops/900100003/departures": "dep-900100003.json",
	"/stops/900100707/departures": "dep-900100707.json",
}

func TestDeparturesNearHome(t *testing.T) {
	api := newFakeAPI(t, homeRoutes)
	tr := &Transport{API: api.client(), Home: alex, Now: at1952}
	res := tr.Run(context.Background(), Args{Action: "departures"})
	if !res.Ok || len(res.Departures) != maxDepartures {
		t.Fatalf("departures: %+v", res)
	}
	first := res.Departures[0]
	if first.Line != "M5" || first.Direction != "U Turmstr." || first.InMin != 1 || first.Kind != "трамвай" {
		t.Fatalf("the nearest is the M5 at 19:53: %+v", first)
	}
	// One trip from neighbouring platforms is listed once.
	seen := map[string]int{}
	for _, d := range res.Departures {
		seen[d.Line+d.Direction+d.At]++
	}
	for k, n := range seen {
		if n > 1 {
			t.Fatalf("duplicate %s: %+v", k, res.Departures)
		}
	}
	// The four nearest stops; nearby with a radius of 600 m.
	if !strings.Contains(api.requests[0], "distance=600") {
		t.Fatalf("nearby request: %s", api.requests[0])
	}
	if n := api.hits.Load(); n != 5 {
		t.Fatalf("1 nearby + 4 stops, got %d requests", n)
	}
	// A repeat within 30 s comes from the cache.
	tr.Run(context.Background(), Args{Action: "departures"})
	if n := api.hits.Load(); n != 5 {
		t.Fatalf("cached: %d requests", n)
	}
}

func TestDeparturesByModeAndLine(t *testing.T) {
	api := newFakeAPI(t, homeRoutes)
	tr := &Transport{API: api.client(), Home: alex, Now: at1952}
	res := tr.Run(context.Background(), Args{Action: "departures", Mode: "электричка"})
	if !res.Ok || len(res.Departures) == 0 {
		t.Fatalf("S-Bahn: %+v", res)
	}
	for _, d := range res.Departures {
		if d.Kind != "S-Bahn" {
			t.Fatalf("only S-Bahn: %+v", d)
		}
	}
	if res.Departures[0].Line != "S5" || res.Departures[0].Direction != "S Mahlsdorf Bhf" || res.Departures[0].InMin != 5 {
		t.Fatalf("S5 to Mahlsdorf in five minutes, «(Berlin)» dropped: %+v", res.Departures[0])
	}
	if !strings.Contains(strings.Join(api.requests, " "), "suburban=true") || !strings.Contains(strings.Join(api.requests, " "), "bus=false") {
		t.Fatalf("the filter goes to the API: %v", api.requests)
	}
	res = tr.Run(context.Background(), Args{Action: "departures", Line: "u 5"})
	if !res.Ok || len(res.Departures) != 2 || res.Departures[0].Line != "U5" || res.Departures[0].DelayMin != 1 {
		t.Fatalf("U5, the one to Hönow a minute late: %+v", res)
	}
	if res := tr.Run(context.Background(), Args{Action: "departures", Mode: "дирижабль"}); res.Ok {
		t.Fatal("unknown mode")
	}
}

func TestPreferredStopsAndCancelled(t *testing.T) {
	api := newFakeAPI(t, map[string]string{"/stops/900100003/departures": "dep-cancelled.json"})
	// Preferred stops: no home coordinates needed at all.
	tr := &Transport{API: api.client(), Stops: []string{"900100003"}, Now: at1952}
	res := tr.Run(context.Background(), Args{Action: "departures"})
	if !res.Ok || len(res.Departures) != 1 {
		t.Fatalf("%+v", res)
	}
	d := res.Departures[0]
	if !d.Cancelled || d.At != "19:57" || d.InMin != 5 || d.Line != "S5" {
		t.Fatalf("a cancelled departure keeps its planned time: %+v", d)
	}
}

func TestDeparturesFailures(t *testing.T) {
	api := newFakeAPI(t, map[string]string{"/locations/nearby": "nearby.json", "/stops/900100005/departures": "503"})
	tr := &Transport{API: api.client(), Stops: []string{"900100005"}, Now: at1952}
	res := tr.Run(context.Background(), Args{Action: "departures"})
	if res.Ok || !strings.Contains(res.Error, "не отвечает") {
		t.Fatalf("BVG down: %+v", res)
	}
	// Without home and preferred stops: say plainly what is missing.
	if res := (&Transport{API: api.client()}).Run(context.Background(), Args{Action: "departures"}); res.Ok || !strings.Contains(res.Error, "BVG_STOPS") {
		t.Fatalf("no home: %+v", res)
	}
	// A hung API does not hold the turn longer than the timeout.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	tr = &Transport{API: &Client{HTTP: slow.Client(), BaseURL: slow.URL}, Stops: []string{"1"}, Now: at1952}
	if res := tr.Run(ctx, Args{Action: "departures"}); res.Ok {
		t.Fatalf("hung API: %+v", res)
	}
}

func TestJourneyFromHome(t *testing.T) {
	api := newFakeAPI(t, map[string]string{"/locations": "locations-tierpark.json", "/journeys": "journeys-tierpark.json"})
	tr := &Transport{API: api.client(), Home: alex, Now: at1952}
	res := tr.Run(context.Background(), Args{Action: "journey", To: "Tierpark"})
	if !res.Ok || len(res.Journeys) != 2 || res.To != "U Tierpark" {
		t.Fatalf("journey: %+v", res)
	}
	j := res.Journeys[0]
	if j.Depart != "20:04" || j.Arrive == "" || j.Transfers != 0 || len(j.Steps) != 3 {
		t.Fatalf("first trip: %+v", j)
	}
	if !strings.HasPrefix(j.Steps[0], "пешком 247 м до S+U Alexanderplatz Bhf") ||
		!strings.Contains(j.Steps[1], "U-Bahn U5 до U Tierpark (направление Hönow), отправление 20:07") {
		t.Fatalf("steps: %q", j.Steps)
	}
	var journeyURL string
	for _, r := range api.requests {
		if strings.HasPrefix(r, "/journeys") {
			journeyURL = r
		}
	}
	if !strings.Contains(journeyURL, "from.latitude=52.521900") || !strings.Contains(journeyURL, "to=900161002") {
		t.Fatalf("from home coordinates to the stop found: %s", journeyURL)
	}
	if res := tr.Run(context.Background(), Args{Action: "journey"}); res.Ok {
		t.Fatal("journey needs to")
	}
}
