package accounts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/acasaorg/acasa/internal/accounts/store"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

// SetupState says whether the server has an owner.
type SetupState string

// The states of a server.
const (
	Waiting SetupState = "waiting"
	Ready   SetupState = "ready"
	Damaged SetupState = "damaged"
)

// SetupState asks acasa-hostd.
func (s *Service) SetupState(ctx context.Context) (SetupState, error) {
	res, err := s.host.GetStatus(ctx, &hostdv1.GetStatusRequest{})
	if err != nil {
		return "", fromHost(err)
	}
	switch res.GetSetupState() {
	case hostdv1.SetupState_SETUP_STATE_WAITING:
		return Waiting, nil
	case hostdv1.SetupState_SETUP_STATE_DONE:
		return Ready, nil
	default:
		return Damaged, nil
	}
}

// Claim makes the caller the owner of a server that waits for one, and signs
// them in. After any crash it can run again with the same name.
func (s *Service) Claim(ctx context.Context, code, name, newPassword, client string) (token string, err error) {
	ctx, stop := finish(ctx)
	defer stop()
	s.admins.Lock()
	defer s.admins.Unlock()
	state, err := s.SetupState(ctx)
	switch {
	case err != nil:
		return "", err
	case state == Damaged:
		return "", ErrDamaged
	case state == Ready:
		return "", ErrClaimed
	}
	shown, key, err := cleanName(name)
	if err != nil {
		return "", err
	}
	// Without an account, acasa-hostd only checks the code. So a stranger writes
	// nothing here and can't find out names.
	_, err = s.host.ClaimServer(ctx, &hostdv1.ClaimServerRequest{SetupCode: code})
	switch {
	case hostSays(err, "WRONG_PROOF"):
		return "", ErrWrongCode
	case !hostSays(err, "BAD_ACCOUNT"):
		return "", errors.Join(errors.New("acasa-hostd didn't check the setup code"), fromHost(err))
	}
	// The account comes first, so that acasa-hostd never knows an admin that
	// acasad doesn't.
	id, created, err := s.ownerAccount(ctx, shown, key)
	if err != nil {
		return "", err
	}
	claimed, err := s.host.ClaimServer(ctx, &hostdv1.ClaimServerRequest{SetupCode: code, AccountId: id, Password: newPassword})
	if err != nil {
		// Only when acasa-hostd has surely refused. After a lost connection, the
		// account may be the owner's.
		if created && surelyRefused(err) {
			err := s.write(ctx, func(q *store.Queries) error {
				_, err := q.DeleteAccount(ctx, id)
				return err
			})
			if err != nil {
				return "", err
			}
		}
		return "", fromHost(err)
	}
	noteIncomplete(claimed.GetAuditIncomplete())
	if err := s.syncAdminsLocked(ctx, Session{}); err != nil {
		return "", err
	}
	p, err := s.read.GetPassword(ctx, id)
	if err != nil {
		return "", err
	}
	return s.newSession(ctx, id, p.Secret, client)
}

// finish is for changes in two programs. They must not stop in the middle
// because the browser went away.
func finish(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
}

func surelyRefused(err error) bool {
	for _, reason := range []string{"WRONG_PROOF", "ALREADY_CLAIMED", "CREDENTIALS_DAMAGED", "PASSWORD_TOO_SHORT", "PASSWORD_TOO_LONG", "PASSWORD_COMMON"} {
		if hostSays(err, reason) {
			return true
		}
	}
	return false
}

// ownerAccount returns an admin's account that has no password, or a new one.
func (s *Service) ownerAccount(ctx context.Context, shown, key string) (id string, created bool, err error) {
	err = s.write(ctx, func(q *store.Queries) error {
		a, err := q.GetAccountByName(ctx, key)
		if errors.Is(err, sql.ErrNoRows) {
			id, created = rand.Text(), true
			return q.CreateAccount(ctx, store.CreateAccountParams{ID: id, Name: shown, NameKey: key, Role: string(Admin), CreatedAt: s.now().UnixMilli()})
		}
		if err != nil {
			return err
		}
		if Role(a.Role) != Admin {
			return ErrNameTaken
		}
		// The server waits for an owner, so a password here is out of date.
		id = a.ID
		return s.syncAdmin(ctx, q, a.ID, "", "")
	})
	return id, created, err
}

// changeAdminPassword proves the change with the old password.
func (s *Service) changeAdminPassword(ctx context.Context, who Session, oldPassword, newPassword string) error {
	ctx, stop := finish(ctx)
	defer stop()
	s.admins.Lock()
	defer s.admins.Unlock()
	id := who.Account.ID
	err := s.prove(ctx, id, oldPassword, &hostdv1.MakePlanRequest{Action: &hostdv1.MakePlanRequest_ChangePassword{
		ChangePassword: &hostdv1.ChangePassword{AccountId: id, Password: newPassword},
	}})
	if err != nil {
		return err
	}
	return s.syncAdminsLocked(ctx, who)
}

// Prove lets acasa-hostd carry out a plan of another feature, with the password
// that the admin has just typed. Wrong ones are slowed down as for signing in.
func (s *Service) Prove(ctx context.Context, who Session, address, text string, plan *hostdv1.MakePlanRequest) error {
	if _, _, err := s.checkPassword(ctx, who.Account.Name, address, text); err != nil {
		return err
	}
	ctx, stop := finish(ctx)
	defer stop()
	return s.prove(ctx, who.Account.ID, text, plan)
}

func (s *Service) prove(ctx context.Context, account, text string, plan *hostdv1.MakePlanRequest) error {
	p, err := s.host.MakePlan(ctx, plan)
	if err != nil {
		return fromHost(err)
	}
	done, err := s.host.ConfirmPlan(ctx, &hostdv1.ConfirmPlanRequest{
		PlanId: p.GetPlanId(),
		Proof:  &hostdv1.ConfirmPlanRequest_Password{Password: &hostdv1.PasswordProof{AccountId: account, Password: text}},
	})
	if hostSays(err, "WRONG_PROOF") {
		return ErrWrongPassword
	}
	if err != nil {
		return fromHost(err)
	}
	noteIncomplete(done.GetAuditIncomplete())
	return nil
}

// noteIncomplete is not an error: the change is made, and the status of the
// server shows the problem.
func noteIncomplete(incomplete bool) {
	if incomplete {
		slog.Error("a change is made, but its result is missing in the audit log")
	}
}
