package api

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/metrics"
)

func TestMetrics(t *testing.T) {
	s, ana, ion, _ := family(t)
	for path, want := range map[string]int{
		"/api/v1/metrics": 200, "/api/v1/metrics?hours=2160": 200, "/api/v1/metrics?hours=0": 422, "/api/v1/metrics?hours=9999": 422,
	} {
		a := s.send(request{method: "GET", path: path, token: ana})
		if a.Code != want {
			t.Errorf("%s: %d %s", path, a.Code, a.Body)
		}
		if want == 200 {
			var out PastMetrics
			if err := json.Unmarshal(a.Body.Bytes(), &out); err != nil || out.StepSeconds < 60 || out.Samples == nil {
				t.Errorf("%s: %s", path, a.Body)
			}
		}
	}

	admin, member := s.open(s.handler, ana), s.open(s.handler, ion)
	admin.want("ready")
	member.want("ready")
	sample := metrics.Sample{At: time.Now()}
	sample.Values[metrics.CPU] = 12.345
	sample.Values[metrics.Temperature] = math.NaN()
	s.hub.Publish(live.Event{Key: "metrics", Data: sample})
	e := admin.next()
	got, _ := e["metrics"].(map[string]any)
	if _, known := got["temperature_celsius"]; e["type"] != "metrics" || got["cpu_percent"] != 12.3 || got["disk_used_bytes"] != 0.0 || known {
		t.Errorf("got %v", e)
	}
	s.hub.Close()
	if e := member.next(); e != nil {
		t.Errorf("a member sees %v", e)
	}
}
