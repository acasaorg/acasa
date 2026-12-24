package api

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/doctor"
)

// DoctorReport is the result of running acasa's built-in health checks.
type DoctorReport struct {
	CheckedAt time.Time     `json:"checked_at" doc:"When the checks ran"`
	Status    string        `json:"status" doc:"ok, warn, unknown or fail. Treat unknown values as unknown"`
	Version   string        `json:"version" doc:"Version of the running server"`
	Checks    []DoctorCheck `json:"checks" doc:"One entry per checked subsystem"`
}

// DoctorCheck is the result of one health check. Uses codes and structured
// values rather than sentences so each app can show messages in its own language.
type DoctorCheck struct {
	Name    string            `json:"name" doc:"Subsystem name, such as acasad, hostd, installation, storage, database, network or system"`
	Status  string            `json:"status" doc:"ok, warn, unknown or fail. Treat unknown values as unknown"`
	Code    string            `json:"code" doc:"Machine-readable status code, such as ok, unreachable, permission_denied or disk_low"`
	Details map[string]string `json:"details,omitempty" doc:"Structured key-value details for this check"`
}

func toDoctorReport(r doctor.Report) DoctorReport {
	checks := make([]DoctorCheck, len(r.Checks))
	for i, c := range r.Checks {
		checks[i] = DoctorCheck{
			Name:    c.Name,
			Status:  c.Status,
			Code:    c.Code,
			Details: c.Details,
		}
	}
	return DoctorReport{
		CheckedAt: r.CheckedAt,
		Status:    r.Status,
		Version:   r.Version,
		Checks:    checks,
	}
}

func addDoctor(r *routes) {
	cfg := r.Doctor
	cfg.SelfHealthy = true
	if r.Network != nil && cfg.Network == nil {
		cfg.Network = r.Network
	}

	add(r, admins, huma.Operation{
		OperationID: "get-doctor",
		Method:      http.MethodGet,
		Path:        "/api/v1/doctor",
		Summary:     "Run built-in server health checks",
	}, func(ctx context.Context, _ *struct{}) (*struct{ Body DoctorReport }, error) {
		return &struct{ Body DoctorReport }{Body: toDoctorReport(doctor.Run(ctx, cfg))}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "get-diag",
		Method:      http.MethodGet,
		Path:        "/api/v1/diag",
		Summary:     "Download a redacted diagnostic bundle",
		Description: "Returns a gzip-compressed tar archive of allow-listed diagnostics. Databases, credentials, setup codes and identifying network addresses are omitted; inspect before publishing.",
		Responses: map[string]*huma.Response{"200": {
			Description: "Redacted diagnostic archive",
			Content: map[string]*huma.MediaType{
				"application/gzip": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}},
			},
		}},
	}, func(ctx context.Context, _ *struct{}) (*huma.StreamResponse, error) {
		var buf bytes.Buffer
		if _, err := doctor.WriteBundle(ctx, cfg, &buf); err != nil {
			return nil, err
		}
		data := buf.Bytes()
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			_, w := unwrap(hc)
			w.Header().Set("Content-Type", "application/gzip")
			w.Header().Set("Content-Disposition", `attachment; filename="acasa-diag.tar.gz"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data)
		}}, nil
	})
}
