package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/notifications"
)

// Alert is one entry in the alert inbox.
type Alert struct {
	ID        string            `json:"id"`
	Severity  string            `json:"severity" enum:"info,warning,critical" doc:"Urgency of the alert"`
	Code      string            `json:"code" doc:"Stable code that apps translate into the user's language"`
	Params    map[string]string `json:"params" doc:"Values for translating the alert; never secrets"`
	ReadAt    *time.Time        `json:"read_at,omitempty" doc:"When the alert was marked as read"`
	CreatedAt time.Time         `json:"created_at"`
}

// AlertList is the response for listing the alert inbox.
type AlertList struct {
	Alerts []Alert `json:"alerts"`
	Unread int64   `json:"unread" doc:"Total number of unread alerts visible to this caller"`
}

// AlertDelivery reports whether a channel received an alert.
type AlertDelivery struct {
	ChannelID   string    `json:"channel_id"`
	State       string    `json:"state" enum:"sent,failed"`
	ErrorCode   string    `json:"error_code,omitempty" doc:"Redacted reason when delivery failed"`
	AttemptedAt time.Time `json:"attempted_at"`
	// Set while more tries follow.
	RetryAt *time.Time `json:"retry_at,omitempty" doc:"When the server tries again. Absent once it was sent or given up"`
}

// EmailChannelConfig holds non-secret SMTP settings.
type EmailChannelConfig struct {
	Host     string   `json:"host"`
	Port     int      `json:"port" minimum:"1" maximum:"65535"`
	TLSMode  string   `json:"tls_mode,omitempty" enum:"starttls,tls,none"`
	Username string   `json:"username,omitempty"`
	From     string   `json:"from"`
	To       []string `json:"to"`
}

// NtfyChannelConfig holds non-secret ntfy settings.
type NtfyChannelConfig struct {
	Server string `json:"server"`
	Topic  string `json:"topic"`
}

// WebhookChannelConfig holds the address of a webhook, which is often a secret by itself.
type WebhookChannelConfig struct {
	URL  string `json:"url" doc:"Where alerts go. Always empty in answers, because it can be a secret; empty in an update keeps the stored one"`
	Host string `json:"host,omitempty" doc:"Only in answers: the part of the address that isn't secret, such as https://chat.example"`
}

// NotificationChannelConfig holds non-secret settings for one channel kind.
type NotificationChannelConfig struct {
	Language string                `json:"language,omitempty" doc:"Language for email and ntfy alerts (en or ro; defaults to en)"`
	Email    *EmailChannelConfig   `json:"email,omitempty"`
	Ntfy     *NtfyChannelConfig    `json:"ntfy,omitempty"`
	Webhook  *WebhookChannelConfig `json:"webhook,omitempty"`
}

// NotificationChannel is a configured delivery channel without its secret.
type NotificationChannel struct {
	ID            string                    `json:"id"`
	Kind          string                    `json:"kind" enum:"email,ntfy,webhook"`
	Name          string                    `json:"name"`
	Enabled       bool                      `json:"enabled"`
	MinSeverity   string                    `json:"min_severity" enum:"info,warning,critical"`
	Config        NotificationChannelConfig `json:"config"`
	HasSecret     bool                      `json:"has_secret" doc:"True when a password, token, or signing secret is stored"`
	LastErrorCode string                    `json:"last_error_code,omitempty"`
	LastSentAt    *time.Time                `json:"last_sent_at,omitempty"`
	CreatedAt     time.Time                 `json:"created_at"`
	UpdatedAt     time.Time                 `json:"updated_at"`
}

type createChannelRequest struct {
	Kind        string                    `json:"kind" enum:"email,ntfy,webhook"`
	Name        string                    `json:"name"`
	Enabled     bool                      `json:"enabled"`
	MinSeverity string                    `json:"min_severity,omitempty" enum:"info,warning,critical"`
	Config      NotificationChannelConfig `json:"config"`
	Secret      string                    `json:"secret,omitempty" doc:"Optional SMTP password, ntfy bearer token, or webhook HMAC secret"`
}

type updateChannelRequest struct {
	Name        string                    `json:"name"`
	Enabled     bool                      `json:"enabled"`
	MinSeverity string                    `json:"min_severity,omitempty" enum:"info,warning,critical"`
	Config      NotificationChannelConfig `json:"config"`
	Secret      string                    `json:"secret,omitempty" doc:"When non-empty, replaces the stored secret"`
	ClearSecret bool                      `json:"clear_secret,omitempty" doc:"When true, removes the stored secret"`
}

type testChannelResult struct {
	Status string `json:"status" enum:"sent"`
}

func toAlert(a notifications.Alert) Alert {
	params := a.Params
	if params == nil {
		params = map[string]string{}
	}
	out := Alert{
		ID:        a.ID,
		Severity:  string(a.Severity),
		Code:      a.Code,
		Params:    params,
		CreatedAt: a.CreatedAt,
	}
	if !a.ReadAt.IsZero() {
		t := a.ReadAt
		out.ReadAt = &t
	}
	return out
}

func toChannelConfig(c notifications.ChannelConfig) NotificationChannelConfig {
	out := NotificationChannelConfig{Language: c.Language}
	if c.Email != nil {
		to := make([]string, len(c.Email.To))
		copy(to, c.Email.To)
		out.Email = &EmailChannelConfig{
			Host:     c.Email.Host,
			Port:     c.Email.Port,
			TLSMode:  string(c.Email.TLSMode),
			Username: c.Email.Username,
			From:     c.Email.From,
			To:       to,
		}
	}
	if c.Ntfy != nil {
		out.Ntfy = &NtfyChannelConfig{Server: c.Ntfy.Server, Topic: c.Ntfy.Topic}
	}
	if c.Webhook != nil {
		out.Webhook = &WebhookChannelConfig{Host: c.Webhook.Host()}
	}
	return out
}

func fromChannelConfig(c NotificationChannelConfig) notifications.ChannelConfig {
	out := notifications.ChannelConfig{Language: c.Language}
	if c.Email != nil {
		to := make([]string, len(c.Email.To))
		copy(to, c.Email.To)
		out.Email = &notifications.EmailConfig{
			Host:     c.Email.Host,
			Port:     c.Email.Port,
			TLSMode:  notifications.TLSMode(c.Email.TLSMode),
			Username: c.Email.Username,
			From:     c.Email.From,
			To:       to,
		}
	}
	if c.Ntfy != nil {
		out.Ntfy = &notifications.NtfyConfig{Server: c.Ntfy.Server, Topic: c.Ntfy.Topic}
	}
	if c.Webhook != nil {
		out.Webhook = &notifications.WebhookConfig{URL: c.Webhook.URL}
	}
	return out
}

func toNotificationChannel(c notifications.ChannelRecord) NotificationChannel {
	out := NotificationChannel{
		ID:            c.ID,
		Kind:          string(c.Kind),
		Name:          c.Name,
		Enabled:       c.Enabled,
		MinSeverity:   string(c.MinSeverity),
		Config:        toChannelConfig(c.Config),
		HasSecret:     c.HasSecret,
		LastErrorCode: c.LastErrorCode,
		CreatedAt:     c.CreatedAt,
		UpdatedAt:     c.UpdatedAt,
	}
	if !c.LastSentAt.IsZero() {
		t := c.LastSentAt
		out.LastSentAt = &t
	}
	return out
}

func alertViewer(ctx context.Context) notifications.Viewer {
	me := callerOf(ctx).session.Account
	return notifications.Viewer{
		AccountID: me.ID,
		Admin:     me.Role == accounts.Admin,
	}
}

func addNotifications(r *routes) {
	add(r, signedIn, huma.Operation{
		OperationID: "list-alerts",
		Method:      http.MethodGet,
		Path:        "/api/v1/alerts",
		Summary:     "List the alert inbox: server alerts and their own for an admin, their own for a member",
	}, func(ctx context.Context, in *struct {
		Limit int `query:"limit" minimum:"1" maximum:"200" default:"100"`
	},
	) (*struct{ Body AlertList }, error) {
		viewer := alertViewer(ctx)
		list, err := r.Notifications.ListAlerts(ctx, viewer, in.Limit)
		if err != nil {
			return nil, err
		}
		unread, err := r.Notifications.CountUnread(ctx, viewer)
		if err != nil {
			return nil, err
		}
		alerts := make([]Alert, len(list))
		for i, a := range list {
			alerts[i] = toAlert(a)
		}
		return &struct{ Body AlertList }{Body: AlertList{Alerts: alerts, Unread: unread}}, nil
	})

	add(r, signedIn, huma.Operation{
		OperationID: "mark-alert-read",
		Method:      http.MethodPost,
		Path:        "/api/v1/alerts/{id}/read",
		Summary:     "Mark an alert as read",
	}, func(ctx context.Context, in *struct {
		ID string `path:"id"`
	},
	) (*struct{ Body Alert }, error) {
		a, err := r.Notifications.MarkRead(ctx, alertViewer(ctx), in.ID)
		if err != nil {
			return nil, err
		}
		return &struct{ Body Alert }{Body: toAlert(a)}, nil
	})

	add(r, signedIn, huma.Operation{
		OperationID: "mark-all-alerts-read",
		Method:      http.MethodPost,
		Path:        "/api/v1/alerts/read-all",
		Summary:     "Mark all visible alerts as read",
	}, func(ctx context.Context, _ *none) (*struct{}, error) {
		return &struct{}{}, r.Notifications.MarkAllRead(ctx, alertViewer(ctx))
	})

	add(r, signedIn, huma.Operation{
		OperationID: "delete-alert",
		Method:      http.MethodDelete,
		Path:        "/api/v1/alerts/{id}",
		Summary:     "Delete an alert from the inbox",
	}, func(ctx context.Context, in *struct {
		ID string `path:"id"`
	},
	) (*struct{}, error) {
		return &struct{}{}, r.Notifications.DeleteAlert(ctx, alertViewer(ctx), in.ID)
	})

	add(r, admins, huma.Operation{
		OperationID: "list-alert-deliveries",
		Method:      http.MethodGet,
		Path:        "/api/v1/alerts/{id}/deliveries",
		Summary:     "List delivery outcomes for an alert across notification channels",
	}, func(ctx context.Context, in *struct {
		ID string `path:"id"`
	},
	) (*struct{ Body []AlertDelivery }, error) {
		list, err := r.Notifications.ListDeliveries(ctx, alertViewer(ctx), in.ID)
		if err != nil {
			return nil, err
		}
		out := make([]AlertDelivery, len(list))
		for i, d := range list {
			out[i] = AlertDelivery{
				ChannelID:   d.ChannelID,
				State:       d.State,
				ErrorCode:   d.ErrorCode,
				AttemptedAt: d.AttemptedAt,
			}
			if !d.NextAt.IsZero() {
				out[i].RetryAt = &d.NextAt
			}
		}
		return &struct{ Body []AlertDelivery }{Body: out}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "list-notification-channels",
		Method:      http.MethodGet,
		Path:        "/api/v1/notifications/channels",
		Summary:     "List configured notification channels without their secrets",
	}, func(ctx context.Context, _ *none) (*struct{ Body []NotificationChannel }, error) {
		list, err := r.Notifications.ListChannels(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]NotificationChannel, len(list))
		for i, c := range list {
			out[i] = toNotificationChannel(c)
		}
		return &struct{ Body []NotificationChannel }{Body: out}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "create-notification-channel",
		Method:      http.MethodPost,
		Path:        "/api/v1/notifications/channels",
		Summary:     "Add a notification channel (email, ntfy, or webhook)",
	}, func(ctx context.Context, in *struct {
		Body createChannelRequest
	},
	) (*struct{ Body NotificationChannel }, error) {
		ch, err := r.Notifications.CreateChannel(ctx, notifications.ChannelInput{
			Kind:        notifications.Kind(in.Body.Kind),
			Name:        in.Body.Name,
			Enabled:     in.Body.Enabled,
			MinSeverity: notifications.Severity(in.Body.MinSeverity),
			Config:      fromChannelConfig(in.Body.Config),
			Secret:      in.Body.Secret,
			SetSecret:   true,
		})
		if err != nil {
			return nil, err
		}
		return &struct{ Body NotificationChannel }{Body: toNotificationChannel(ch)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "update-notification-channel",
		Method:      http.MethodPut,
		Path:        "/api/v1/notifications/channels/{id}",
		Summary:     "Update a notification channel; omit secret, or leave the address of a webhook empty, to keep the stored one",
	}, func(ctx context.Context, in *struct {
		ID   string `path:"id"`
		Body updateChannelRequest
	},
	) (*struct{ Body NotificationChannel }, error) {
		if in.Body.ClearSecret && in.Body.Secret != "" {
			return nil, notifications.ErrInvalidChannel
		}
		setSecret := in.Body.ClearSecret || in.Body.Secret != ""
		secret := in.Body.Secret
		if in.Body.ClearSecret {
			secret = ""
		}
		ch, err := r.Notifications.UpdateChannel(ctx, in.ID, notifications.ChannelInput{
			Name:        in.Body.Name,
			Enabled:     in.Body.Enabled,
			MinSeverity: notifications.Severity(in.Body.MinSeverity),
			Config:      fromChannelConfig(in.Body.Config),
			Secret:      secret,
			SetSecret:   setSecret,
		})
		if err != nil {
			return nil, err
		}
		return &struct{ Body NotificationChannel }{Body: toNotificationChannel(ch)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "delete-notification-channel",
		Method:      http.MethodDelete,
		Path:        "/api/v1/notifications/channels/{id}",
		Summary:     "Remove a notification channel",
	}, func(ctx context.Context, in *struct {
		ID string `path:"id"`
	},
	) (*struct{}, error) {
		return &struct{}{}, r.Notifications.DeleteChannel(ctx, in.ID)
	})

	add(r, admins, huma.Operation{
		OperationID: "test-notification-channel",
		Method:      http.MethodPost,
		Path:        "/api/v1/notifications/channels/{id}/test",
		Summary:     "Send a test alert through a notification channel",
	}, func(ctx context.Context, in *struct {
		ID string `path:"id"`
	},
	) (*struct{ Body testChannelResult }, error) {
		if err := r.Notifications.TestChannel(ctx, in.ID); err != nil {
			return nil, err
		}
		return &struct{ Body testChannelResult }{Body: testChannelResult{Status: "sent"}}, nil
	})
}
