package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/live"
)

// Setup says how far the server is.
type Setup struct {
	State string `json:"state" doc:"waiting: nobody owns this server yet. ready: sign in. damaged: the admin credentials can't be read, and sudo acasa admin reset helps. Treat an unknown value like ready"`
}

// Account is one person.
type Account struct {
	ID                 string    `json:"id" doc:"Never changes, and is never used again"`
	Name               string    `json:"name" doc:"Shown, and used for signing in"`
	Role               string    `json:"role" doc:"admin or member. Treat an unknown value like member"`
	MustChangePassword bool      `json:"must_change_password" doc:"Whether the password was chosen by an admin. Until the person changes it, nothing else works"`
	CreatedAt          time.Time `json:"created_at"`
}

// Session is one browser or app that is signed in.
type Session struct {
	ID         string    `json:"id"`
	Client     string    `json:"client" doc:"What the browser or app calls itself"`
	Current    bool      `json:"current" doc:"Whether this is the one that asks"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at" doc:"Exact to about an hour"`
}

// SignedIn is the answer to signing in.
type SignedIn struct {
	Account Account `json:"account"`
	Token   string  `json:"token,omitempty" doc:"Only when the request asked for it. Send it as Authorization: Bearer"`
}

type (
	setupInput struct {
		Body struct {
			Code      string `json:"code" maxLength:"64" doc:"The setup code that the installer printed"`
			Name      string `json:"name" maxLength:"256"`
			Password  string `json:"password" maxLength:"1024" doc:"At least 12 characters"`
			WantToken bool   `json:"want_token,omitempty" doc:"For apps, which keep the token themselves. Browsers leave it out and get a cookie that scripts can't read"`
		}
	}
	signInInput struct {
		Body struct {
			Name      string `json:"name" maxLength:"256"`
			Password  string `json:"password" maxLength:"1024"`
			WantToken bool   `json:"want_token,omitempty" doc:"For apps, which keep the token themselves. Browsers leave it out and get a cookie that scripts can't read"`
		}
	}
	signedInOutput struct {
		SetCookie []http.Cookie `header:"Set-Cookie"`
		Body      SignedIn
	}
	signedOutOutput struct {
		SetCookie http.Cookie `header:"Set-Cookie"`
	}
	passwordInput struct {
		Body struct {
			OldPassword string `json:"old_password" maxLength:"1024"`
			NewPassword string `json:"new_password" maxLength:"1024" doc:"At least 12 characters"`
		}
	}
	memberInput struct {
		Body struct {
			Name     string `json:"name" maxLength:"256"`
			Password string `json:"password" maxLength:"1024" doc:"A first password of at least 12 characters. It works for 7 days, and only for choosing a new one"`
		}
	}
	idInput struct {
		ID string `path:"id" maxLength:"64"`
	}
	renameInput struct {
		ID   string `path:"id" maxLength:"64"`
		Body struct {
			Name string `json:"name" maxLength:"256"`
		}
	}
	firstPasswordInput struct {
		ID   string `path:"id" maxLength:"64"`
		Body struct {
			Password string `json:"password" maxLength:"1024" doc:"At least 12 characters. It works for 7 days, and only for choosing a new one"`
		}
	}
	none          struct{}
	setupOutput   struct{ Body Setup }
	accountOutput struct{ Body Account }
)

func toAccount(a accounts.Account) Account {
	return Account{ID: a.ID, Name: a.Name, Role: string(a.Role), MustChangePassword: a.MustChangePassword, CreatedAt: a.CreatedAt}
}

// accountsChanged has no names in it: whoever hears it asks again, and gets only
// what they may see.
type accountsChanged struct{}

// changed tells every admin and the person themselves, unless it didn't work.
func (r *routes) changed(id string, err error) error {
	if err == nil {
		r.Live.Publish(live.Event{Key: "accounts", Data: accountsChanged{}, Account: id})
	}
	return err
}

func addAccounts(r *routes) {
	s := r.Accounts

	add(r, everybody, huma.Operation{
		OperationID: "get-setup", Method: http.MethodGet, Path: "/api/v1/setup",
		Summary: "Check whether the server waits for its owner",
	}, func(ctx context.Context, _ *none) (*setupOutput, error) {
		state, err := s.SetupState(ctx)
		return &setupOutput{Setup{State: string(state)}}, err
	})

	add(r, everybody, huma.Operation{
		OperationID: "claim-server", Method: http.MethodPost, Path: "/api/v1/setup",
		Summary: "Create the first admin with the setup code, and sign in",
	}, func(ctx context.Context, in *setupInput) (*signedInOutput, error) {
		token, err := s.Claim(ctx, in.Body.Code, in.Body.Name, in.Body.Password, callerOf(ctx).client)
		return r.signedIn(ctx, token, in.Body.WantToken, err)
	})

	add(r, everybody, huma.Operation{
		OperationID: "sign-in", Method: http.MethodPost, Path: "/api/v1/session",
		Summary: "Sign in",
	}, func(ctx context.Context, in *signInInput) (*signedInOutput, error) {
		c := callerOf(ctx)
		token, err := s.SignIn(ctx, in.Body.Name, c.address, in.Body.Password, c.client)
		return r.signedIn(ctx, token, in.Body.WantToken, err)
	})

	add(r, firstPassword, huma.Operation{
		OperationID: "get-me", Method: http.MethodGet, Path: "/api/v1/session",
		Summary: "Show who is signed in",
	}, func(ctx context.Context, _ *none) (*accountOutput, error) {
		return &accountOutput{toAccount(callerOf(ctx).session.Account)}, nil
	})

	add(r, firstPassword, huma.Operation{
		OperationID: "sign-out", Method: http.MethodDelete, Path: "/api/v1/session",
		Summary: "Sign out",
	}, func(ctx context.Context, _ *none) (*signedOutOutput, error) {
		c := callerOf(ctx)
		err := s.EndSession(ctx, c.session.Account, c.session.ID)
		return &signedOutOutput{sessionCookie("", c.secure)}, err
	})

	add(r, firstPassword, huma.Operation{
		OperationID: "change-password", Method: http.MethodPost, Path: "/api/v1/password/change",
		Summary: "Change my password, and sign out everywhere else",
	}, func(ctx context.Context, in *passwordInput) (*none, error) {
		c := callerOf(ctx)
		return nil, r.changed(c.session.Account.ID, s.ChangePassword(ctx, c.session, c.address, in.Body.OldPassword, in.Body.NewPassword))
	})

	add(r, signedIn, huma.Operation{
		OperationID: "list-sessions", Method: http.MethodGet, Path: "/api/v1/sessions",
		Summary: "List where I am signed in",
	}, func(ctx context.Context, _ *none) (*struct{ Body []Session }, error) {
		me := callerOf(ctx).session
		list, err := s.Sessions(ctx, me.Account)
		out := make([]Session, len(list))
		for i, x := range list {
			out[i] = Session{ID: x.ID, Client: x.Client, Current: x.ID == me.ID, CreatedAt: x.CreatedAt, LastUsedAt: x.LastUsedAt}
		}
		return &struct{ Body []Session }{out}, err
	})

	add(r, signedIn, huma.Operation{
		OperationID: "end-session", Method: http.MethodDelete, Path: "/api/v1/sessions/{id}",
		Summary: "Sign out one of my browsers or apps",
	}, func(ctx context.Context, in *idInput) (*none, error) {
		return nil, s.EndSession(ctx, callerOf(ctx).session.Account, in.ID)
	})

	add(r, admins, huma.Operation{
		OperationID: "list-accounts", Method: http.MethodGet, Path: "/api/v1/accounts",
		Summary: "List everybody who has an account",
	}, func(ctx context.Context, _ *none) (*struct{ Body []Account }, error) {
		list, err := s.List(ctx)
		out := make([]Account, len(list))
		for i, a := range list {
			out[i] = toAccount(a)
		}
		return &struct{ Body []Account }{out}, err
	})

	add(r, admins, huma.Operation{
		OperationID: "create-member", Method: http.MethodPost, Path: "/api/v1/accounts",
		Summary: "Add a member", DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, in *memberInput) (*accountOutput, error) {
		a, err := s.CreateMember(ctx, in.Body.Name, callerOf(ctx).address, in.Body.Password)
		return &accountOutput{toAccount(a)}, r.changed(a.ID, err)
	})

	add(r, admins, huma.Operation{
		OperationID: "rename-account", Method: http.MethodPatch, Path: "/api/v1/accounts/{id}",
		Summary: "Change a name",
	}, func(ctx context.Context, in *renameInput) (*none, error) {
		return nil, r.changed(in.ID, s.Rename(ctx, in.ID, in.Body.Name))
	})

	add(r, admins, huma.Operation{
		OperationID: "reset-member", Method: http.MethodPost, Path: "/api/v1/accounts/{id}/password/reset",
		Summary: "Give a member a new first password, and sign them out",
	}, func(ctx context.Context, in *firstPasswordInput) (*none, error) {
		return nil, r.changed(in.ID, s.SetFirstPassword(ctx, in.ID, callerOf(ctx).address, in.Body.Password))
	})

	add(r, admins, huma.Operation{
		OperationID: "delete-member", Method: http.MethodDelete, Path: "/api/v1/accounts/{id}",
		Summary: "Delete a member, but not their files",
	}, func(ctx context.Context, in *idInput) (*none, error) {
		return nil, r.changed(in.ID, s.DeleteMember(ctx, in.ID))
	})
}

// signedIn answers with a cookie for browsers, or with the token for apps. Never
// with both, so that no script in a browser can read a token.
func (r *routes) signedIn(ctx context.Context, token string, wantToken bool, err error) (*signedInOutput, error) {
	if err != nil {
		return nil, err
	}
	session, err := r.Accounts.Authenticate(ctx, token)
	if err != nil {
		return nil, err
	}
	out := &signedInOutput{Body: SignedIn{Account: toAccount(session.Account)}}
	if wantToken {
		out.Body.Token = token
		return out, nil
	}
	c := callerOf(ctx)
	out.SetCookie = []http.Cookie{sessionCookie(token, c.secure)}
	// This browser forgets who was signed in before, so that session ends too.
	// Otherwise an open page could still show the news of that person.
	if before, err := r.Accounts.Authenticate(ctx, c.token); err == nil {
		if err := r.Accounts.EndSession(ctx, before.Account, before.ID); err != nil {
			slog.Warn("the session before this one can't be ended", "error", err)
		}
	}
	return out, nil
}
