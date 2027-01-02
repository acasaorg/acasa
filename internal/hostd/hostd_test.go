package hostd

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	mathrand "math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/channel/testsign"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/service"
)

// Random, because the check for leaked secrets reads the tests too.
var (
	ana, ion, eve                         = rand.Text(), rand.Text(), rand.Text()
	anaPassword, ionPassword, evePassword = rand.Text(), rand.Text(), rand.Text()
)

// host is an acasa-hostd that answers on a real socket.
type host struct {
	t      *testing.T
	dir    string
	server *Server
	client hostdv1.HostServiceClient
	clock  time.Time

	updates    int // how many have started
	startFails error
}

func start(t *testing.T, dir string) *host {
	t.Helper()
	h := &host{t: t, dir: dir, clock: time.Now()}
	server := New(dir, "v1.0.0", testsign.Offline().Public().(ed25519.PublicKey), func(context.Context) error {
		h.updates++
		return h.startFails
	})
	h.server = server
	server.now = func() time.Time { return h.clock }
	server.ConfigureLists(&Lists{Folder: t.TempDir()})

	socket := filepath.Join(t.TempDir(), "s.sock")
	ln, err := service.ListenUnix(t.Context(), socket, 0o660)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, server)
	go func() { _ = srv.Serve(ln) }()
	conn, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(); srv.Stop(); server.Close() })
	h.client = hostdv1.NewHostServiceClient(conn)
	return h
}

// fresh is a server before setup.
func fresh(t *testing.T) (h *host, code string) {
	t.Helper()
	dir := t.TempDir()
	code, err := CreateSetupCode(dir)
	if err != nil {
		t.Fatal(err)
	}
	return start(t, dir), code
}

// claimed is a server whose admin is ana.
func claimed(t *testing.T) *host {
	t.Helper()
	h, code := fresh(t)
	h.want("", h.claim(code, ana, anaPassword))
	return h
}

// again is the same server after a restart.
func (h *host) again() *host {
	h.t.Helper()
	return start(h.t, h.dir)
}

func (h *host) claim(code, account, password string) error {
	_, err := h.client.ClaimServer(h.t.Context(), &hostdv1.ClaimServerRequest{SetupCode: code, AccountId: account, Password: password})
	return err
}

func addAdmin(account, password string) *hostdv1.MakePlanRequest {
	return &hostdv1.MakePlanRequest{Action: &hostdv1.MakePlanRequest_AddAdmin{
		AddAdmin: &hostdv1.AddAdmin{AccountId: account, Password: password},
	}}
}

func changePassword(account, password string) *hostdv1.MakePlanRequest {
	return &hostdv1.MakePlanRequest{Action: &hostdv1.MakePlanRequest_ChangePassword{
		ChangePassword: &hostdv1.ChangePassword{AccountId: account, Password: password},
	}}
}

func removeAdmin(account string) *hostdv1.MakePlanRequest {
	return &hostdv1.MakePlanRequest{Action: &hostdv1.MakePlanRequest_RemoveAdmin{
		RemoveAdmin: &hostdv1.RemoveAdmin{AccountId: account},
	}}
}

func withPassword(account, password string) *hostdv1.ConfirmPlanRequest {
	return &hostdv1.ConfirmPlanRequest{Proof: &hostdv1.ConfirmPlanRequest_Password{
		Password: &hostdv1.PasswordProof{AccountId: account, Password: password},
	}}
}

func (h *host) makePlan(req *hostdv1.MakePlanRequest) (string, error) {
	res, err := h.client.MakePlan(h.t.Context(), req)
	return res.GetPlanId(), err
}

func (h *host) plan(req *hostdv1.MakePlanRequest) string {
	h.t.Helper()
	id, err := h.makePlan(req)
	h.want("", err)
	return id
}

func (h *host) confirm(plan string, proof *hostdv1.ConfirmPlanRequest) error {
	proof.PlanId = plan
	_, err := h.client.ConfirmPlan(h.t.Context(), proof)
	return err
}

func reason(err error) string {
	if err == nil {
		return ""
	}
	for _, d := range status.Convert(err).Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}
	return err.Error()
}

func (h *host) want(want string, err error) {
	h.t.Helper()
	if got := reason(err); got != want {
		h.t.Errorf("got %q, want %q", got, want)
	}
}

func (h *host) wantState(want hostdv1.SetupState) {
	h.t.Helper()
	res, err := h.client.GetStatus(h.t.Context(), &hostdv1.GetStatusRequest{})
	h.want("", err)
	if res.GetSetupState() != want {
		h.t.Errorf("state is %v, want %v", res.GetSetupState(), want)
	}
}

// works reports whether the password proves something.
func (h *host) works(account, password string) bool {
	h.t.Helper()
	return h.confirm(h.plan(addAdmin(rand.Text(), rand.Text())), withPassword(account, password)) == nil
}

func (h *host) log() (lines []string) {
	h.t.Helper()
	res, err := h.client.ListAuditEntries(h.t.Context(), &hostdv1.ListAuditEntriesRequest{})
	h.want("", err)
	names := strings.NewReplacer(ana, "ana", ion, "ion", eve, "eve")
	for _, e := range res.GetEntries() {
		lines = append(lines, names.Replace(e.GetAction()+" "+e.GetDetails()["account"]+" "+e.GetResult()+" "+e.GetProvenBy()))
	}
	return lines
}

func TestClaimingAServer(t *testing.T) {
	h, code := fresh(t)
	h.wantState(hostdv1.SetupState_SETUP_STATE_WAITING)

	h.want("WRONG_PROOF", h.claim("", eve, evePassword))
	for range 10 { // a stranger must not be able to lock the owner out
		h.want("WRONG_PROOF", h.claim("AAAA-AAAA-AAAA", eve, evePassword))
	}
	h.want("BAD_ACCOUNT", h.claim(code, "1", anaPassword))
	h.want("PASSWORD_TOO_SHORT", h.claim(code, ana, "short"))
	h.want("PASSWORD_COMMON", h.claim(code, ana, "Password1234"))
	_, err := h.makePlan(addAdmin(eve, evePassword))
	h.want("NOT_CLAIMED", err)
	h.want("NOT_CLAIMED", h.confirm("x", withPassword(eve, evePassword)))
	if admins := h.watch()(); len(admins) != 0 {
		t.Errorf("got %v", admins)
	}

	h.want("", h.claim(" "+strings.ToLower(strings.ReplaceAll(code, "-", "")), ana, anaPassword))
	h.wantState(hostdv1.SetupState_SETUP_STATE_DONE)
	h.want("ALREADY_CLAIMED", h.claim(code, eve, evePassword))
	if _, err := CreateSetupCode(h.dir); err == nil {
		t.Error("made a setup code for a server that has an admin")
	}
}

func TestTwoOwnersAtTheSameTime(t *testing.T) {
	h, code := fresh(t)
	results := make(chan string, 2)
	for _, account := range []string{ana, eve} {
		go func() { results <- reason(h.claim(code, account, anaPassword)) }()
	}
	got := []string{<-results, <-results}
	slices.Sort(got)
	if !slices.Equal(got, []string{"", "ALREADY_CLAIMED"}) {
		t.Errorf("got %q", got)
	}
}

func TestATakenOverAcasadGetsNowhere(t *testing.T) {
	h := claimed(t)
	add := func() string { return h.plan(addAdmin(eve, evePassword)) }

	h.want("WRONG_PROOF", h.confirm(add(), &hostdv1.ConfirmPlanRequest{}))
	h.want("WRONG_PROOF", h.confirm(add(), withPassword(ana, "")))
	h.want("WRONG_PROOF", h.confirm(add(), withPassword(eve, evePassword))) // the password in the plan itself
	h.want("PLAN_GONE", h.confirm("", withPassword(ana, anaPassword)))

	used := add()
	h.want("WRONG_PROOF", h.confirm(used, withPassword(ana, evePassword)))
	h.want("PLAN_GONE", h.confirm(used, withPassword(ana, anaPassword)))

	late := add()
	h.clock = h.clock.Add(planLifetime)
	h.want("PLAN_GONE", h.confirm(late, withPassword(ana, anaPassword)))

	for want, req := range map[string]*hostdv1.MakePlanRequest{
		"UNKNOWN_ACTION":     {},
		"BAD_ACCOUNT":        addAdmin("../"+eve[3:], evePassword),
		"PASSWORD_TOO_SHORT": changePassword(ana, "short"),
		"PASSWORD_TOO_LONG":  changePassword(ana, strings.Repeat("long", 1000)),
		"ALREADY_AN_ADMIN":   addAdmin(ana, evePassword),
		"LAST_ADMIN":         removeAdmin(ana),
		"NOT_AN_ADMIN":       changePassword(eve, evePassword),
	} {
		_, err := h.makePlan(req)
		h.want(want, err)
	}

	if admins := h.watch()(); !slices.Equal(admins, []string{ana}) {
		t.Errorf("the admins changed: %v", admins)
	}
}

func TestChangingAPassword(t *testing.T) {
	h := claimed(t)
	newPassword := rand.Text()
	h.want("", h.confirm(h.plan(changePassword(ana, newPassword)), withPassword(ana, anaPassword)))
	for _, server := range []*host{h, h.again()} {
		if server.works(ana, anaPassword) {
			t.Error("the old password still works")
		}
		if !server.works(ana, newPassword) {
			t.Error("the new password doesn't work")
		}
	}
}

func TestOnePlanConfirmedTwiceAtTheSameTime(t *testing.T) {
	h := claimed(t)
	id := h.plan(addAdmin(ion, ionPassword))
	results := make(chan string, 8)
	for range cap(results) {
		go func() { results <- reason(h.confirm(id, withPassword(ana, anaPassword))) }()
	}
	var got []string
	for range cap(results) {
		got = append(got, <-results)
	}
	slices.Sort(got)
	if got[0] != "" || got[1] != "PLAN_GONE" {
		t.Errorf("got %q, want exactly one success", got)
	}
}

func TestTheNumberOfPlansIsLimited(t *testing.T) {
	h := claimed(t)
	h.want("", h.confirm(h.plan(addAdmin(ion, ionPassword)), withPassword(ana, anaPassword)))
	for range maxPlans {
		h.plan(removeAdmin(ion))
	}
	_, err := h.makePlan(removeAdmin(ion))
	h.want("TOO_MANY_PLANS", err)
	h.clock = h.clock.Add(planLifetime)
	h.plan(removeAdmin(ion))
}

func TestConditionsAreCheckedAgainWhenAPlanRuns(t *testing.T) {
	h := claimed(t)
	h.want("", h.confirm(h.plan(addAdmin(ion, ionPassword)), withPassword(ana, anaPassword)))
	change, first, second := h.plan(changePassword(ana, rand.Text())), h.plan(removeAdmin(ana)), h.plan(removeAdmin(ion))
	h.want("", h.confirm(first, withPassword(ion, ionPassword)))
	h.want("LAST_ADMIN", h.confirm(second, withPassword(ion, ionPassword)))
	if log := h.log(); log[len(log)-1] != "remove-admin ion refused ion" {
		t.Errorf("last entry: %s", log[len(log)-1])
	}
	h.want("NOT_AN_ADMIN", h.confirm(change, withPassword(ion, ionPassword))) // must not bring ana back
	if h.works(ana, anaPassword) {
		t.Error("the removed admin's password still works")
	}
}

func TestWrongPasswordsLock(t *testing.T) {
	h := claimed(t)
	h.want("", h.confirm(h.plan(addAdmin(ion, ionPassword)), withPassword(ana, anaPassword)))
	remove := func() string { return h.plan(removeAdmin(ion)) }
	for range maxWrong {
		h.want("WRONG_PROOF", h.confirm(remove(), withPassword(ana, evePassword)))
	}
	before := h.log()
	if last := before[len(before)-1]; last != "remove-admin ion locked " {
		t.Errorf("last entry: %s", last)
	}
	h.want("LOCKED", h.confirm(remove(), withPassword(ana, anaPassword)))
	if after := h.log(); len(after) != len(before) {
		t.Error("attempts during the lock fill the audit log")
	}
	if !h.works(ion, ionPassword) {
		t.Error("another admin is locked too")
	}
	h.clock = h.clock.Add(lockTime)
	if !h.works(ana, anaPassword) {
		t.Error("still locked after a minute")
	}
}

func TestStrangersCannotFillTheDisk(t *testing.T) {
	h, _ := fresh(t)
	for range 300 {
		h.want("WRONG_PROOF", h.claim("AAAA-AAAA-AAAA", eve, evePassword))
	}
	if n := len(h.log()); n != maxWrong {
		t.Errorf("%d entries in a minute, want %d", n, maxWrong)
	}
	for range 300 {
		h.clock = h.clock.Add(lockTime / maxWrong)
		h.want("WRONG_PROOF", h.claim("AAAA-AAAA-AAAA", eve, evePassword))
	}
	if n := len(h.log()); n != maxRefusals {
		t.Errorf("%d entries in a day, want %d", n, maxRefusals)
	}
	h.clock = h.clock.Add(24 * time.Hour)
	h.want("WRONG_PROOF", h.claim("AAAA-AAAA-AAAA", eve, evePassword))
	if n := len(h.log()); n != maxRefusals+1 {
		t.Error("nothing is recorded on the next day")
	}
}

func TestAuditLog(t *testing.T) {
	h := claimed(t)
	h.want("WRONG_PROOF", h.confirm(h.plan(addAdmin(eve, evePassword)), withPassword(ana, evePassword)))
	h.want("", h.confirm(h.plan(addAdmin(ion, ionPassword)), withPassword(ana, anaPassword)))
	want := []string{
		"claim-server ana started setup-code", "claim-server ana done setup-code",
		"add-admin eve refused ",
		"add-admin ion started ana", "add-admin ion done ana",
	}
	if got := h.log(); !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	raw, err := os.ReadFile(filepath.Join(h.dir, auditFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{anaPassword, ionPassword, evePassword, "argon2"} {
		if strings.Contains(string(raw), secret) {
			t.Error("the audit log contains a password or hash")
		}
	}
	page, err := h.client.ListAuditEntries(t.Context(), &hostdv1.ListAuditEntriesRequest{After: 3, Limit: 1})
	h.want("", err)
	if len(page.GetEntries()) != 1 || page.GetEntries()[0].GetNumber() != 4 || page.GetEntries()[0].GetStartedAs() != 4 {
		t.Errorf("wrong page: %v", page)
	}
}

// The timeline shows the newest entries first, and asks for older ones.
func TestTheNewestEntries(t *testing.T) {
	h := claimed(t) // entries 1 and 2
	for range 5 {
		h.want("", h.confirm(h.plan(changePassword(ana, anaPassword)), withPassword(ana, anaPassword)))
	}
	for _, c := range []struct {
		after, before int64
		limit         int32
		want          []int64
	}{
		{0, math.MaxInt64, 3, []int64{10, 11, 12}},
		{0, 10, 3, []int64{7, 8, 9}},
		{0, 3, 3, []int64{1, 2}},
		{0, 1, 3, nil},
		{8, 11, 3, []int64{9, 10}},
		{0, 0, 3, []int64{1, 2, 3}},
	} {
		res, err := h.client.ListAuditEntries(t.Context(), &hostdv1.ListAuditEntriesRequest{After: c.after, Before: c.before, Limit: c.limit})
		h.want("", err)
		var got []int64
		for _, e := range res.GetEntries() {
			got = append(got, e.GetNumber())
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("after %d and before %d: got %v, want %v", c.after, c.before, got, c.want)
		}
	}
}

// Many years of changes. A page must not take longer because of them, or acasad
// would stop waiting, and a change of a password would wait too.
func TestAVeryLongAuditLog(t *testing.T) {
	const entries = 100_000
	file := filepath.Join(t.TempDir(), auditFile)
	var text strings.Builder
	for i := range entries {
		fmt.Fprintf(&text, `{"number":%d,"time":"2026-12-25T06:00:00Z","version":"1.0.0","action":"test","result":"done"}`+"\n", i+1)
	}
	text.WriteString("damaged\n")
	if err := os.WriteFile(file, []byte(text.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &auditLog{path: file}
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	for before := int64(math.MaxInt64); before > entries-50*200; {
		page, damaged, err := l.list(0, before, 200)
		if err != nil || len(page) != 200 || damaged != 1 {
			t.Fatalf("got %d entries, %d damaged, %v", len(page), damaged, err)
		}
		if next := page[len(page)-1].Number; before != math.MaxInt64 && next != before-1 {
			t.Fatalf("the page before %d ends with %d", before, next)
		}
		before = page[0].Number
	}
	if took := time.Since(began); took > 5*time.Second { // reading all of it each time takes 20
		t.Errorf("50 pages took %v", took)
	}
}

// Somebody with root rights can write into the file. The log must still say what is there.
func TestAnAuditLogThatSomebodyElseChanges(t *testing.T) {
	file := filepath.Join(t.TempDir(), auditFile)
	l := &auditLog{path: file}
	numbers := func(damaged int, want ...int64) {
		t.Helper()
		page, bad, err := l.list(0, math.MaxInt64, 10)
		var got []int64
		for _, e := range page {
			got = append(got, e.Number)
		}
		if err != nil || bad != damaged || !slices.Equal(got, want) {
			t.Errorf("got %v and %d damaged, %v, want %v and %d", got, bad, err, want, damaged)
		}
	}
	add := func() {
		t.Helper()
		if _, err := l.add(entry{Action: "test", Result: resultDone}); err != nil {
			t.Fatal(err)
		}
	}
	add()
	add()
	numbers(0, 1, 2)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// As long as before, but the first line is gone.
	raw[0] = 'x'
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	numbers(1, 2)
	// Half a line at the end, as after a power cut.
	if err := os.WriteFile(file, append(raw, "{"...), 0o600); err != nil {
		t.Fatal(err)
	}
	numbers(2, 2)
	add()
	numbers(2, 2, 3)
	l = &auditLog{path: file} // after a restart
	numbers(2, 2, 3)

	// The disk is full in the middle of a line, and has space again.
	full, err := os.Open(file) // can't be written
	if err != nil {
		t.Fatal(err)
	}
	add()
	works := l.file
	l.file = full
	if _, err := l.add(entry{Action: "test"}); err == nil {
		t.Error("a write that failed counts as done")
	}
	if _, err := works.WriteString(`{"number":5`); err != nil {
		t.Fatal(err)
	}
	l.file = works
	add()
	numbers(3, 2, 3, 4, 5)
	l = &auditLog{path: file}
	numbers(3, 2, 3, 4, 5)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.list(0, 0, 1); err == nil {
		t.Error("a log that is gone looks empty")
	}
}

// Pages follow the numbers. One wrong digit must neither hide its entry in silence
// nor any other, and never use up the numbers.
func TestADamagedNumber(t *testing.T) {
	for name, c := range map[string]struct {
		file, want []int64
		next       int64
	}{
		"too large":              {[]int64{1, 2, 40, 5, 6, 7}, []int64{1, 2, 5, 6, 7}, 8},
		"too small":              {[]int64{1, 2, 3, 1, 5, 6}, []int64{1, 2, 3, 5, 6}, 7},
		"the first":              {[]int64{90, 2, 3}, []int64{2, 3}, 4},
		"twice":                  {[]int64{1, 2, 2, 3}, []int64{1, 2, 3}, 4},
		"none":                   {[]int64{1, 0, 3}, []int64{1, 3}, 4},
		"the largest, and last":  {[]int64{1, 2, math.MaxInt64}, []int64{1, 2}, 3},
		"below the largest":      {[]int64{1, 2, math.MaxInt64 - 1}, []int64{1, 2}, 3},
		"two that are too large": {[]int64{1, 2, 40, 50, 5, 6, 7, 8, 9, 10}, []int64{1, 2, 5, 6, 7, 8, 9, 10}, 11},
		"two that are too small": {[]int64{1, 2, 3, 4, 1, 2, 7, 8}, []int64{1, 2, 3, 4, 7, 8}, 9},
		"too large at the end":   {[]int64{1, 2, 90, 4}, []int64{1, 2, 4}, 5},
		"a line deleted by root": {[]int64{1, 2, 9, 10}, []int64{1, 2, 9, 10}, 11},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), auditFile)
			var text strings.Builder
			for _, n := range c.file {
				fmt.Fprintf(&text, `{"number":%d,"action":"test","result":"done"}`+"\n", n)
			}
			if err := os.WriteFile(file, []byte(text.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			l := &auditLog{path: file}
			if n, err := l.add(entry{Action: "test", Result: resultDone}); err != nil || n != c.next {
				t.Errorf("the next number is %d, %v, want %d", n, err, c.next)
			}
			for range 2 {
				var got []int64
				damaged := 0
				for before := int64(math.MaxInt64); ; {
					page, bad, err := l.list(0, before, 1)
					if err != nil {
						t.Fatal(err)
					}
					damaged = bad
					if len(page) == 0 {
						break
					}
					before = page[0].Number
					got = append([]int64{before}, got...)
				}
				if want := append(slices.Clone(c.want), c.next); !slices.Equal(got, want) || damaged != len(c.file)-len(c.want) {
					t.Errorf("got %v and %d damaged, want %v", got, damaged, want)
				}
				l = &auditLog{path: file} // after a restart
			}
		})
	}
}

// Leaving out wrong numbers hides as few entries as possible, also in a long log.
func TestGrowing(t *testing.T) {
	random := mathrand.New(mathrand.NewPCG(1, 2))
	for range 2000 {
		all := make([]place, random.IntN(12))
		longest := make([]int, len(all)) // of the rows that end here
		want := 0
		for i := range all {
			all[i] = place{number: random.Int64N(12) + 1, offset: int64(i)}
			longest[i] = 1
			for j := range i {
				if all[j].number < all[i].number {
					longest[i] = max(longest[i], longest[j]+1)
				}
			}
			want = max(want, longest[i])
		}
		got := growing(all)
		if len(got) != want {
			t.Fatalf("%v: kept %v, but %d are possible", all, got, want)
		}
		for i := 1; i < len(got); i++ {
			if got[i-1].number >= got[i].number || got[i-1].offset >= got[i].offset {
				t.Fatalf("%v: kept %v, which doesn't grow", all, got)
			}
		}
	}

	const many = 1_000_000
	all := make([]place, many)
	for i := range all {
		all[i].number = int64(i + 1)
	}
	for i := 10; i < 1000; i++ {
		all[i].number += many
	}
	began := time.Now()
	if got := len(growing(all)); got != many-990 {
		t.Errorf("kept %d of %d", got, many)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("a million entries took %v", took)
	}
}

// Only the message of an error can be long. A page of them must still arrive.
func TestAPageAlwaysFits(t *testing.T) {
	h := claimed(t)
	about := details{}
	for i := range 40 {
		about[fmt.Sprintf("%02d", i)] = strings.Repeat("ș\u202e", 5000)
	}
	for range maxEntries {
		if _, err := h.server.audit.add(entry{Action: strings.Repeat("a", 9000), Result: "new", Details: about}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := h.client.ListAuditEntries(t.Context(), &hostdv1.ListAuditEntriesRequest{Before: math.MaxInt64})
	h.want("", err)
	if n := len(res.GetEntries()); n != maxEntries {
		t.Fatalf("got %d entries", n)
	}
	if e := res.GetEntries()[0]; len(e.GetDetails()) != maxDetails || !strings.HasSuffix(e.GetAction(), "a…") {
		t.Errorf("got %v", e)
	}
}

func TestWatchingTheAuditLog(t *testing.T) {
	h := claimed(t)
	stream, err := h.client.WatchAuditEntries(t.Context(), &hostdv1.WatchAuditEntriesRequest{})
	h.want("", err)
	first, err := stream.Recv()
	h.want("", err)
	if len(first.GetEntries()) != 0 {
		t.Errorf("old entries are sent: %v", first)
	}

	// More than one message holds, while nobody reads.
	const added = maxEntries + 10
	for i := range added {
		if _, err := h.server.audit.add(entry{Action: "test", Result: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	h.want("WRONG_PROOF", h.confirm(h.plan(addAdmin(eve, evePassword)), withPassword(ana, evePassword)))
	next := int64(3) // after the two of the claim
	for next <= 3+added {
		res, err := stream.Recv()
		h.want("", err)
		if err != nil || len(res.GetEntries()) == 0 {
			t.Fatalf("got %v %v before entry %d", res, err, next)
		}
		for _, e := range res.GetEntries() {
			if e.GetNumber() != next {
				t.Fatalf("got entry %d, want %d", e.GetNumber(), next)
			}
			next++
		}
	}
	h.server.Close()
	if _, err := stream.Recv(); status.Code(err) != codes.Unavailable {
		t.Errorf("after the stop: %v", err)
	}
}

func TestNothingRunsWithoutARecord(t *testing.T) {
	h := claimed(t)
	id := h.plan(addAdmin(ion, ionPassword))
	_ = h.server.audit.file.Close() // like a disk that refuses to write
	h.want("FAILED", h.confirm(id, withPassword(ana, anaPassword)))
	if _, ok := h.server.vault.admins[ion]; ok {
		t.Error("the plan ran")
	}
}

func TestAuditLogSurvivesDamage(t *testing.T) {
	h := claimed(t) // entries 1 and 2
	path := filepath.Join(h.dir, auditFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	newer := `{"number":3,"time":"2027-01-01T00:00:00Z","version":"9.0.0","action":"make-coffee","result":"brewed","cups":2}` + "\n"
	for name, end := range map[string]string{"half a line": `{"number":4,"ti`, "zeros": "\x00\x00\x00"} {
		if err := os.WriteFile(path, []byte("not json\n"+string(raw)+newer+end), 0o600); err != nil {
			t.Fatal(err)
		}
		again := h.again()
		again.want("", again.confirm(again.plan(changePassword(ana, anaPassword)), withPassword(ana, anaPassword)))
		want := []string{
			"claim-server ana started setup-code", "claim-server ana done setup-code", "make-coffee  brewed ",
			"change-password ana started ana", "change-password ana done ana",
		}
		if got := again.log(); !slices.Equal(got, want) {
			t.Errorf("%s: got %q", name, got)
		}
		res, err := again.client.ListAuditEntries(t.Context(), &hostdv1.ListAuditEntriesRequest{After: 3})
		again.want("", err)
		if res.GetDamagedLines() != 2 || res.GetEntries()[0].GetNumber() != 4 {
			t.Errorf("%s: %d damaged lines, first number %d", name, res.GetDamagedLines(), res.GetEntries()[0].GetNumber())
		}
		// Whoever wrote the entries knows where they are. Only a restart shows
		// whether they stand on lines of their own.
		if got := again.again().log(); !slices.Equal(got, want) {
			t.Errorf("%s, after another restart: got %q", name, got)
		}
	}
}

// The table in docs/design/2026-12-24-admin-proof.md.
func TestWhatTheFilesMean(t *testing.T) {
	old := claimed(t)
	saved, err := os.ReadFile(filepath.Join(old.dir, credentialsFile))
	if err != nil {
		t.Fatal(err)
	}
	const (
		waits   = hostdv1.SetupState_SETUP_STATE_WAITING
		ready   = hostdv1.SetupState_SETUP_STATE_DONE
		damaged = hostdv1.SetupState_SETUP_STATE_DAMAGED
	)
	for name, c := range map[string]struct {
		setup       bool
		credentials string
		want        hostdv1.SetupState
	}{
		"fresh":                      {true, "", waits},
		"normal":                     {false, string(saved), ready},
		"crash during setup":         {true, string(saved), ready},
		"both missing":               {false, "", damaged},
		"empty credentials":          {true, " ", damaged},
		"half the credentials":       {true, string(saved[:len(saved)/2]), damaged},
		"no admin":                   {true, `{"format":1,"admins":{}}`, damaged},
		"no password":                {true, `{"format":1,"admins":{"ana":{}}}`, damaged},
		"a damaged hash":             {true, strings.Replace(string(saved), "$argon2id$", "$argon$", 1), damaged},
		"a damaged account ID":       {true, strings.Replace(string(saved), ana, "ana", 1), damaged},
		"written by a newer version": {true, strings.Replace(string(saved), `"format": 1`, `"format": 2`, 1), damaged},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			var code string
			if c.setup {
				if code, err = CreateSetupCode(dir); err != nil {
					t.Fatal(err)
				}
			}
			if c.credentials != "" {
				if err := os.MkdirAll(filepath.Join(dir, "state"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, credentialsFile), []byte(c.credentials), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := CreateSetupCode(dir); err == nil {
					t.Error("made a setup code beside existing credentials")
				}
			}
			h := start(t, dir)
			h.wantState(c.want)
			switch c.want {
			case ready:
				if !h.works(ana, anaPassword) {
					t.Error("the password doesn't work")
				}
				if _, err := os.Stat(filepath.Join(dir, setupFile)); !errors.Is(err, os.ErrNotExist) {
					t.Error("the setup code is still there")
				}
			case damaged:
				h.wantDamaged(code)
				if log := h.log(); len(log) != 1 || log[0] != "start  damaged " {
					t.Errorf("the audit log says %q", log)
				}
			}
		})
	}
}

func (h *host) wantDamaged(code string) {
	h.t.Helper()
	h.wantState(hostdv1.SetupState_SETUP_STATE_DAMAGED)
	_, err := h.makePlan(addAdmin(eve, evePassword))
	h.want("CREDENTIALS_DAMAGED", err)
	h.want("CREDENTIALS_DAMAGED", h.confirm("x", withPassword(ana, anaPassword)))
	h.want("CREDENTIALS_DAMAGED", h.claim(code, eve, evePassword))
	stream, err := h.client.WatchAdmins(h.t.Context(), &hostdv1.WatchAdminsRequest{})
	h.want("", err)
	_, err = stream.Recv()
	h.want("CREDENTIALS_DAMAGED", err)
}

// watch returns a function that waits for the next list of admins.
func (h *host) watch() (next func() []string) {
	h.t.Helper()
	stream, err := h.client.WatchAdmins(h.t.Context(), &hostdv1.WatchAdminsRequest{})
	h.want("", err)
	return func() (ids []string) {
		h.t.Helper()
		res, err := stream.Recv()
		h.want("", err)
		for _, a := range res.GetAdmins() {
			ids = append(ids, a.GetAccountId())
		}
		slices.Sort(ids)
		return ids
	}
}

func TestWatchingTheAdmins(t *testing.T) {
	h, code := fresh(t)
	next := h.watch()
	want := func(ids ...string) {
		t.Helper()
		slices.Sort(ids)
		if got := next(); !slices.Equal(got, ids) {
			t.Errorf("got %v, want %v", got, ids)
		}
	}
	want()
	h.want("", h.claim(code, ana, anaPassword))
	want(ana)
	h.want("", h.confirm(h.plan(addAdmin(ion, ionPassword)), withPassword(ana, anaPassword)))
	want(ana, ion)
	_, err := h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
	h.want("", err)
	want()
}

// A rollback or a restored backup brings back the folder "state", and only that.
func TestAnOldStateDoesNotReviveTheSetupCode(t *testing.T) {
	h, code := fresh(t)
	h.want("", h.claim(code, ana, anaPassword))
	if err := os.Remove(filepath.Join(h.dir, credentialsFile)); err != nil { // the state before the claim
		t.Fatal(err)
	}
	h.again().wantDamaged(code)
}

func TestReset(t *testing.T) {
	h := claimed(t)
	waiting := h.plan(addAdmin(eve, evePassword))
	if err := os.WriteFile(filepath.Join(h.dir, credentialsFile), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, server := range []*host{h, h.again()} { // from a normal and from a damaged server
		res, err := server.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
		server.want("", err)
		server.wantState(hostdv1.SetupState_SETUP_STATE_WAITING)
		server.want("", server.claim(res.GetSetupCode(), ion, ionPassword))
		if server.works(ana, anaPassword) || !server.works(ion, ionPassword) {
			t.Error("wrong admin after the reset")
		}
		server.want("PLAN_GONE", server.confirm(waiting, withPassword(ion, ionPassword)))
	}
}

// Without a claim in between, which would write the file anew: the old admins must
// not come back when acasa-hostd starts again.
func TestResetSurvivesARestart(t *testing.T) {
	h := claimed(t)
	res, err := h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
	h.want("", err)
	again := h.again()
	again.wantState(hostdv1.SetupState_SETUP_STATE_WAITING)
	_, err = again.makePlan(addAdmin(eve, evePassword))
	again.want("NOT_CLAIMED", err)
	again.want("", again.claim(res.GetSetupCode(), ion, ionPassword))
	if again.works(ana, anaPassword) || !again.works(ion, ionPassword) {
		t.Error("wrong admin after the reset")
	}
}

func TestOnlyRootCanReset(t *testing.T) {
	h := claimed(t)
	stranger := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: socketUser{uid: uint32(os.Geteuid()) + 1}})
	for name, ctx := range map[string]context.Context{"another user": stranger, "unknown": t.Context()} {
		_, err := h.server.ResetAdmins(ctx, &hostdv1.ResetAdminsRequest{})
		if reason(err) != "NOT_ROOT" {
			t.Errorf("%s: got %q", name, reason(err))
		}
	}
	if !h.works(ana, anaPassword) {
		t.Error("the admins changed")
	}
}

func TestARestartForgetsPlans(t *testing.T) {
	h := claimed(t)
	id := h.plan(addAdmin(eve, evePassword))
	again := h.again()
	again.want("PLAN_GONE", again.confirm(id, withPassword(ana, anaPassword)))
}

func TestAFailedSaveKeepsTheOldPassword(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write everywhere")
	}
	h := claimed(t)
	id := h.plan(changePassword(ana, evePassword))
	state := filepath.Join(h.dir, "state")
	if err := os.Chmod(state, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(state, 0o700) })
	h.want("FAILED", h.confirm(id, withPassword(ana, anaPassword)))
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if log := h.log(); log[len(log)-1] != "change-password ana failed ana" {
		t.Errorf("last entry: %s", log[len(log)-1])
	}
	for _, server := range []*host{h, h.again()} {
		if !server.works(ana, anaPassword) {
			t.Error("the old password doesn't work")
		}
	}
}

func TestOnlyRootCanReadTheFiles(t *testing.T) {
	h := claimed(t)
	fresh, _ := fresh(t)
	for _, path := range []string{
		filepath.Join(h.dir, credentialsFile), filepath.Join(h.dir, auditFile), filepath.Join(fresh.dir, setupFile),
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %o", path, info.Mode().Perm())
		}
	}
	for dir, want := range map[string]int{h.dir: 2, filepath.Join(h.dir, "state"): 1} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != want {
			t.Errorf("something was left behind: %v %v", entries, err)
		}
	}
}

func TestSetupCodes(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		code, err := CreateSetupCode(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if len(code) != 14 || seen[code] {
			t.Errorf("bad or repeated code %q", code)
		}
		seen[code] = true
	}
}

func TestAWrongClaimSaysNothingAboutTheID(t *testing.T) {
	h, code := fresh(t)
	h.want("WRONG_PROOF", h.claim("AAAA-AAAA-AAAA", strings.Repeat("x", 40_000), anaPassword))
	if info, err := os.Stat(filepath.Join(h.dir, auditFile)); err != nil || info.Size() > 1000 {
		t.Errorf("a stranger filled the audit log: %v %v", info.Size(), err)
	}
	h.want("BAD_ACCOUNT", h.claim(code, "x", anaPassword))
	if err := h.claim(code, ana, strings.Repeat("x", 1<<20)); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("a huge request: %v", err)
	}
}

func TestAMissingResultIsReported(t *testing.T) {
	h := claimed(t)
	for _, broken := range []bool{false, true} {
		complete, err := h.server.record("test", ana, nil, func() error {
			if broken {
				_ = h.server.audit.file.Close()
			}
			return nil
		})
		if err != nil || complete == broken {
			t.Errorf("got %v, %v", complete, err)
		}
		if res, err := h.client.GetStatus(t.Context(), &hostdv1.GetStatusRequest{}); err != nil || res.GetAuditLogBroken() != broken {
			t.Errorf("the status says %v, %v", res, err)
		}
	}
}

func TestAnAuditLogThatCannotBeOpened(t *testing.T) {
	h := claimed(t)
	path := filepath.Join(h.dir, auditFile)
	if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
		t.Fatal(err)
	}
	again := h.again()
	broken := func() bool {
		res, err := again.client.GetStatus(t.Context(), &hostdv1.GetStatusRequest{})
		again.want("", err)
		return res.GetAuditLogBroken()
	}
	if !broken() {
		t.Error("the status doesn't say it")
	}
	again.want("FAILED", again.confirm(again.plan(addAdmin(ion, ionPassword)), withPassword(ana, anaPassword)))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if broken() || !again.works(ana, anaPassword) {
		t.Error("it doesn't recover")
	}
}

// The reset is the way out, so it can't wait for the log. The code has to work too.
func TestAResetWithoutTheAuditLog(t *testing.T) {
	h := claimed(t)
	path := filepath.Join(h.dir, auditFile)
	if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
		t.Fatal(err)
	}
	h = h.again()
	res, err := h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
	h.want("", err)
	if !res.GetAuditIncomplete() {
		t.Error("the answer to the reset doesn't say what is missing")
	}
	h.want("WRONG_PROOF", h.claim("AAAA-AAAA-AAAA", eve, evePassword))
	claim, err := h.client.ClaimServer(t.Context(), &hostdv1.ClaimServerRequest{SetupCode: res.GetSetupCode(), AccountId: ion, Password: ionPassword})
	h.want("", err)
	if !claim.GetAuditIncomplete() {
		t.Error("the answer to the claim doesn't say what is missing")
	}
	// Everything else still waits for the log.
	h.want("FAILED", h.confirm(h.plan(addAdmin(eve, evePassword)), withPassword(ion, ionPassword)))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if h.works(ana, anaPassword) || !h.works(ion, ionPassword) {
		t.Error("wrong admin after the reset")
	}
}

// When only the first entry is missing, the answer says so too.
func TestAResetWhoseStartIsMissing(t *testing.T) {
	h := claimed(t)
	path := filepath.Join(h.dir, auditFile)
	if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
		t.Fatal(err)
	}
	h = h.again()
	complete, err := h.server.recordIfPossible("test", "root", nil, func() error { return os.Remove(path) })
	if err != nil || complete {
		t.Errorf("got %v, %v", complete, err)
	}
	if log := h.log(); len(log) != 1 || log[0] != "test  done root" {
		t.Errorf("the log has %v", log)
	}
}

// The new file is there, so the answer must not say that nothing changed.
func TestAFolderThatCannotBeFlushed(t *testing.T) {
	h := claimed(t)
	works := syncFolder
	t.Cleanup(func() { syncFolder = works })
	syncFolder = func(string) error { return errors.New("input/output error") }
	h.want("", h.confirm(h.plan(changePassword(ana, evePassword)), withPassword(ana, anaPassword)))
	res, err := h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
	h.want("", err)
	h.want("", h.claim(res.GetSetupCode(), ion, ionPassword))
	syncFolder = works
	for _, server := range []*host{h, h.again()} {
		if !server.works(ion, ionPassword) || server.works(ana, evePassword) {
			t.Error("the answer was wrong about who is an admin")
		}
	}
}

func TestAResetThatFailsKeepsTheAdmins(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write everywhere")
	}
	h := claimed(t)
	if err := os.Chmod(h.dir, 0o500); err != nil { // no place for the new code, but the credentials could be deleted
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(h.dir, 0o700) })
	_, err := h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
	h.want("FAILED", err)
	for _, server := range []*host{h, h.again()} {
		if !server.works(ana, anaPassword) {
			t.Error("the admins are gone, and there is no code")
		}
	}
}

func TestWhatClearsWrongPasswords(t *testing.T) {
	h := claimed(t)
	wrong := func(n int) {
		for range n {
			h.want("WRONG_PROOF", h.confirm(h.plan(addAdmin(ion, ionPassword)), withPassword(ana, evePassword)))
		}
	}
	wrong(maxWrong - 1)
	if !h.works(ana, anaPassword) {
		t.Error("locked too early")
	}
	wrong(maxWrong - 1) // counts from the beginning
	if !h.works(ana, anaPassword) {
		t.Error("a right password doesn't clear the count")
	}
	wrong(maxWrong)
	res, err := h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
	h.want("", err)
	h.want("", h.claim(res.GetSetupCode(), ana, anaPassword))
	if !h.works(ana, anaPassword) {
		t.Error("still locked after a reset")
	}
}

func TestACallerWhoWentAway(t *testing.T) {
	h := claimed(t)
	id := h.plan(addAdmin(ion, ionPassword))
	gone, stop := context.WithCancel(t.Context())
	stop()
	req := withPassword(ana, anaPassword)
	req.PlanId = id
	if _, err := h.server.ConfirmPlan(gone, req); status.Code(err) != codes.Canceled {
		t.Errorf("got %v", err)
	}
	h.want("", h.confirm(id, withPassword(ana, anaPassword))) // the attempt is still there
}

func TestGetPlanRootOnlyAndNoSecrets(t *testing.T) {
	h := claimed(t)
	id := h.plan(addAdmin(ion, ionPassword))

	// Direct call without peer credentials (or from another UID) must be refused as NOT_ROOT.
	_, err := h.server.GetPlan(t.Context(), &hostdv1.GetPlanRequest{PlanId: id})
	h.want("NOT_ROOT", err)

	// Root (same UID over Unix socket) sees action, non-secret details, and expiry without consuming the plan.
	got, err := h.client.GetPlan(t.Context(), &hostdv1.GetPlanRequest{PlanId: id})
	h.want("", err)
	if got.GetPlanId() != id || got.GetAction() != "add-admin" || got.GetDetails()[detailAccount] != ion {
		t.Fatalf("unexpected GetPlan response: %+v", got)
	}
	if !got.GetExpiresAt().AsTime().Equal(h.clock.Add(planLifetime)) {
		t.Fatalf("expires_at = %v, want %v", got.GetExpiresAt().AsTime(), h.clock.Add(planLifetime))
	}
	for k, v := range got.GetDetails() {
		if strings.Contains(v, ionPassword) || strings.Contains(v, "argon2") || strings.Contains(k, "password") {
			t.Fatalf("GetPlan leaked secret in %s=%q", k, v)
		}
	}

	// Inspecting a plan must not consume it: ConfirmPlan still succeeds afterward.
	h.want("", h.confirm(id, withPassword(ana, anaPassword)))

	// Once consumed, GetPlan reports PLAN_GONE.
	_, err = h.client.GetPlan(t.Context(), &hostdv1.GetPlanRequest{PlanId: id})
	h.want("PLAN_GONE", err)

	// Expired plan reports PLAN_GONE and is evicted.
	expID := h.plan(changePassword(ion, evePassword))
	h.clock = h.clock.Add(planLifetime)
	_, err = h.client.GetPlan(t.Context(), &hostdv1.GetPlanRequest{PlanId: expID})
	h.want("PLAN_GONE", err)

	// Empty or malformed IDs report PLAN_GONE.
	for _, bad := range []string{"", "not-a-valid-plan-id", "../etc/passwd"} {
		_, err = h.client.GetPlan(t.Context(), &hostdv1.GetPlanRequest{PlanId: bad})
		h.want("PLAN_GONE", err)
	}
}
