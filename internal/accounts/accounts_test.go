package accounts

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/accounts/store"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/password"
	"github.com/acasaorg/acasa/internal/service"
)

const (
	home  = "192.168.1.20"
	phone = "test browser"
)

// Random, because the check for leaked secrets reads the tests too.
var anaPassword, ionPassword, otherPassword = rand.Text(), rand.Text(), rand.Text()

// server is acasad's part with a real acasa-hostd beside it.
type server struct {
	*Service
	t       *testing.T
	hostDir string
	host    hostdv1.HostServiceClient
	stop    func() // stops acasa-hostd
	code    string
	path    string

	mu    sync.Mutex
	clock time.Time
}

func (s *server) pass(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clock = s.clock.Add(d)
}

func fresh(t *testing.T) *server {
	t.Helper()
	s := &server{t: t, hostDir: t.TempDir(), path: filepath.Join(t.TempDir(), "acasa.db"), clock: time.Now()}
	code, err := hostd.CreateSetupCode(s.hostDir)
	s.ok(err)
	s.code = code
	s.startHost()
	s.startAcasad()
	return s
}

func (s *server) startHost() {
	s.t.Helper()
	h := hostd.New(s.hostDir, "1.0.0", nil, nil)
	socket := filepath.Join(s.t.TempDir(), "s.sock")
	ln, err := service.ListenUnix(s.t.Context(), socket, 0o660)
	s.ok(err)
	srv := grpc.NewServer(hostd.ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, h)
	go func() { _ = srv.Serve(ln) }()
	conn, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	s.ok(err)
	s.stop = srv.Stop
	s.t.Cleanup(func() { _ = conn.Close(); srv.Stop() })
	s.host = hostdv1.NewHostServiceClient(conn)
}

func (s *server) startAcasad() {
	s.t.Helper()
	d, err := database.Open(s.t.Context(), s.path, db.Migrations())
	s.ok(err)
	s.t.Cleanup(func() { _ = d.Close() })
	s.Service = New(d, s.host)
	s.now = func() time.Time { s.mu.Lock(); defer s.mu.Unlock(); return s.clock }
}

// claimed is a server whose owner is Ana.
func claimed(t *testing.T) *server {
	t.Helper()
	s := fresh(t)
	_, err := s.Claim(t.Context(), s.code, "Ana", anaPassword, phone)
	s.ok(err)
	return s
}

func (s *server) ok(err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) want(want, got error) {
	s.t.Helper()
	if !errors.Is(got, want) {
		s.t.Errorf("got %v, want %v", got, want)
	}
}

func (s *server) signIn(name, password string) error {
	_, err := s.SignIn(s.t.Context(), name, home, password, phone)
	return err
}

func (s *server) session(name, password string) (string, Session) {
	s.t.Helper()
	token, err := s.SignIn(s.t.Context(), name, home, password, phone)
	s.ok(err)
	session, err := s.Authenticate(s.t.Context(), token)
	s.ok(err)
	return token, session
}

func (s *server) names() string {
	s.t.Helper()
	list, err := s.List(s.t.Context())
	s.ok(err)
	var names []string
	for _, a := range list {
		names = append(names, a.Name+":"+string(a.Role))
	}
	return strings.Join(names, " ")
}

func (s *server) member(name string) Account {
	s.t.Helper()
	a, err := s.CreateMember(s.t.Context(), name, home, ionPassword)
	s.ok(err)
	return a
}

func (s *server) reset() {
	s.t.Helper()
	res, err := s.host.ResetAdmins(s.t.Context(), &hostdv1.ResetAdminsRequest{})
	s.ok(err)
	s.code = res.GetSetupCode()
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 500 {
		if done() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(what)
}

func TestClaim(t *testing.T) {
	s := fresh(t)
	ctx := t.Context()
	claim := func(code, name, password string) error {
		_, err := s.Claim(ctx, code, name, password, phone)
		return err
	}
	s.want(ErrWrongCode, claim("AAAA-AAAA-AAAA", "Eve", otherPassword))
	s.want(ErrBadName, claim(s.code, " ", anaPassword))
	s.want(ErrPasswordTooShort, claim(s.code, "Ana", "short"))
	s.want(ErrPasswordCommon, claim(s.code, "Ana", "password1234"))
	if got := s.names(); got != "" {
		t.Errorf("a refused claim left accounts behind: %s", got)
	}
	if state, err := s.SetupState(ctx); err != nil || state != Waiting {
		t.Errorf("got %v, %v", state, err)
	}

	token, err := s.Claim(ctx, s.code, "Ana", anaPassword, phone)
	s.ok(err)
	session, err := s.Authenticate(ctx, token)
	s.ok(err)
	if session.Account.Name != "Ana" || session.Account.Role != Admin || session.Account.MustChangePassword {
		t.Errorf("signed in as %+v", session.Account)
	}
	if state, err := s.SetupState(ctx); err != nil || state != Ready {
		t.Errorf("got %v, %v", state, err)
	}
	s.want(ErrClaimed, claim(s.code, "Eve", otherPassword))
	s.want(nil, s.signIn("ana", anaPassword))
	if got := s.names(); got != "Ana:admin" {
		t.Error(got)
	}
}

// A stranger who tries the owner's name must not take the account away.
func TestStrangersDuringTheClaim(t *testing.T) {
	s := fresh(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, err := s.Claim(t.Context(), "AAAA-AAAA-AAAA", "Ana", otherPassword, phone)
			if !errors.Is(err, ErrWrongCode) && !errors.Is(err, ErrClaimed) {
				t.Errorf("got %v", err)
			}
		})
	}
	wg.Go(func() {
		_, err := s.Claim(t.Context(), s.code, "Ana", anaPassword, phone)
		s.want(nil, err)
	})
	wg.Wait()
	s.want(nil, s.signIn("Ana", anaPassword))
	if got := s.names(); got != "Ana:admin" {
		t.Error(got)
	}
}

func TestACrashInTheMiddleOfTheClaim(t *testing.T) {
	t.Run("before acasa-hostd knows", func(t *testing.T) {
		s := fresh(t)
		_, _, err := s.ownerAccount(t.Context(), "Ana", "ana")
		s.ok(err)
		s.startAcasad()
		s.want(ErrWrongPassword, s.signIn("Ana", anaPassword))
		_, err = s.Claim(t.Context(), s.code, "ana", anaPassword, phone)
		s.want(nil, err)
		s.want(nil, s.signIn("Ana", anaPassword))
	})
	t.Run("after acasa-hostd knows", func(t *testing.T) {
		s := fresh(t)
		id, _, err := s.ownerAccount(t.Context(), "Ana", "ana")
		s.ok(err)
		_, err = s.host.ClaimServer(t.Context(), &hostdv1.ClaimServerRequest{SetupCode: s.code, AccountId: id, Password: anaPassword})
		s.ok(err)
		s.startAcasad()
		s.want(ErrWrongPassword, s.signIn("Ana", anaPassword))
		s.ok(s.syncAdmins(t.Context()))
		s.want(nil, s.signIn("Ana", anaPassword))
	})
}

func TestResetSignsOldAdminsOut(t *testing.T) {
	s := claimed(t)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.FollowAdmins(ctx); close(done) }()
	defer func() { stop(); <-done }()

	s.member("Ion")
	ionToken, _ := s.session("Ion", ionPassword)
	token, before := s.session("Ana", anaPassword)
	s.reset()
	eventually(t, "the old admin is still signed in", func() bool {
		_, err := s.Authenticate(ctx, token)
		return errors.Is(err, ErrSignedOut)
	})
	s.want(ErrWrongPassword, s.signIn("Ana", anaPassword))
	_, err := s.Authenticate(ctx, ionToken)
	s.want(nil, err)

	_, err = s.Claim(ctx, "AAAA-AAAA-AAAA", "Ion", otherPassword, phone)
	s.want(ErrWrongCode, err) // doesn't tell a stranger that there is an Ion
	_, err = s.Claim(ctx, s.code, "Ion", otherPassword, phone)
	s.want(ErrNameTaken, err)
	_, err = s.Claim(ctx, s.code, "Ana", otherPassword, phone)
	s.ok(err)
	if _, after := s.session("Ana", otherPassword); after.Account.ID != before.Account.ID {
		t.Error("the owner lost their account")
	}
	if got := s.names(); got != "Ana:admin Ion:member" {
		t.Error(got)
	}
}

// The table in docs/design/2026-12-24-accounts-and-sign-in.md.
func TestAcasaHostdIsRight(t *testing.T) {
	t.Run("another hash", func(t *testing.T) {
		s := claimed(t)
		token, who := s.session("Ana", anaPassword)
		s.ok(s.write(t.Context(), func(q *store.Queries) error {
			return q.SetPasswordHash(t.Context(), store.SetPasswordHashParams{AccountID: who.Account.ID, Secret: "old"})
		}))
		s.ok(s.syncAdmins(t.Context()))
		s.want(nil, s.signIn("Ana", anaPassword))
		_, err := s.Authenticate(t.Context(), token)
		s.want(ErrSignedOut, err)
	})
	t.Run("the same hash", func(t *testing.T) {
		s := claimed(t)
		token, _ := s.session("Ana", anaPassword)
		s.ok(s.syncAdmins(t.Context()))
		_, err := s.Authenticate(t.Context(), token)
		s.want(nil, err)
	})
	t.Run("an admin that is a member here, or unknown", func(t *testing.T) {
		s := claimed(t)
		ion := s.member("Ion")
		for _, id := range []string{ion.ID, rand.Text()} {
			p, err := s.host.MakePlan(t.Context(), &hostdv1.MakePlanRequest{Action: &hostdv1.MakePlanRequest_AddAdmin{
				AddAdmin: &hostdv1.AddAdmin{AccountId: id, Password: otherPassword},
			}})
			s.ok(err)
			_, who := s.session("Ana", anaPassword)
			_, err = s.host.ConfirmPlan(t.Context(), &hostdv1.ConfirmPlanRequest{PlanId: p.GetPlanId(), Proof: &hostdv1.ConfirmPlanRequest_Password{
				Password: &hostdv1.PasswordProof{AccountId: who.Account.ID, Password: anaPassword},
			}})
			s.ok(err)
		}
		s.ok(s.syncAdmins(t.Context()))
		if got := s.names(); got != "Ana:admin Ion:member" {
			t.Error(got)
		}
		s.want(nil, s.signIn("Ion", ionPassword))
		s.want(ErrWrongPassword, s.signIn("Ion", otherPassword))
	})
	t.Run("damaged or not reachable", func(t *testing.T) {
		s := claimed(t)
		token, _ := s.session("Ana", anaPassword)
		s.stop()
		s.want(ErrHostDown, s.syncAdmins(t.Context()))
		_, err := s.SetupState(t.Context())
		s.want(ErrHostDown, err)

		s.ok(os.RemoveAll(filepath.Join(s.hostDir, "state")))
		s.startHost()
		s.startAcasad()
		s.want(ErrDamaged, s.syncAdmins(t.Context()))
		_, err = s.Claim(t.Context(), s.code, "Eve", otherPassword, phone)
		s.want(ErrDamaged, err)
		_, err = s.Authenticate(t.Context(), token)
		s.want(nil, err)
		s.want(nil, s.signIn("Ana", anaPassword))
	})
}

func TestMembers(t *testing.T) {
	s := claimed(t)
	ctx := t.Context()
	ion := s.member("Ion")
	if !ion.MustChangePassword || ion.Role != Member {
		t.Errorf("got %+v", ion)
	}
	for _, name := range []string{"ion", " ION ", "ana"} {
		_, err := s.CreateMember(ctx, name, home, otherPassword)
		s.want(ErrNameTaken, err)
	}
	for _, name := range []string{"", "a\nb", "a\u200bb", strings.Repeat("x", 65), "\xff"} {
		_, err := s.CreateMember(ctx, name, home, otherPassword)
		s.want(ErrBadName, err)
	}

	token, session := s.session("Ion", ionPassword)
	other, _ := s.session("Ion", ionPassword)
	s.want(ErrWrongPassword, s.ChangePassword(ctx, session, home, anaPassword, otherPassword))
	s.want(ErrSamePassword, s.ChangePassword(ctx, session, home, ionPassword, ionPassword))
	s.want(nil, s.ChangePassword(ctx, session, home, ionPassword, otherPassword))
	s.want(ErrWrongPassword, s.signIn("Ion", ionPassword))
	if again, err := s.Authenticate(ctx, token); err != nil || again.Account.MustChangePassword {
		t.Errorf("got %+v, %v", again, err)
	}
	_, err := s.Authenticate(ctx, other)
	s.want(ErrSignedOut, err)

	s.want(nil, s.Rename(ctx, ion.ID, "Ionuț"))
	s.want(nil, s.Rename(ctx, ion.ID, "ionuț"))
	s.want(ErrNameTaken, s.Rename(ctx, ion.ID, "Ana"))
	s.want(ErrNotFound, s.Rename(ctx, rand.Text(), "Dan"))
	s.want(nil, s.signIn("IONUȚ", otherPassword))

	s.want(nil, s.SetFirstPassword(ctx, ion.ID, home, ionPassword))
	_, err = s.Authenticate(ctx, token)
	s.want(ErrSignedOut, err)
	token, session = s.session("ionuț", ionPassword)
	if !session.Account.MustChangePassword {
		t.Error("the member keeps the password that the admin chose")
	}

	s.want(nil, s.DeleteMember(ctx, ion.ID))
	s.want(ErrNotFound, s.DeleteMember(ctx, ion.ID))
	_, err = s.Authenticate(ctx, token)
	s.want(ErrSignedOut, err)
	s.want(ErrWrongPassword, s.signIn("ionuț", ionPassword))
}

func TestAdminsNeedAcasaHostd(t *testing.T) {
	s := claimed(t)
	ctx := t.Context()
	token, ana := s.session("Ana", anaPassword)
	other, _ := s.session("Ana", anaPassword)
	s.want(ErrIsAdmin, s.SetFirstPassword(ctx, ana.Account.ID, home, otherPassword))
	s.want(ErrIsAdmin, s.DeleteMember(ctx, ana.Account.ID))

	s.want(ErrPasswordTooShort, s.ChangePassword(ctx, ana, home, anaPassword, "short"))
	s.want(nil, s.ChangePassword(ctx, ana, home, anaPassword, otherPassword))
	_, err := s.Authenticate(ctx, token)
	s.want(nil, err)
	_, err = s.Authenticate(ctx, other)
	s.want(ErrSignedOut, err)
	s.want(ErrWrongPassword, s.signIn("Ana", anaPassword))
	s.want(nil, s.signIn("Ana", otherPassword))

	s.stop()
	s.want(ErrHostDown, s.ChangePassword(ctx, ana, home, otherPassword, anaPassword))
	s.want(nil, s.signIn("Ana", otherPassword))
}

func TestSessions(t *testing.T) {
	s := claimed(t)
	ctx := t.Context()
	s.member("Ion")
	token, ana := s.session("Ana", anaPassword)
	_, ion := s.session("Ion", ionPassword)

	for _, wrong := range []string{"", token[1:], ana.ID, strings.ToLower(token)} {
		_, err := s.Authenticate(ctx, wrong)
		s.want(ErrSignedOut, err)
	}
	s.want(ErrNotFound, s.EndSession(ctx, ion.Account, ana.ID)) // somebody else's
	list, err := s.Sessions(ctx, ana.Account)
	s.ok(err)
	if len(list) != 2 { // the claim made one too
		t.Errorf("%d sessions, want 2", len(list))
	}

	s.pass(SessionLifetime - time.Minute)
	_, err = s.Authenticate(ctx, token) // starts the time again
	s.want(nil, err)
	s.pass(SessionLifetime - time.Minute)
	_, err = s.Authenticate(ctx, token)
	s.want(nil, err)
	s.pass(SessionLifetime)
	_, err = s.Authenticate(ctx, token)
	s.want(ErrSignedOut, err)

	token, ana = s.session("Ana", anaPassword)
	if list, _ = s.Sessions(ctx, ana.Account); len(list) != 1 {
		t.Errorf("%d sessions, want only the new one", len(list))
	}
	s.want(nil, s.EndSession(ctx, ana.Account, ana.ID))
	_, err = s.Authenticate(ctx, token)
	s.want(ErrSignedOut, err)
}

func TestTheDatabaseHoldsNoTokenAndNoPassword(t *testing.T) {
	s := claimed(t)
	token, _ := s.session("Ana", anaPassword)
	for _, name := range []string{s.path, s.path + "-wal"} {
		raw, err := os.ReadFile(name)
		s.ok(err)
		if bytes.Contains(raw, []byte(token)) || bytes.Contains(raw, []byte(anaPassword)) {
			t.Errorf("%s holds a secret", filepath.Base(name))
		}
	}
}

func TestWrongPasswordsWait(t *testing.T) {
	s := claimed(t)
	s.member("Ion")
	from := func(address, name, password string) error {
		_, err := s.SignIn(t.Context(), name, address, password, phone)
		return err
	}
	wait := func(err error) time.Duration {
		var e *Error
		if errors.As(err, &e) {
			return e.Wait
		}
		return 0
	}
	const stranger, sameHome = "2001:db8:1:2::1", "2001:db8:1:2:ffff::9"
	for _, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute} {
		for wait(from(stranger, "Ana", otherPassword)) == 0 {
			continue
		}
		err := from(stranger, "ANA", anaPassword) // also with the right one
		s.want(ErrWait, err)
		if got := wait(err).Round(time.Second); got != want {
			t.Errorf("wait %v, want %v", got, want)
		}
		s.want(nil, from(sameHome, "Ana", anaPassword))
		s.want(nil, from(stranger, "Ion", ionPassword))
		s.pass(want)
	}
	s.want(nil, from(stranger, "Ana", anaPassword))
	s.want(ErrWrongPassword, from(stranger, "Ana", otherPassword)) // counts from the beginning again
	s.want(nil, from(stranger, "Ana", anaPassword))
}

func TestUnknownNamesLookLikeWrongPasswords(t *testing.T) {
	s := claimed(t)
	took := map[string][]time.Duration{}
	for i := range 5 {
		// In turns, because the computer can become slower in the middle.
		for _, name := range []string{"Ana", "Nobody"} {
			start := time.Now()
			_, err := s.SignIn(t.Context(), name, fmt.Sprintf("10.0.0.%d", i), otherPassword, phone)
			s.want(ErrWrongPassword, err)
			took[name] = append(took[name], time.Since(start))
		}
	}
	middle := func(name string) time.Duration {
		slices.Sort(took[name])
		return took[name][len(took[name])/2]
	}
	known, unknown := middle("Ana"), middle("Nobody")
	if unknown < known/2 || known < unknown/2 {
		t.Errorf("a known name takes %v, an unknown one %v", known, unknown)
	}
}

func TestTheCountersAreLimited(t *testing.T) {
	now := time.Now()
	g := newGuard(func() time.Time { return now })
	for i := range maxCounters + 500 {
		g.wrong(home, fmt.Sprint(i))
	}
	if len(g.counters) > maxCounters {
		t.Errorf("%d counters", len(g.counters))
	}
}

func TestPasswordsAreCheckedTwoAtATime(t *testing.T) {
	g := newGuard(time.Now)
	var leave []func()
	for range checksAtOnce {
		release, err := g.enter(t.Context(), home)
		if err != nil {
			t.Fatal(err)
		}
		leave = append(leave, release)
	}
	if _, err := g.enter(t.Context(), home); !errors.Is(err, ErrBusy) {
		t.Errorf("one address fills the line: %v", err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer stop()
	if _, err := g.enter(ctx, "10.0.0.1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
	for _, release := range leave {
		release()
	}
	if len(g.checking) != 0 {
		t.Errorf("still counted: %v", g.checking)
	}
}

func TestLongClientNames(t *testing.T) {
	if got := cleanClient(strings.Repeat("ș", 200) + "\xff"); len(got) > maxClient || !strings.HasPrefix(got, "ș") {
		t.Errorf("got %d bytes", len(got))
	}
}

func TestASessionEndsAfterAYear(t *testing.T) {
	s := claimed(t)
	token, _ := s.session("Ana", anaPassword)
	for range 18 { // used every 20 days
		s.pass(20 * 24 * time.Hour)
		_, err := s.Authenticate(t.Context(), token)
		s.want(nil, err)
	}
	s.pass(5 * 24 * time.Hour)
	_, err := s.Authenticate(t.Context(), token)
	s.want(ErrSignedOut, err)
}

func TestFirstPasswordsExpire(t *testing.T) {
	s := claimed(t)
	ion := s.member("Ion")
	s.pass(firstPasswordLifetime)
	s.want(ErrPasswordExpired, s.signIn("Ion", ionPassword))
	s.want(ErrWrongPassword, s.signIn("Ion", otherPassword)) // says nothing about it
	s.want(nil, s.SetFirstPassword(t.Context(), ion.ID, home, ionPassword))
	_, session := s.session("Ion", ionPassword)
	s.want(nil, s.ChangePassword(t.Context(), session, home, ionPassword, otherPassword))
	s.pass(firstPasswordLifetime)
	s.want(nil, s.signIn("Ion", otherPassword))
}

func TestAPasswordThatChangedDuringTheCheck(t *testing.T) {
	s := claimed(t)
	ion := s.member("Ion")
	account, hash, err := s.checkPassword(t.Context(), "Ion", home, ionPassword)
	s.ok(err)
	s.ok(s.SetFirstPassword(t.Context(), ion.ID, home, otherPassword))
	_, err = s.newSession(t.Context(), account, hash, phone)
	s.want(ErrWrongPassword, err)
}

func TestOldRomanianLettersInNames(t *testing.T) {
	s := claimed(t)
	s.member("\u0218tefan") // with a comma below
	s.want(nil, s.signIn("\u015ftefan", ionPassword))
	_, err := s.CreateMember(t.Context(), "\u015etefan", home, otherPassword)
	s.want(ErrNameTaken, err)
}

func TestAFullDiskKeepsNobodyOut(t *testing.T) {
	s := claimed(t)
	token, _ := s.session("Ana", anaPassword)
	s.pass(2 * touchEvery)
	release, blocked := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { // nobody else can write now
		_ = s.write(t.Context(), func(*store.Queries) error { close(blocked); <-release; return nil })
	})
	<-blocked
	_, err := s.Authenticate(t.Context(), token)
	s.want(nil, err)
	close(release)
	wg.Wait()
}

// strangeHost lets a test decide how acasa-hostd answers a claim.
type strangeHost struct {
	hostdv1.HostServiceClient
	claim func(context.Context, *hostdv1.ClaimServerRequest) (*hostdv1.ClaimServerResponse, error)
}

func (h strangeHost) ClaimServer(ctx context.Context, in *hostdv1.ClaimServerRequest, _ ...grpc.CallOption) (*hostdv1.ClaimServerResponse, error) {
	return h.claim(ctx, in)
}

func TestARefusedClaimKeepsOldAccounts(t *testing.T) {
	s := claimed(t)
	before, err := s.List(t.Context())
	s.ok(err)
	s.reset()
	_, err = s.Claim(t.Context(), s.code, "Ana", "short", phone)
	s.want(ErrPasswordTooShort, err)
	after, err := s.List(t.Context())
	s.ok(err)
	if len(after) != 1 || after[0].ID != before[0].ID {
		t.Errorf("got %v, want %v", after, before)
	}
	_, err = s.Claim(t.Context(), s.code, "Maria", "short", phone) // but nothing stays of a new one
	s.want(ErrPasswordTooShort, err)
	if s.names() != "Ana:admin" {
		t.Errorf("got %s", s.names())
	}
}

// The answer got lost, and nobody knows whether Ana is the owner.
func TestAnUnclearClaimKeepsTheAccount(t *testing.T) {
	s := fresh(t)
	host := s.Service.host
	s.Service.host = strangeHost{host, func(ctx context.Context, in *hostdv1.ClaimServerRequest) (*hostdv1.ClaimServerResponse, error) {
		res, err := host.ClaimServer(ctx, in)
		if err == nil {
			return nil, status.Error(codes.Unavailable, "the connection broke")
		}
		return res, err
	}}
	_, err := s.Claim(t.Context(), s.code, "Ana", anaPassword, phone)
	s.want(ErrHostDown, err)
	s.Service.host = host
	s.ok(s.syncAdmins(t.Context()))
	s.ok(s.signIn("Ana", anaPassword))
}

// Two setups at once must not make two owners' accounts, also when a browser
// goes away in the middle.
func TestSetupsOneAfterTheOther(t *testing.T) {
	s := fresh(t)
	host := s.Service.host
	ctx, leave := context.WithCancel(t.Context())
	var inside, most atomic.Int32
	s.Service.host = strangeHost{host, func(ctx context.Context, in *hostdv1.ClaimServerRequest) (*hostdv1.ClaimServerResponse, error) {
		most.Store(max(most.Load(), inside.Add(1)))
		defer inside.Add(-1)
		leave()
		time.Sleep(20 * time.Millisecond)
		return host.ClaimServer(ctx, in)
	}}
	var wg sync.WaitGroup
	var worked atomic.Int32
	for _, name := range []string{"Ana", "Maria", "Ion"} {
		wg.Go(func() {
			if _, err := s.Claim(ctx, s.code, name, anaPassword, phone); err == nil {
				worked.Add(1)
			}
		})
	}
	wg.Wait()
	if most.Load() != 1 || worked.Load() != 1 || strings.Contains(s.names(), " ") {
		t.Errorf("%d at once, %d worked, accounts: %s", most.Load(), worked.Load(), s.names())
	}
}

func TestTheLastUseIsWrittenOnceAnHour(t *testing.T) {
	s := claimed(t)
	token, first := s.session("Ana", anaPassword)
	seen := func() time.Time {
		t.Helper()
		_, err := s.Authenticate(t.Context(), token)
		s.ok(err)
		list, err := s.Sessions(t.Context(), first.Account)
		s.ok(err)
		for _, x := range list {
			if x.ID == first.ID {
				return x.LastUsedAt
			}
		}
		t.Fatal("the session is gone")
		return time.Time{}
	}
	start := seen()
	s.pass(30 * time.Minute)
	if got := seen(); !got.Equal(start) {
		t.Errorf("written after half an hour: %v", got)
	}
	s.pass(40 * time.Minute)
	if got := seen(); !got.After(start.Add(time.Hour)) {
		t.Errorf("not written after an hour: %v", got)
	}
}

func TestAnAdminResetsAPasswordDuringItsChange(t *testing.T) {
	s := claimed(t)
	ion := s.member("Ion")
	_, session := s.session("Ion", ionPassword)
	mine, byAdmin := rand.Text(), rand.Text()
	hash, err := password.Hash(byAdmin)
	s.ok(err)
	var wg sync.WaitGroup
	s.ok(s.write(t.Context(), func(q *store.Queries) error {
		wg.Go(func() { s.want(ErrWrongPassword, s.ChangePassword(t.Context(), session, home, ionPassword, mine)) })
		time.Sleep(300 * time.Millisecond) // now it waits for this change to end
		return setPassword(t.Context(), q, ion.ID, hash, "", s.now())
	}))
	wg.Wait()
	s.want(ErrWrongPassword, s.signIn("Ion", mine))
	s.want(nil, s.signIn("Ion", byAdmin))
}
