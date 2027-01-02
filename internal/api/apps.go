package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/appstore"
	"github.com/acasaorg/acasa/internal/live"
)

// App is an app that this server runs.
type App struct {
	ID    string `json:"id" doc:"Its name in the catalogue, such as immich"`
	Port  int    `json:"port" doc:"Where it opens: this port, on the address that you already use for the server"`
	State string `json:"state" doc:"open, closed while it can't be used, for example during an update, or no_port when another program has its port. Treat an unknown value like closed"`
}

type appPersonInput struct {
	ID      string `path:"id" maxLength:"64"`
	Account string `path:"account" maxLength:"64"`
}

func addApps(r *routes) {
	s := r.Apps

	add(r, signedIn, huma.Operation{
		OperationID: "list-apps", Method: http.MethodGet, Path: "/api/v1/apps",
		Summary: "List the apps that I may open: all of them for an admin",
	}, func(ctx context.Context, _ *none) (*struct{ Body []App }, error) {
		list, err := s.List(ctx, callerOf(ctx).session.Account)
		out := make([]App, len(list))
		for i, a := range list {
			out[i] = App{ID: a.ID, Port: int(a.Port), State: string(a.State)}
		}
		return &struct{ Body []App }{out}, err
	})

	add(r, admins, huma.Operation{
		OperationID: "list-app-people", Method: http.MethodGet, Path: "/api/v1/apps/{id}/people",
		Summary: "List the accounts of the members who may open an app. Admins may open all of them",
	}, func(ctx context.Context, in *idInput) (*struct{ Body []string }, error) {
		list, err := s.People(ctx, in.ID)
		return &struct{ Body []string }{list}, err
	})

	add(r, admins, huma.Operation{
		OperationID: "give-app", Method: http.MethodPut, Path: "/api/v1/apps/{id}/people/{account}",
		Summary: "Let a member open an app",
	}, func(ctx context.Context, in *appPersonInput) (*none, error) {
		return nil, r.changed(s.Give(ctx, in.ID, in.Account))
	})

	add(r, admins, huma.Operation{
		OperationID: "take-app", Method: http.MethodDelete, Path: "/api/v1/apps/{id}/people/{account}",
		Summary: "Take an app away from a member, and end their open connections to it",
	}, func(ctx context.Context, in *appPersonInput) (*none, error) {
		return nil, r.changed(s.Take(ctx, in.ID, in.Account))
	})
}

// changed tells every open page that somebody may open other apps than before.
func (r *routes) changed(err error) error {
	if err == nil {
		r.Live.Publish(live.Event{Key: "apps", Data: appstore.Changed{}, Everybody: true})
	}
	return err
}
