package activity

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/service"
)

func TestListCombinesAuditAndJobsWithRoleIsolation(t *testing.T) {
	t.Parallel()

	d, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "acasa.db"), db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	hub := &live.Hub{}
	doneKind := jobs.Kind{
		Name: "test-sync",
		Run:  func(context.Context, *jobs.Work) error { return nil },
	}
	work := jobs.New(d, hub, doneKind)
	t.Cleanup(work.Close)

	hostDir := t.TempDir()
	code, err := hostd.CreateSetupCode(hostDir)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "hostd.sock")
	ln, err := service.ListenUnix(t.Context(), socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(hostd.ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, hostd.New(hostDir, "1.0.0"))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hostClient := hostdv1.NewHostServiceClient(conn)

	people := accounts.New(d, hostClient)
	tok, err := people.Claim(t.Context(), code, "Ana", "correct-horse-"+rand.Text(), "test")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	sess, err := people.Authenticate(t.Context(), tok)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	adminID := sess.Account.ID
	member, err := people.CreateMember(t.Context(), "Ion", "127.0.0.1", "member-horse-"+rand.Text())
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	memberID := member.ID

	// Start one job for admin and one for member.
	if _, err := work.Start(t.Context(), "test-sync", "app:admin", adminID, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if _, err := work.Start(t.Context(), "test-sync", "app:member", memberID, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	// Wait briefly for both fast jobs to finish.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list, err := work.List(t.Context(), "")
		if err == nil && len(list) == 2 && list[0].State == jobs.Done && list[1].State == jobs.Done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	svc := New(work, hostClient)

	// Admin sees BOTH audit entries and all jobs, ordered newest first.
	adminFeed, err := svc.List(t.Context(), adminID, true, 50)
	if err != nil {
		t.Fatalf("admin List: %v", err)
	}
	if adminFeed.AuditUnavailable {
		t.Errorf("adminFeed.AuditUnavailable = true, want false")
	}
	var auditCount, jobCount int
	for i, e := range adminFeed.Entries {
		if i > 0 && e.At.After(adminFeed.Entries[i-1].At) {
			t.Errorf("entries out of reverse-chronological order at %d", i)
		}
		switch e.Kind {
		case KindAudit:
			auditCount++
			if e.Audit == nil || e.Audit.Action == "" {
				t.Errorf("invalid audit entry: %+v", e)
			}
		case KindJob:
			jobCount++
			if e.Job == nil {
				t.Errorf("nil job in entry: %+v", e)
			}
		default:
			t.Errorf("unexpected kind %q", e.Kind)
		}
	}
	if auditCount < 2 || jobCount != 2 {
		t.Errorf("admin saw %d audit and %d jobs, want >=2 audit and 2 jobs", auditCount, jobCount)
	}

	// Member sees ONLY their own job, NEVER audit entries or admin jobs.
	memberFeed, err := svc.List(t.Context(), memberID, false, 50)
	if err != nil {
		t.Fatalf("member List: %v", err)
	}
	if memberFeed.AuditUnavailable || memberFeed.AuditDamagedLines != 0 {
		t.Errorf("member should not see audit status: %+v", memberFeed)
	}
	if len(memberFeed.Entries) != 1 || memberFeed.Entries[0].Kind != KindJob || memberFeed.Entries[0].Job.Subject != "app:member" {
		t.Errorf("member entries = %+v, want only app:member job", memberFeed.Entries)
	}

	// Member with empty accountID fails closed and sees nothing (never all jobs).
	emptyMemberFeed, err := svc.List(t.Context(), "", false, 50)
	if err != nil {
		t.Fatalf("empty member List: %v", err)
	}
	if len(emptyMemberFeed.Entries) != 0 {
		t.Errorf("empty non-admin accountID must see no entries, got %+v", emptyMemberFeed.Entries)
	}

	// Nil host client reports AuditUnavailable=true for admins.
	nilHostFeed, err := New(work, nil).List(t.Context(), adminID, true, 50)
	if err != nil {
		t.Fatalf("nil host List: %v", err)
	}
	if !nilHostFeed.AuditUnavailable {
		t.Errorf("nil host client should set AuditUnavailable=true for admins")
	}
}

func TestListDegradesWhenHostdIsDownAndHandlesFutureActions(t *testing.T) {
	t.Parallel()

	d, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "acasa.db"), db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	hub := &live.Hub{}
	work := jobs.New(d, hub, jobs.Kind{Name: "noop", Run: func(context.Context, *jobs.Work) error { return nil }})
	t.Cleanup(work.Close)
	if _, err := work.Start(t.Context(), "noop", "x", "", map[string]string{}); err != nil {
		t.Fatal(err)
	}

	// Point host client at a missing socket: jobs still return with AuditUnavailable=true.
	conn, err := grpc.NewClient("unix:"+filepath.Join(t.TempDir(), "gone.sock"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	svc := New(work, hostdv1.NewHostServiceClient(conn))

	feed, err := svc.List(t.Context(), "admin", true, 10)
	if err != nil {
		t.Fatalf("List with hostd down: %v", err)
	}
	if !feed.AuditUnavailable {
		t.Errorf("AuditUnavailable = false, want true")
	}
	if len(feed.Entries) != 1 || feed.Entries[0].Kind != KindJob {
		t.Errorf("expected job entry despite hostd down, got %+v", feed.Entries)
	}

	// Verify unknown future audit actions, damaged line counts, and limit truncation.
	stub := &stubHostClient{
		damaged: 2,
		entries: []*hostdv1.AuditEntry{
			{Number: 1, Time: timestamppb.New(time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)), Version: "2.0.0", Action: "future-self-rollback", Result: "rolled-back"},
			{Number: 2, Time: timestamppb.New(time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)), Version: "2.0.0", Action: "future-disk-scrub", Result: "done"},
			{Number: 3, Time: timestamppb.New(time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)), Version: "2.0.0", Action: "future-backup", Result: "done"},
		},
	}
	svcFuture := New(nil, stub)
	futureFeed, err := svcFuture.List(t.Context(), "admin", true, 2)
	if err != nil {
		t.Fatalf("future List: %v", err)
	}
	if futureFeed.AuditDamagedLines != 2 {
		t.Errorf("AuditDamagedLines = %d, want 2", futureFeed.AuditDamagedLines)
	}
	if len(futureFeed.Entries) != 2 || futureFeed.Entries[0].Audit.Number != 3 || futureFeed.Entries[1].Audit.Number != 2 {
		t.Errorf("expected newest 2 audit entries (3, 2), got %+v", futureFeed.Entries)
	}
	if futureFeed.Entries[0].Audit.Action != "future-backup" {
		t.Errorf("unknown action not preserved: %+v", futureFeed.Entries[0].Audit)
	}

	// Damaged audit line on real hostd still succeeds.
	hostDir := t.TempDir()
	_, _ = hostd.CreateSetupCode(hostDir)
	_ = os.WriteFile(filepath.Join(hostDir, "audit.jsonl"), []byte("{not-json\n"), 0o600)
	socket := filepath.Join(t.TempDir(), "hostd2.sock")
	ln, err := service.ListenUnix(t.Context(), socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(hostd.ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, hostd.New(hostDir, "1.0.0"))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	conn2, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn2.Close() })
	damagedFeed, err := New(nil, hostdv1.NewHostServiceClient(conn2)).List(t.Context(), "admin", true, 10)
	if err != nil {
		t.Fatalf("damaged audit List: %v", err)
	}
	if damagedFeed.AuditDamagedLines != 1 {
		t.Errorf("AuditDamagedLines = %d, want 1", damagedFeed.AuditDamagedLines)
	}

	// Cancelled context returns error.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := svcFuture.List(ctx, "admin", true, 10); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled ctx err = %v, want context.Canceled", err)
	}
}

type stubHostClient struct {
	hostdv1.HostServiceClient
	entries []*hostdv1.AuditEntry
	damaged int32
}

func (s *stubHostClient) ListAuditEntries(_ context.Context, in *hostdv1.ListAuditEntriesRequest, _ ...grpc.CallOption) (*hostdv1.ListAuditEntriesResponse, error) {
	var out []*hostdv1.AuditEntry
	for _, e := range s.entries {
		if e.GetNumber() > in.GetAfter() {
			out = append(out, e)
			if len(out) >= int(in.GetLimit()) {
				break
			}
		}
	}
	return &hostdv1.ListAuditEntriesResponse{Entries: out, DamagedLines: s.damaged}, nil
}
