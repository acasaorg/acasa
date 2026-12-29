package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/https"
)

// HTTPSStatus reports the server's browser HTTPS posture and whether the
// current request arrived over browser-trusted HTTPS.
type HTTPSStatus struct {
	Posture              string   `json:"posture" enum:"plain_http,tailscale,remote_provider,custom_domain" doc:"Active HTTPS mode of the server"`
	HTTPSReady           bool     `json:"https_ready" doc:"True when the server has a browser-trusted HTTPS certificate ready"`
	Domain               string   `json:"domain,omitempty" doc:"Active browser-trusted HTTPS hostname, if any"`
	RequestSecure        bool     `json:"request_secure" doc:"True when this request arrived over browser-trusted HTTPS"`
	PasskeysAvailable    bool     `json:"passkeys_available" doc:"True when passkeys can be registered and used on this request's origin"`
	PWAInstallable       bool     `json:"pwa_installable" doc:"True when the web app can be installed as a PWA on this request's origin"`
	ShowPlainHTTPWarning bool     `json:"show_plain_http_warning" doc:"True when the UI should warn that passwords on plain HTTP can be read on the local network"`
	AvailableOptions     []string `json:"available_options" doc:"Ways the owner can enable browser-trusted HTTPS"`
}

func addHTTPS(r *routes) {
	add(r, everybody, huma.Operation{
		OperationID: "get-https",
		Method:      http.MethodGet,
		Path:        "/api/v1/system/https",
		Summary:     "Report the server's browser HTTPS posture and this request's transport security",
	}, func(ctx context.Context, _ *none) (*struct{ Body HTTPSStatus }, error) {
		req := callerOf(ctx).req
		var (
			posture https.Posture
			status  https.RequestStatus
		)
		if r.HTTPS != nil {
			posture, status = r.HTTPS(req)
		} else {
			posture = https.EvaluatePosture(https.Config{})
			status = https.InspectRequest(req, posture, https.InspectOptions{})
		}
		options := posture.AvailableHTTPSOptions
		if options == nil {
			options = []string{}
		}
		return &struct{ Body HTTPSStatus }{
			Body: HTTPSStatus{
				Posture:              string(posture.Mode),
				HTTPSReady:           posture.BrowserTrustedTLS,
				Domain:               posture.ActiveDomain,
				RequestSecure:        status.IsSecure,
				PasskeysAvailable:    status.PasskeysAvailable,
				PWAInstallable:       status.PWAInstallable,
				ShowPlainHTTPWarning: status.ShowPlainHTTPWarning,
				AvailableOptions:     options,
			},
		}, nil
	})
}
