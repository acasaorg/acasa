// Package hostd is the part of acasa with root rights. It accepts the requests
// in proto/acasa/hostd/v1, and acts only with proof from an admin.
// docs/architecture/root-boundary.md explains the rules.
package hostd

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"log/slog"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/lists"
	"github.com/acasaorg/acasa/internal/password"
	"github.com/acasaorg/acasa/internal/release"
	"github.com/acasaorg/acasa/internal/updates/appupdate"
)

const (
	planLifetime = 5 * time.Minute
	maxPlans     = 16
	maxWrong     = 5
	lockTime     = time.Minute
	maxRefusals  = 100 // recorded in 24 hours
	maxEntries   = 500
)

const actionClaim = "claim-server"

type details = map[string]string

const detailAccount = "account" // the one that a change is about

// What the audit log says about a change.
const (
	resultStarted = "started"
	resultDone    = "done"
	resultFailed  = "failed"
	resultRefused = "refused"
	resultLocked  = "locked" // refused, and the fifth in a row
)

// Server answers acasad's requests.
type Server struct {
	hostdv1.UnimplementedHostServiceServer

	version  string
	now      func() time.Time
	audit    *auditLog
	stopping chan struct{}
	stopOnce sync.Once

	mu     sync.Mutex // one request at a time, so plans never overlap
	vault  *vault
	watch  chan struct{} // closed when the admins change
	plans  map[string]plan
	wrongs map[string]wrong // by account ID, or strangers

	refusalDay time.Time // when counting refusals began
	refusals   int

	updater       string // the folder of acasa-updater
	updateLock    string // held while it runs
	installLock   string // held by a command that changes the installation or its data
	notedUpdate   string // the ID of the last update that is in the audit log
	missingUpdate string // the ID of one that the audit log surely doesn't have

	dir         string
	lists       *Lists                      // or nil
	releaseKey  ed25519.PublicKey           // who may sign lists of releases, or nil
	startUpdate func(context.Context) error // hands the downloaded archive to "acasa update"
	newestList  *channel.List               // that acasad has shown. An approval always has one
	approved    *approval
	deletions   map[string]deletion // by app ID
	receiving   bool                // somebody sends the archive
	installing  time.Time           // when the update started. Zero when it has ended

	appCfg      AppConfig
	appBusy     map[string]bool      // app IDs with an in-flight Docker/disk operation
	restores    chan struct{}        // an app comes back from a backup. See FinishRestores
	heldApps    []string             // stopped for a backup, before the start of acasa-hostd
	openUpdates []appupdate.Update   // from before the start of acasa-hostd
	uptime      func() time.Duration // of the whole server
	giveUp      time.Duration        // on an app that can't go back. Shorter in a test
}

// plan is one action that waits for proof.
type plan struct {
	action  string
	account string
	expires time.Time
	allowed func(account string) error // asked again just before run
	run     func(provenBy string) error
	about   details // for the audit log
}

// wrong counts the wrong proofs in a row.
type wrong struct {
	count       int
	lockedUntil time.Time
}

// strangers counts all proofs that belong to no admin.
const strangers = ""

// New reads the files in dir. When they are damaged, the server refuses every
// change, but still starts and says what is wrong. Only releaseKey may say which
// versions there are. startUpdate runs once an approved archive is there.
func New(dir, version string, releaseKey ed25519.PublicKey, startUpdate func(context.Context) error) *Server {
	s := &Server{
		version: version, now: time.Now, updater: filepath.Join(filepath.Dir(dir), "updater"), audit: &auditLog{path: filepath.Join(dir, auditFile)}, stopping: make(chan struct{}),
		watch: make(chan struct{}), plans: map[string]plan{}, wrongs: map[string]wrong{}, appBusy: map[string]bool{}, giveUp: giveUpAfter,
		deletions: map[string]deletion{}, uptime: uptime,
		dir: dir, releaseKey: releaseKey, startUpdate: startUpdate, updateLock: release.At("/").Lock, installLock: release.At("/").Alone, restores: make(chan struct{}, 1),
	}
	if err := s.audit.open(); err != nil {
		slog.Error("the audit log can't be written, so nothing can change", "error", err)
	}
	var err error
	s.vault, err = openVault(dir)
	if err != nil {
		slog.Error("the admin credentials are damaged, so nothing that needs proof will run", "error", err)
		e := entry{Time: s.now().UTC(), Version: version, Action: "start", Result: "damaged", Details: details{"problem": err.Error()}}
		if _, err := s.audit.add(e); err != nil {
			slog.Error("this is missing in the audit log", "error", err)
		}
	}
	s.noteUpdate()
	return s
}

// ServerOptions limit the memory of one connection, and say who calls.
func ServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.Creds(SocketCredentials()),
		grpc.MaxRecvMsgSize(1 << 20), // fits signed app catalogues alongside release lists
		grpc.MaxConcurrentStreams(32),
	}
}

// Close ends every WatchAdmins. Otherwise a clean stop would wait for acasad.
func (s *Server) Close() { s.stopOnce.Do(func() { close(s.stopping) }) }

// refuse returns an error with a reason that acasad can turn into a sentence in
// the user's language.
func refuse(code codes.Code, reason, message string) error {
	s, err := status.New(code, message).WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: "acasa-hostd"})
	if err != nil {
		return status.Error(code, message)
	}
	return s.Err()
}

// reasonOf returns the code of an error that refuse has made.
func reasonOf(err error) string {
	for _, d := range status.Convert(err).Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}
	return ""
}

func internal(err error) error {
	return refuse(codes.Internal, "FAILED", err.Error())
}

// GetStatus implements the contract.
func (s *Server) GetStatus(context.Context, *hostdv1.GetStatusRequest) (*hostdv1.GetStatusResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The updater asks before it begins, and later replaces the result of the
	// update before.
	s.noteUpdate()
	return &hostdv1.GetStatusResponse{Version: s.version, SetupState: map[setupState]hostdv1.SetupState{
		damaged: hostdv1.SetupState_SETUP_STATE_DAMAGED,
		waiting: hostdv1.SetupState_SETUP_STATE_WAITING,
		done:    hostdv1.SetupState_SETUP_STATE_DONE,
	}[s.vault.state], AuditLogBroken: s.audit.broken()}, nil
}

// WatchAdmins implements the contract.
func (s *Server) WatchAdmins(_ *hostdv1.WatchAdminsRequest, stream grpc.ServerStreamingServer[hostdv1.WatchAdminsResponse]) error {
	for {
		admins, changed, err := s.admins()
		if err != nil {
			return err
		}
		if err := stream.Send(admins); err != nil {
			return err
		}
		select {
		case <-changed:
		case <-s.stopping:
			return status.Error(codes.Unavailable, "acasa-hostd is stopping")
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
}

// admins returns the list, and a channel that closes when it changes.
func (s *Server) admins() (*hostdv1.WatchAdminsResponse, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vault.state == damaged { // an empty list would look like "no admins"
		return nil, nil, errDamaged()
	}
	res := &hostdv1.WatchAdminsResponse{}
	for id, a := range s.vault.admins {
		res.Admins = append(res.Admins, &hostdv1.Admin{AccountId: id, PasswordHash: a.PasswordHash})
	}
	return res, s.watch, nil
}

func errBadAccount() error {
	return refuse(codes.InvalidArgument, "BAD_ACCOUNT", "this is no account ID")
}

func errWrongProof() error {
	return refuse(codes.PermissionDenied, "WRONG_PROOF", "the proof is wrong")
}

func errDamaged() error {
	return refuse(codes.FailedPrecondition, "CREDENTIALS_DAMAGED", "the admin credentials on the server are damaged")
}

// accountID is what crypto/rand.Text returns. Numbers would be used again after
// an account is deleted, and a new member could then be taken for an old admin.
var accountID = regexp.MustCompile(`^[A-Z2-7]{26}$`)

func hashNew(text string) (string, error) {
	hash, err := password.Hash(text)
	switch {
	case errors.Is(err, password.ErrTooShort):
		return "", refuse(codes.InvalidArgument, "PASSWORD_TOO_SHORT", err.Error())
	case errors.Is(err, password.ErrTooLong):
		return "", refuse(codes.InvalidArgument, "PASSWORD_TOO_LONG", err.Error())
	case errors.Is(err, password.ErrCommon):
		return "", refuse(codes.InvalidArgument, "PASSWORD_COMMON", err.Error())
	case err != nil:
		return "", internal(err)
	}
	return hash, nil
}

// ClaimServer implements the contract.
func (s *Server) ClaimServer(ctx context.Context, req *hostdv1.ClaimServerRequest) (*hostdv1.ClaimServerResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil { // the caller went away while this waited
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	if _, err := s.unlessUpdating(); err != nil {
		return nil, err
	}
	switch s.vault.state {
	case damaged:
		return nil, errDamaged()
	case done:
		return nil, refuse(codes.FailedPrecondition, "ALREADY_CLAIMED", "this server has an owner")
	}
	account := req.GetAccountId()
	// The code is too long to guess, so a wrong one locks nothing. Otherwise
	// anybody on the network could keep the owner out. It comes before the hash,
	// which takes a lot of memory, and before any answer that tells more.
	if !s.vault.checkCode(req.GetSetupCode()) {
		about := details{}
		if accountID.MatchString(account) { // anything else may be megabytes long
			about[detailAccount] = account
		}
		s.recordRefusal(strangers, actionClaim, about)
		return nil, errWrongProof()
	}
	if !accountID.MatchString(account) {
		return nil, errBadAccount()
	}
	hash, err := hashNew(req.GetPassword())
	if err != nil {
		return nil, err
	}
	complete, err := s.recordIfPossible(actionClaim, "setup-code", details{detailAccount: account}, func() error {
		return s.vault.setPassword(account, hash)
	})
	if err != nil {
		return nil, err
	}
	return &hostdv1.ClaimServerResponse{AuditIncomplete: !complete}, nil
}

// ResetAdmins implements the contract.
func (s *Server) ResetAdmins(ctx context.Context, _ *hostdv1.ResetAdminsRequest) (*hostdv1.ResetAdminsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !callerIsUs(ctx) {
		return nil, refuse(codes.PermissionDenied, "NOT_ROOT", "only root on the server may do this")
	}
	if ctx.Err() != nil {
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	journalDamaged, err := s.unlessUpdating()
	if err != nil {
		return nil, err
	}
	var code string
	complete, err := s.recordIfPossible("reset-admins", "root", nil, func() (err error) {
		code, err = s.vault.reset()
		return err
	})
	if err != nil {
		return nil, err
	}
	clear(s.plans)
	clear(s.wrongs)
	clear(s.deletions)
	s.approved = nil
	return &hostdv1.ResetAdminsResponse{SetupCode: code, AuditIncomplete: !complete, UpdateJournalDamaged: journalDamaged}, nil
}

// MakePlan implements the contract.
func (s *Server) MakePlan(ctx context.Context, req *hostdv1.MakePlanRequest) (*hostdv1.MakePlanResponse, error) {
	var versions []byte
	if _, ok := req.GetAction().(*hostdv1.MakePlanRequest_UpdateAcasa); ok && s.hasChannel() {
		var err error // before the lock, because it can take a while
		if versions, err = s.newList(ctx, lists.Versions); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.wantAdmins(); err != nil {
		return nil, err
	}
	for id, p := range s.plans {
		if !s.now().Before(p.expires) {
			delete(s.plans, id)
		}
	}
	if len(s.plans) >= maxPlans {
		return nil, refuse(codes.ResourceExhausted, "TOO_MANY_PLANS", "too many plans wait for proof")
	}
	p, err := s.plan(req, versions)
	if err != nil {
		return nil, err
	}
	p.expires = s.now().Add(planLifetime)
	id := rand.Text()
	s.plans[id] = p
	return &hostdv1.MakePlanResponse{PlanId: id, ExpiresAt: timestamppb.New(p.expires)}, nil
}

func (s *Server) wantAdmins() error {
	switch s.vault.state {
	case done:
		return nil
	case waiting:
		return refuse(codes.FailedPrecondition, "NOT_CLAIMED", "this server has no owner yet")
	default:
		return errDamaged()
	}
}

func (s *Server) plan(req *hostdv1.MakePlanRequest, versions []byte) (plan, error) {
	var p plan
	var newPassword *string
	switch a := req.GetAction().(type) {
	case *hostdv1.MakePlanRequest_AddAdmin:
		p = plan{action: "add-admin", account: a.AddAdmin.GetAccountId(), allowed: s.isNoAdmin}
		newPassword = new(a.AddAdmin.GetPassword())
	case *hostdv1.MakePlanRequest_ChangePassword:
		p = plan{action: "change-password", account: a.ChangePassword.GetAccountId(), allowed: s.isAdmin}
		newPassword = new(a.ChangePassword.GetPassword())
	case *hostdv1.MakePlanRequest_RemoveAdmin:
		p = plan{action: "remove-admin", account: a.RemoveAdmin.GetAccountId(), allowed: s.isNotLastAdmin}
		p.run = func(string) error {
			if err := s.vault.removeAdmin(p.account); err != nil {
				return err
			}
			if s.approved != nil && s.approved.provenBy == p.account {
				s.approved = nil // an update that only they wanted
			}
			maps.DeleteFunc(s.deletions, func(_ string, d deletion) bool { return d.provenBy == p.account })
			return nil
		}
	case *hostdv1.MakePlanRequest_UpdateAcasa:
		return s.planUpdate(a.UpdateAcasa.GetVersion(), versions)
	case *hostdv1.MakePlanRequest_DeleteApp:
		return s.planDeletion(a.DeleteApp)
	default: // also an action that only a newer version knows
		return plan{}, refuse(codes.InvalidArgument, "UNKNOWN_ACTION", "this version doesn't know the action")
	}
	if !accountID.MatchString(p.account) {
		return plan{}, errBadAccount()
	}
	p.about = details{detailAccount: p.account}
	if err := p.allowed(p.account); err != nil {
		return plan{}, err
	}
	if newPassword != nil {
		hash, err := hashNew(*newPassword)
		if err != nil {
			return plan{}, err
		}
		p.run = func(string) error { return s.vault.setPassword(p.account, hash) }
	}
	return p, nil
}

func (s *Server) isAdmin(account string) error {
	if _, ok := s.vault.admins[account]; !ok {
		return refuse(codes.NotFound, "NOT_AN_ADMIN", "this account is no admin")
	}
	return nil
}

func (s *Server) isNoAdmin(account string) error {
	if s.isAdmin(account) == nil {
		return refuse(codes.AlreadyExists, "ALREADY_AN_ADMIN", "this account is an admin already")
	}
	return nil
}

func (s *Server) isNotLastAdmin(account string) error {
	if err := s.isAdmin(account); err != nil {
		return err
	}
	if len(s.vault.admins) == 1 {
		return refuse(codes.FailedPrecondition, "LAST_ADMIN", "the last admin can't be removed")
	}
	return nil
}

// GetPlan implements the contract. It returns the non-secret details of an open
// plan without consuming it, and refuses callers that are not root.
func (s *Server) GetPlan(ctx context.Context, req *hostdv1.GetPlanRequest) (*hostdv1.GetPlanResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !callerIsUs(ctx) {
		return nil, refuse(codes.PermissionDenied, "NOT_ROOT", "only root on the server may do this")
	}
	if ctx.Err() != nil {
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	id := req.GetPlanId()
	if !accountID.MatchString(id) {
		return nil, refuse(codes.NotFound, "PLAN_GONE", "the plan doesn't exist or has expired")
	}
	p, ok := s.plans[id]
	if !ok {
		return nil, refuse(codes.NotFound, "PLAN_GONE", "the plan doesn't exist or has expired")
	}
	if !s.now().Before(p.expires) {
		delete(s.plans, id)
		return nil, refuse(codes.NotFound, "PLAN_GONE", "the plan doesn't exist or has expired")
	}
	about := make(map[string]string, min(len(p.about), maxDetails))
	for _, key := range slices.Sorted(maps.Keys(p.about)) {
		if len(about) < maxDetails {
			about[shorten(key)] = shorten(p.about[key])
		}
	}
	return &hostdv1.GetPlanResponse{
		PlanId:    id,
		Action:    shorten(p.action),
		Details:   about,
		ExpiresAt: timestamppb.New(p.expires),
	}, nil
}

// ConfirmPlan implements the contract.
func (s *Server) ConfirmPlan(ctx context.Context, req *hostdv1.ConfirmPlanRequest) (*hostdv1.ConfirmPlanResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	if err := s.notDuringUpdate(); err != nil {
		return nil, err
	}
	if err := s.wantAdmins(); err != nil {
		return nil, err
	}
	id := req.GetPlanId()
	p, ok := s.plans[id]
	delete(s.plans, id) // one attempt, right or wrong
	if !ok || !s.now().Before(p.expires) {
		return nil, refuse(codes.NotFound, "PLAN_GONE", "the plan doesn't exist or has expired")
	}
	about := maps.Clone(p.about)
	about["plan"] = id
	provenBy, err := s.prove(req, p.action, about)
	if err != nil {
		return nil, err
	}
	if err := p.allowed(p.account); err != nil { // another plan may have run since
		e := entry{Time: s.now().UTC(), Version: s.version, Action: p.action, ProvenBy: provenBy, Details: about, Result: resultRefused}
		if _, err := s.audit.add(e); err != nil {
			slog.Error("a refused plan is missing in the audit log", "error", err)
		}
		return nil, err
	}
	complete, err := s.record(p.action, provenBy, about, func() error { return p.run(provenBy) })
	if err != nil {
		return nil, err
	}
	return &hostdv1.ConfirmPlanResponse{AuditIncomplete: !complete}, nil
}

// prove returns the account whose proof is right.
func (s *Server) prove(req *hostdv1.ConfirmPlanRequest, action string, about details) (string, error) {
	proof, ok := req.GetProof().(*hostdv1.ConfirmPlanRequest_Password)
	if !ok {
		s.recordRefusal(strangers, action, about)
		return "", errWrongProof()
	}
	account := proof.Password.GetAccountId()
	known, ok := s.vault.admins[account]
	if !ok {
		s.recordRefusal(strangers, action, about)
		return "", errWrongProof()
	}
	if s.now().Before(s.wrongs[account].lockedUntil) {
		return "", refuse(codes.ResourceExhausted, "LOCKED", "too many wrong passwords, try again in a minute")
	}
	right, err := password.Check(proof.Password.GetPassword(), known.PasswordHash)
	if err != nil {
		return "", internal(err)
	}
	if !right {
		about["claimed-admin"] = account
		s.recordRefusal(account, action, about)
		return "", errWrongProof()
	}
	delete(s.wrongs, account)
	return account, nil
}

// record runs a change between two entries in the audit log. Nothing runs
// without the first one. It reports whether the second one is there too.
func (s *Server) record(action, provenBy string, about details, run func() error) (complete bool, err error) {
	return s.recordChange(action, provenBy, about, run, false)
}

// recordIfPossible also makes the change when the log can't be written. It is only
// for the way back in: the reset, and the claim with the code that it returns.
func (s *Server) recordIfPossible(action, provenBy string, about details, run func() error) (complete bool, err error) {
	return s.recordChange(action, provenBy, about, run, true)
}

func (s *Server) recordChange(action, provenBy string, about details, run func() error, evenWithoutLog bool) (complete bool, err error) {
	s.noteUpdate()
	e := entry{Time: s.now().UTC(), Version: s.version, Action: action, ProvenBy: provenBy, Details: about, Result: resultStarted}
	number, startErr := s.audit.add(e)
	if startErr != nil {
		slog.Error("the start of a change can't be written to the audit log", "action", action, "error", startErr)
		if !evenWithoutLog {
			return false, internal(startErr)
		}
	}
	runErr := run()
	close(s.watch) // look again, also after an error
	s.watch = make(chan struct{})
	e.Time, e.StartedAs, e.Result = s.now().UTC(), number, resultDone
	if runErr != nil {
		e.Result = resultFailed
	}
	_, err = s.audit.add(e)
	if err != nil {
		slog.Error("the result of a change is missing in the audit log", "action", action, "result", e.Result, "error", err)
	}
	if runErr != nil {
		return false, internal(runErr)
	}
	return startErr == nil && err == nil, nil
}

// recordRefusal counts a wrong proof for an admin or for all strangers. The
// fifth in a row starts a lock of one minute. For strangers it only means that
// nothing is recorded, so that nobody can fill the disk.
func (s *Server) recordRefusal(who, action string, about details) {
	now := s.now()
	w := s.wrongs[who]
	if now.Before(w.lockedUntil) {
		return
	}
	result := resultRefused
	if w.count++; w.count >= maxWrong {
		w = wrong{lockedUntil: now.Add(lockTime)}
		result = resultLocked
	}
	s.wrongs[who] = w

	if !now.Before(s.refusalDay.Add(24 * time.Hour)) {
		s.refusalDay, s.refusals = now, 0
	}
	if s.refusals++; s.refusals > maxRefusals {
		return
	}
	if s.refusals == maxRefusals {
		about["more"] = "further refusals in the next 24 hours are not recorded"
	}
	if _, err := s.audit.add(entry{Time: now.UTC(), Version: s.version, Action: action, Result: result, Details: about}); err != nil {
		slog.Error("a refused proof is missing in the audit log", "error", err)
	}
}

// ListAuditEntries implements the contract.
func (s *Server) ListAuditEntries(_ context.Context, req *hostdv1.ListAuditEntriesRequest) (*hostdv1.ListAuditEntriesResponse, error) {
	s.mu.Lock()
	s.noteUpdate()
	s.mu.Unlock()
	limit := int(req.GetLimit())
	if limit <= 0 || limit > maxEntries {
		limit = maxEntries
	}
	entries, broken, err := s.audit.list(req.GetAfter(), req.GetBefore(), limit)
	if err != nil {
		return nil, internal(err)
	}
	return &hostdv1.ListAuditEntriesResponse{
		Entries: toWire(entries), DamagedLines: int32(min(broken, 1<<30)), //nolint:gosec // limited
	}, nil
}

// A page of the log has to fit into one answer of 4 MB, whatever stands in it.
const (
	maxText    = 256 // bytes. Only the message of an error is ever longer
	maxDetails = 10
)

func shorten(text string) string {
	if len(text) <= maxText {
		return text
	}
	return strings.ToValidUTF8(text[:maxText], "") + "…"
}

func toWire(entries []entry) []*hostdv1.AuditEntry {
	out := make([]*hostdv1.AuditEntry, len(entries))
	for i, e := range entries {
		about := map[string]string{}
		for _, key := range slices.Sorted(maps.Keys(e.Details)) {
			if len(about) < maxDetails {
				about[shorten(key)] = shorten(e.Details[key])
			}
		}
		out[i] = &hostdv1.AuditEntry{
			Number: e.Number, Time: timestamppb.New(e.Time), Version: shorten(e.Version), StartedAs: e.StartedAs,
			Action: shorten(e.Action), Result: shorten(e.Result), ProvenBy: shorten(e.ProvenBy), Details: about,
		}
	}
	return out
}

// WatchAuditEntries implements the contract.
func (s *Server) WatchAuditEntries(_ *hostdv1.WatchAuditEntriesRequest, stream grpc.ServerStreamingServer[hostdv1.WatchAuditEntriesResponse]) error {
	last, added, err := s.audit.newest()
	if err != nil {
		return internal(err)
	}
	if err := stream.Send(&hostdv1.WatchAuditEntriesResponse{}); err != nil {
		return err
	}
	for full := false; ; {
		if !full {
			select {
			case <-added:
			case <-s.stopping:
				return status.Error(codes.Unavailable, "acasa-hostd is stopping")
			case <-stream.Context().Done():
				return stream.Context().Err()
			}
		}
		// The channel comes before the list, so nothing falls in between.
		if _, added, err = s.audit.newest(); err != nil {
			return internal(err)
		}
		entries, _, err := s.audit.list(last, 0, maxEntries)
		if err != nil {
			return internal(err)
		}
		full = len(entries) == maxEntries
		if len(entries) == 0 {
			continue
		}
		last = entries[len(entries)-1].Number
		if err := stream.Send(&hostdv1.WatchAuditEntriesResponse{Entries: toWire(entries)}); err != nil {
			return err
		}
	}
}
