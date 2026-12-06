package transport

// tool.go is the transport tool: departures near home and journeys, in a shape a model can
// easily say out loud: line, direction, in how many minutes, delay, cancellation.
//
// The tool's description, argument docs and answers are in Russian: they are the contract with
// a Russian-speaking voice assistant, and the model reads them as they are.

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ToolName is the tool's name as the model sees it.
const ToolName = "transport"

// How many departures to return: nobody listens to more by voice.
const (
	maxDepartures  = 6
	defaultMinutes = 30
	maxMinutes     = 120
)

// Transport is the tool on top of Client.
type Transport struct {
	API *Client
	// Home returns the home coordinates; without them Stops are needed.
	Home Locator
	// Stops are the preferred stops (BVG_STOPS): asked instead of the nearest ones.
	Stops []string
	// Now is the home clock; nil means the process clock.
	Now func() time.Time
}

// Args is the model's request.
type Args struct {
	Action string `json:"action" jsonschema:"departures — ближайшие отправления; journey — как доехать (нужен to)."`
	Mode   string `json:"mode,omitempty" jsonschema:"Вид транспорта: suburban (S-Bahn, «электричка»), subway (U-Bahn, «метро»), tram (трамвай), bus (автобус), regional (RE/RB, региональный поезд), ferry. Пусто — всё."`
	Line   string `json:"line,omitempty" jsonschema:"departures: только эта линия (S41, U2, M10, 245)."`
	Stop   string `json:"stop,omitempty" jsonschema:"departures: с какой остановки, если не от дома (название)."`
	To     string `json:"to,omitempty" jsonschema:"journey: куда — остановка, адрес или место (Alexanderplatz, Tierpark, Friedrichstraße 100)."`
	From   string `json:"from,omitempty" jsonschema:"journey: откуда, если не из дома."`
	At     string `json:"at,omitempty" jsonschema:"journey: выехать в «HH:MM» (сегодня или ближайшее такое); пусто — сейчас."`
	// Minutes is how far ahead to look for departures.
	Minutes int `json:"minutes,omitempty" jsonschema:"departures: на сколько минут вперёд смотреть (по умолчанию 30, максимум 120)."`
}

// Dep is a departure for the model.
type Dep struct {
	Line      string `json:"line"`
	Kind      string `json:"kind"`
	Direction string `json:"direction"`
	Stop      string `json:"stop"`
	// InMin is in how many minutes by real time; At is the clock time.
	InMin     int    `json:"in_min"`
	At        string `json:"at"`
	DelayMin  int    `json:"delay_min,omitempty"`
	Cancelled bool   `json:"cancelled,omitempty"`
	Platform  string `json:"platform,omitempty"`
}

// Trip is a journey option for the model.
type Trip struct {
	Depart    string `json:"depart"`
	InMin     int    `json:"in_min"`
	Arrive    string `json:"arrive"`
	Minutes   int    `json:"minutes"`
	Transfers int    `json:"transfers"`
	// Steps are in order: "walk 250 m to S+U Alexanderplatz", "U5 to U Tierpark (towards
	// Hönow), 20:07".
	Steps     []string `json:"steps"`
	Cancelled bool     `json:"cancelled,omitempty"`
}

// Result is the answer to the model.
type Result struct {
	Ok         bool   `json:"ok"`
	Departures []Dep  `json:"departures,omitempty"`
	Journeys   []Trip `json:"journeys,omitempty"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	Note       string `json:"note,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Description is what the model reads about the tool (the schemas come from Args and Result).
const Description = "Общественный транспорт Берлина (BVG/VBB, реальное время): action=departures — ближайшие " +
	"отправления с остановок у дома («когда электричка?» → mode=suburban, «когда автобус 245?» → line=245); " +
	"action=journey — как доехать (to — куда). Называй линию, направление и через сколько минут; задержки и " +
	"отмены — если есть."

func (t *Transport) clock() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

// Run executes the model's request. Failures are answers (Result.Error), not Go errors.
func (t *Transport) Run(ctx context.Context, args Args) Result {
	if t.API == nil {
		return Result{Error: "транспорт не настроен"}
	}
	switch args.Action {
	case "departures", "":
		return t.departures(ctx, args)
	case "journey":
		return t.journey(ctx, args)
	}
	return Result{Error: "action: departures|journey"}
}

// modes maps the words of the model and of people to HAFAS kinds of transport.
var modes = map[string]string{
	"suburban": "suburban", "s-bahn": "suburban", "sbahn": "suburban", "s": "suburban", "электричка": "suburban",
	"subway": "subway", "u-bahn": "subway", "ubahn": "subway", "u": "subway", "метро": "subway",
	"tram": "tram", "трамвай": "tram", "bus": "bus", "автобус": "bus",
	"regional": "regional", "re": "regional", "rb": "regional", "поезд": "regional",
	"ferry": "ferry", "паром": "ferry", "express": "express",
}

// kinds says a kind of transport in Russian.
var kinds = map[string]string{
	"suburban": "S-Bahn", "subway": "U-Bahn", "tram": "трамвай", "bus": "автобус",
	"regional": "региональный поезд", "express": "поезд дальнего следования", "ferry": "паром",
}

func products(mode string) (Products, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" {
		return nil, nil
	}
	p, ok := modes[m]
	if !ok {
		return nil, errors.New("mode: suburban|subway|tram|bus|regional|ferry")
	}
	return Products{p: true}, nil
}

// stops picks the stops to ask: the named one, the preferred ones or the nearest to home.
func (t *Transport) stops(ctx context.Context, named string) ([]string, error) {
	if named != "" {
		found, err := t.API.Search(ctx, named, true)
		if err != nil {
			return nil, err
		}
		if len(found) == 0 {
			return nil, errors.New("не нашла остановку «" + named + "»")
		}
		return []string{found[0].ID}, nil
	}
	if len(t.Stops) > 0 {
		return t.Stops, nil
	}
	lat, lon, ok := t.home(ctx)
	if !ok {
		return nil, errors.New("не знаю, где дом: задай BVG_STOPS или координаты дома")
	}
	near, err := t.API.Nearby(ctx, lat, lon, nearbyRadius)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, s := range near {
		if s.Type == "stop" && len(ids) < maxStops {
			ids = append(ids, s.ID)
		}
	}
	if len(ids) == 0 {
		return nil, errors.New("рядом с домом нет остановок в радиусе 600 м")
	}
	return ids, nil
}

func (t *Transport) home(ctx context.Context) (float64, float64, bool) {
	if t.Home == nil {
		return 0, 0, false
	}
	return t.Home(ctx)
}

func (t *Transport) departures(ctx context.Context, args Args) Result {
	prods, err := products(args.Mode)
	if err != nil {
		return Result{Error: err.Error()}
	}
	minutes := args.Minutes
	if minutes <= 0 {
		minutes = defaultMinutes
	}
	minutes = min(minutes, maxMinutes)
	ids, err := t.stops(ctx, strings.TrimSpace(args.Stop))
	if err != nil {
		return Result{Error: err.Error()}
	}

	// The stops are asked at once: four trips to HAFAS one after another are seconds of silence.
	type answer struct {
		deps []Departure
		err  error
	}
	answers := make([]answer, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			deps, err := t.API.Departures(ctx, id, minutes, prods)
			answers[i] = answer{deps, err}
		})
	}
	wg.Wait()

	now := t.clock()
	seen := map[string]bool{}
	var out []Dep
	var firstErr error
	for _, a := range answers {
		if a.err != nil {
			firstErr = cmpErr(firstErr, a.err)
			continue
		}
		for _, d := range a.deps {
			// Neighbouring stops return the same trips (one station, different platforms):
			// deduplicate by tripId.
			if seen[d.TripID] || !lineMatches(args.Line, d.Line.Name) || (prods != nil && !prods[d.Line.Product]) {
				continue
			}
			seen[d.TripID] = true
			out = append(out, describeDeparture(d, now))
		}
	}
	if len(out) == 0 && firstErr != nil {
		return Result{Error: firstErr.Error()}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].InMin < out[j].InMin })
	out = slices.DeleteFunc(out, func(d Dep) bool { return d.InMin < 0 })
	if len(out) > maxDepartures {
		out = out[:maxDepartures]
	}
	res := Result{Ok: true, Departures: out}
	if len(out) == 0 {
		res.Note = "в ближайшие " + strconv.Itoa(minutes) + " минут таких отправлений нет"
	}
	return res
}

// cmpErr keeps the first error; the service being down matters more than anything specific.
func cmpErr(have, next error) error {
	if have == nil || errors.Is(next, errUnavailable) {
		return next
	}
	return have
}

// lineMatches compares line names loosely: the model sends "245" or "s 41" for what was said.
func lineMatches(want, name string) bool {
	w := strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(want)), " ", "")
	return w == "" || strings.ReplaceAll(strings.ToUpper(name), " ", "") == w
}

func describeDeparture(d Departure, now time.Time) Dep {
	out := Dep{
		Line: d.Line.Name, Kind: kinds[d.Line.Product], Direction: cleanName(d.Direction),
		Stop: cleanName(d.Stop.Name), Platform: d.Platform, Cancelled: d.Cancelled,
	}
	when := d.When
	if when == "" {
		when = d.PlannedWhen // cancelled departures come without when
	}
	if t, err := time.Parse(time.RFC3339, when); err == nil {
		t = t.In(now.Location())
		out.At = t.Format("15:04")
		out.InMin = minutesUntil(now, t)
	}
	if d.Delay != nil && *d.Delay >= 60 {
		out.DelayMin = *d.Delay / 60
	}
	return out
}

// minutesUntil returns whole minutes until t: "in zero minutes" means it is arriving now.
func minutesUntil(now, t time.Time) int {
	return int(t.Sub(now).Truncate(time.Minute) / time.Minute)
}

// cleanName drops "(Berlin)" from "S+U Alexanderplatz Bhf (Berlin)": in Berlin it goes without
// saying.
func cleanName(s string) string {
	for _, suffix := range []string{" (Berlin)", " (Bln)", ", Berlin"} {
		s = strings.TrimSuffix(s, suffix)
	}
	return strings.TrimSpace(s)
}
