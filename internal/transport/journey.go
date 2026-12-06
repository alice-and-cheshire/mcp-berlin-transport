package transport

// journey.go is "how do I get to…": from home (or a named place) to a stop, an address or a
// point of interest, the two nearest options step by step.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// place resolves an origin or destination by name: the first thing HAFAS finds (stop, address,
// place).
func (t *Transport) place(ctx context.Context, name string) (Place, string, error) {
	found, err := t.API.Search(ctx, name, false)
	if err != nil {
		return Place{}, "", err
	}
	if len(found) == 0 {
		return Place{}, "", fmt.Errorf("не нашла «%s»", name)
	}
	s := found[0]
	label := s.Name
	if label == "" {
		label = s.Address
	}
	switch {
	case s.Type == "stop":
		return Place{StopID: s.ID}, cleanName(label), nil
	case s.POI:
		return Place{PoiID: s.ID, Name: label, Lat: s.Latitude, Lon: s.Longitude}, label, nil
	default:
		return Place{Lat: s.Latitude, Lon: s.Longitude, Name: label}, label, nil
	}
}

func (t *Transport) journey(ctx context.Context, args Args) Result {
	to := strings.TrimSpace(args.To)
	if to == "" {
		return Result{Error: "нужен to — куда ехать"}
	}
	var from Place
	fromLabel := "дом"
	if name := strings.TrimSpace(args.From); name != "" {
		p, label, err := t.place(ctx, name)
		if err != nil {
			return Result{Error: err.Error()}
		}
		from, fromLabel = p, label
	} else {
		lat, lon, ok := t.home(ctx)
		switch {
		case ok:
			from = Place{Lat: lat, Lon: lon}
		case len(t.Stops) > 0:
			from = Place{StopID: t.Stops[0]}
		default:
			return Result{Error: "не знаю, где дом: задай координаты дома или BVG_STOPS"}
		}
	}
	dest, toLabel, err := t.place(ctx, to)
	if err != nil {
		return Result{Error: err.Error()}
	}
	now := t.clock()
	var departure time.Time
	if args.At != "" {
		at, err := time.ParseInLocation("15:04", strings.TrimSpace(args.At), now.Location())
		if err != nil {
			return Result{Error: "at: «HH:MM»"}
		}
		departure = time.Date(now.Year(), now.Month(), now.Day(), at.Hour(), at.Minute(), 0, 0, now.Location())
		if departure.Before(now) {
			departure = departure.AddDate(0, 0, 1)
		}
	}
	journeys, err := t.API.Journeys(ctx, from, dest, departure)
	if err != nil {
		return Result{Error: err.Error()}
	}
	if len(journeys) == 0 {
		return Result{Error: "маршрута не нашлось"}
	}
	res := Result{Ok: true, From: fromLabel, To: toLabel}
	for _, j := range journeys {
		if trip, ok := describeJourney(j, now); ok {
			res.Journeys = append(res.Journeys, trip)
		}
	}
	if len(res.Journeys) == 0 {
		return Result{Error: "маршрута не нашлось"}
	}
	return res
}

var errEmptyJourney = errors.New("empty journey")

func describeJourney(j Journey, now time.Time) (Trip, bool) {
	if len(j.Legs) == 0 {
		return Trip{}, false
	}
	first, last := j.Legs[0], j.Legs[len(j.Legs)-1]
	dep, err1 := legTime(first.Departure, first.PlannedDeparture, now)
	arr, err2 := legTime(last.Arrival, last.PlannedArrival, now)
	if err1 != nil || err2 != nil {
		return Trip{}, false
	}
	trip := Trip{Depart: dep.Format("15:04"), InMin: minutesUntil(now, dep), Arrive: arr.Format("15:04"),
		Minutes: int(arr.Sub(dep).Round(time.Minute) / time.Minute)}
	rides := 0
	for _, l := range j.Legs {
		if l.Cancelled {
			trip.Cancelled = true
		}
		if l.Walking || l.Line == nil {
			if l.Distance > 0 {
				to := cleanName(l.Destination.Name)
				if to == "" {
					to = cleanName(l.Destination.Address)
				}
				trip.Steps = append(trip.Steps, fmt.Sprintf("пешком %d м до %s", l.Distance, to))
			}
			continue
		}
		rides++
		at, _ := legTime(l.Departure, l.PlannedDeparture, now)
		step := fmt.Sprintf("%s %s до %s (направление %s), отправление %s",
			kinds[l.Line.Product], l.Line.Name, cleanName(l.Destination.Name), cleanName(l.Direction), at.Format("15:04"))
		if l.DepartureDelay != nil && *l.DepartureDelay >= 60 {
			step += fmt.Sprintf(", задержка %d мин", *l.DepartureDelay/60)
		}
		if l.Cancelled {
			step += ", ОТМЕНЁН"
		}
		trip.Steps = append(trip.Steps, step)
	}
	trip.Transfers = max(0, rides-1)
	return trip, true
}

// legTime is the real-time time of a leg, or the planned one without it.
func legTime(real, planned string, now time.Time) (time.Time, error) {
	s := real
	if s == "" {
		s = planned
	}
	if s == "" {
		return time.Time{}, errEmptyJourney
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, err
	}
	return t.In(now.Location()), nil
}
