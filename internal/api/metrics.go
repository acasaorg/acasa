package api

import (
	"context"
	"math"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/metrics"
)

// Metrics says how busy the server is, now or on average in a stretch of time.
type Metrics struct {
	At              time.Time `json:"at" doc:"When it was measured, or when the stretch began"`
	CPU             *float64  `json:"cpu_percent,omitempty" doc:"0 to 100, for all cores together. Every value is missing when the server can't measure it"`
	Temperature     *float64  `json:"temperature_celsius,omitempty" doc:"Of the processor"`
	MemoryUsed      *float64  `json:"memory_used_bytes,omitempty"`
	MemoryTotal     *float64  `json:"memory_total_bytes,omitempty"`
	DiskUsed        *float64  `json:"disk_used_bytes,omitempty" doc:"Of the disk with acasa's own data"`
	DiskTotal       *float64  `json:"disk_total_bytes,omitempty"`
	DiskRead        *float64  `json:"disk_read_bytes_per_second,omitempty" doc:"Of all disks"`
	DiskWritten     *float64  `json:"disk_written_bytes_per_second,omitempty"`
	NetworkReceived *float64  `json:"network_received_bytes_per_second,omitempty" doc:"Of all network cards"`
	NetworkSent     *float64  `json:"network_sent_bytes_per_second,omitempty"`
}

// PastMetrics is what a chart shows.
type PastMetrics struct {
	StepSeconds int64     `json:"step_seconds" doc:"How long the stretch of each sample is"`
	Samples     []Metrics `json:"samples" doc:"Oldest first. A gap means that the server was off"`
}

func toMetrics(s metrics.Sample) Metrics {
	v := func(i metrics.Value, precision float64) *float64 {
		if math.IsNaN(s.Values[i]) {
			return nil
		}
		x := math.Round(s.Values[i]*precision) / precision
		return &x
	}
	return Metrics{
		At: s.At, CPU: v(metrics.CPU, 10), Temperature: v(metrics.Temperature, 10),
		MemoryUsed: v(metrics.MemoryUsed, 1), MemoryTotal: v(metrics.MemoryTotal, 1),
		DiskUsed: v(metrics.DiskUsed, 1), DiskTotal: v(metrics.DiskTotal, 1),
		DiskRead: v(metrics.DiskRead, 1), DiskWritten: v(metrics.DiskWritten, 1),
		NetworkReceived: v(metrics.NetworkReceived, 1), NetworkSent: v(metrics.NetworkSent, 1),
	}
}

type pastInput struct {
	Hours int `query:"hours" minimum:"1" maximum:"2160" default:"1" doc:"How far back. The server keeps 90 days"`
}

func addMetrics(r *routes) {
	add(r, admins, huma.Operation{
		OperationID: "get-past-metrics", Method: http.MethodGet, Path: "/api/v1/metrics",
		Summary:     "See how busy the server was",
		Description: "The present comes every two seconds from the event stream, as an event of the type metrics.",
	}, func(ctx context.Context, in *pastInput) (*struct{ Body PastMetrics }, error) {
		step, samples, err := r.Metrics.Past(ctx, time.Duration(in.Hours)*time.Hour)
		out := PastMetrics{StepSeconds: int64(step.Seconds()), Samples: make([]Metrics, len(samples))}
		for i, s := range samples {
			out.Samples[i] = toMetrics(s)
		}
		return &struct{ Body PastMetrics }{out}, err
	})
}
