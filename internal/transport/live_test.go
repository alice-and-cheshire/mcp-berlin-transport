package transport

import (
	"context"
	"os"
	"testing"
)

// BVG_LIVE=1 runs against the real v6.bvg.transport.rest (from Alexanderplatz).
func TestLive(t *testing.T) {
	if os.Getenv("BVG_LIVE") != "1" {
		t.Skip("BVG_LIVE=1")
	}
	tr := &Transport{API: &Client{}, Home: alex}
	res := tr.Run(context.Background(), Args{Action: "departures", Mode: "suburban"})
	if !res.Ok || len(res.Departures) == 0 {
		t.Fatalf("departures: %+v", res)
	}
	t.Logf("%+v", res.Departures)
	res = tr.Run(context.Background(), Args{Action: "journey", To: "Tierpark"})
	if !res.Ok {
		t.Fatalf("journey: %+v", res)
	}
	t.Logf("%+v", res.Journeys)
}
