package notifications

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/notifications/store"
)

// post stands for the servers behind all channels. The channels are told apart by
// the address of their webhook.
type post struct {
	mu   sync.Mutex
	err  map[string]error
	got  []string // "address code", also those that fail
	hang map[string]bool
}

func (p *post) open(_ Kind, cfg ChannelConfig, _ string) (Channel, error) {
	if cfg.Webhook == nil {
		return nil, ErrInvalidChannel
	}
	return postbox{p, cfg.Webhook.URL}, nil
}

func (p *post) fail(address string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err[address] = err
}

func (p *post) want(t *testing.T, want ...string) {
	t.Helper()
	synctest.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	slices.Sort(p.got) // channels don't wait for each other
	if !slices.Equal(p.got, want) {
		t.Errorf("got %q, want %q", p.got, want)
	}
	p.got = nil
}

type postbox struct {
	*post
	address string
}

func (b postbox) Send(ctx context.Context, a Alert) error {
	b.mu.Lock()
	b.got = append(b.got, strings.TrimPrefix(b.address, "https://")+" "+a.Code)
	err, hang := b.err[b.address], b.hang[b.address]
	b.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

type office struct {
	*testing.T
	*Service
	*post
	db       *database.DB
	path     string
	channels map[string]string
}

const a, b = "https://a", "https://b"

// newOffice has one channel for each address. Its time is the one of synctest.
func newOffice(t *testing.T, addresses ...string) *office {
	t.Helper()
	path := filepath.Join(t.TempDir(), "acasa.db")
	d, err := database.Open(t.Context(), path, db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	o := &office{T: t, post: &post{err: map[string]error{}, hang: map[string]bool{}}, db: d, path: path, channels: map[string]string{}}
	o.start()
	t.Cleanup(func() { o.Close(); _ = d.Close() })
	for _, address := range addresses {
		ch, err := o.CreateChannel(t.Context(), hook(address))
		if err != nil {
			t.Fatal(err)
		}
		o.channels[address] = ch.ID
	}
	return o
}

func hook(address string) ChannelInput {
	return ChannelInput{Kind: KindWebhook, Name: address, Enabled: true, MinSeverity: SeverityWarning, Config: ChannelConfig{Webhook: &WebhookConfig{URL: address}}}
}

// start is a new acasad with the same database.
func (o *office) start() {
	o.Service = New(o.db, &live.Hub{})
	o.build = o.open
	o.Resume(o.Context())
}

func (o *office) notify(code string) Alert {
	o.Helper()
	alert, err := o.Notify(o.Context(), "", SeverityCritical, code, nil)
	if err != nil {
		o.Fatal(err)
	}
	return alert
}

func (o *office) exec(query string) {
	o.Helper()
	if err := o.db.Write(o.Context(), func(tx *sql.Tx) error { _, err := tx.ExecContext(o.Context(), query); return err }); err != nil {
		o.Fatal(err)
	}
}

// repair opens the file again, which forgets the PRAGMA.
func (o *office) repair() {
	d, err := database.Open(o.Context(), o.path, db.Migrations())
	if err != nil {
		o.Fatal(err)
	}
	o.Cleanup(func() { _ = d.Close() })
	o.flushing.Lock()
	defer o.flushing.Unlock()
	o.db, o.Service.db, o.read = d, d, store.New(d.Read())
}

func (o *office) delivery(alert Alert) Delivery {
	o.Helper()
	synctest.Wait()
	list, err := o.ListDeliveries(o.Context(), ServerAlerts, alert.ID)
	if err != nil || len(list) != 1 {
		o.Fatalf("deliveries: %+v, %v", list, err)
	}
	return list[0]
}

func TestAFailedMessageIsTriedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOffice(t, a)
		o.fail(a, &Error{Code: "http_error"})
		alert := o.notify("x")
		o.want(t, "a x")
		if d := o.delivery(alert); d.State != "failed" || d.ErrorCode != "http_error" || time.Until(d.NextAt) != time.Minute {
			t.Errorf("after one try: %+v", d)
		}
		time.Sleep(50 * time.Second)
		o.want(t)
		time.Sleep(11 * time.Second)
		o.want(t, "a x")
		time.Sleep(4 * time.Minute)
		o.want(t)
		o.fail(a, nil)
		time.Sleep(time.Minute)
		o.want(t, "a x")
		if d := o.delivery(alert); d.State != "sent" || d.ErrorCode != "" || !d.NextAt.IsZero() {
			t.Errorf("after it arrived: %+v", d)
		}
		time.Sleep(10 * 24 * time.Hour)
		o.want(t)
	})
}

func TestTryingAgainEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOffice(t, a)
		o.fail(a, &Error{Code: "http_error"})
		alert := o.notify("x")
		time.Sleep(30 * 24 * time.Hour)
		o.want(t, slices.Repeat([]string{"a x"}, len(pauses)+1)...)
		if d := o.delivery(alert); d.State != "failed" || !d.NextAt.IsZero() {
			t.Errorf("at the end: %+v", d)
		}
	})
}

func TestARestartGoesOnSending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOffice(t, a, b)
		o.fail(a, &Error{Code: "http_error"})
		o.hang[b] = true // stopped in the middle
		alert := o.notify("x")
		o.want(t, "a x", "b x")
		o.Close()
		if list, err := o.ListDeliveries(t.Context(), ServerAlerts, alert.ID); err != nil || len(list) != 1 || list[0].ChannelID != o.channels[a] {
			t.Errorf("a stop isn't a failure: %+v, %v", list, err)
		}
		o.fail(a, nil)
		o.hang[b] = false
		o.start()
		o.want(t, "b x")
		time.Sleep(time.Minute + time.Second)
		o.want(t, "a x")
		o.Close()
		o.start()
		time.Sleep(48 * time.Hour)
		o.want(t)
	})
}

// The alert may be about the disk that holds the database.
func TestAlertsLeaveWhenTheDatabaseCantBeWritten(t *testing.T) {
	for name, broken := range map[string]string{"read-only": "PRAGMA query_only = 1", "full": "PRAGMA max_page_count = 1"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := newOffice(t, a, b)
				o.exec(broken)
				if name == "full" { // use up the space inside the file
					var err error
					for err == nil {
						err = o.db.Write(t.Context(), func(tx *sql.Tx) error {
							_, err := tx.ExecContext(t.Context(), "INSERT INTO alerts (id, severity, code, created_at) VALUES (hex(randomblob(9)), 'info', hex(randomblob(500)), 1)")
							return err
						})
					}
				}
				o.fail(b, &Error{Code: "connection_failed"})
				problem := doctor.Report{Checks: []doctor.Check{{Name: "storage", Status: doctor.StatusFail, Code: "mount_readonly"}}}
				m := NewMonitor(o.Service, doctor.Config{}, MonitorOptions{RunDoctor: func(context.Context) doctor.Report { return problem }})
				m.Step(t.Context())
				o.want(t, "a disk_readonly", "b disk_readonly")
				m.Step(t.Context())
				o.want(t)
				o.fail(b, nil)
				time.Sleep(time.Minute + time.Second)
				o.want(t, "b disk_readonly")

				o.repair()
				time.Sleep(time.Minute + time.Second)
				synctest.Wait()
				m.Step(t.Context())
				list, err := o.ListAlerts(t.Context(), ServerAlerts, 1)
				if err != nil || len(list) != 1 || list[0].Code != "disk_readonly" {
					t.Fatalf("the inbox never got it: %+v, %v", list, err)
				}
				deliveries, err := o.ListDeliveries(t.Context(), ServerAlerts, list[0].ID)
				if err != nil || len(deliveries) != 2 || deliveries[0].State != "sent" || deliveries[1].State != "sent" {
					t.Errorf("deliveries: %+v, %v", deliveries, err)
				}
				o.Close()
				o.start()
				NewMonitor(o.Service, doctor.Config{}, MonitorOptions{RunDoctor: func(context.Context) doctor.Report { return problem }}).Step(t.Context())
				time.Sleep(time.Hour)
				o.want(t) // nothing twice
			})
		})
	}
}

func TestWhoWaitsAndWhoDoesnt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOffice(t, a, b)
		o.hang[a] = true // until its time is over
		o.notify("x")
		time.Sleep(time.Second)
		o.want(t, "a x", "b x") // b doesn't wait for a
		o.notify("y")
		o.want(t, "b y") // one at a time for a
		time.Sleep(20 * time.Second)
		o.want(t, "a y")

		// A corrected channel is tried at once, and then everything that waits for it.
		o.hang[a] = false
		if _, err := o.UpdateChannel(t.Context(), o.channels[a], hook(a)); err != nil {
			t.Fatal(err)
		}
		o.want(t, "a x", "a y")

		// Nothing goes to a channel that is off, or about an alert that is gone.
		o.fail(a, ErrDeliveryFailed)
		o.fail(b, ErrDeliveryFailed)
		alert := o.notify("z")
		synctest.Wait()
		off := hook(b)
		off.Enabled = false
		if _, err := o.UpdateChannel(t.Context(), o.channels[b], off); err != nil {
			t.Fatal(err)
		}
		if err := o.DeleteAlert(t.Context(), ServerAlerts, alert.ID); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		o.got = nil
		time.Sleep(48 * time.Hour)
		o.want(t)
		if len(o.queue)+len(o.outcomes) > 0 {
			t.Errorf("something is left: %v %v", o.queue, o.outcomes)
		}
	})
}

func TestAClockThatWentBackDoesntHoldMessages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOffice(t, a)
		o.fail(a, ErrDeliveryFailed)
		o.now = func() time.Time { return time.Now().Add(5 * 365 * 24 * time.Hour) }
		o.notify("x")
		o.want(t, "a x")
		o.Close()
		o.start() // with the right time
		o.want(t, "a x")
	})
}

// Deleting an account deletes its alerts, without telling this package.
func TestAnAlertThatIsGoneIsntSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOffice(t, a)
		o.fail(a, ErrDeliveryFailed)
		o.notify("x")
		o.want(t, "a x")
		o.exec("DELETE FROM alerts")
		time.Sleep(48 * time.Hour)
		o.want(t)
	})
}

func TestEverythingGoesOutOnceAChannelWorksAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOffice(t, a)
		o.fail(a, ErrDeliveryFailed)
		o.notify("old")
		time.Sleep(3 * time.Hour) // the next try is far away
		o.want(t, slices.Repeat([]string{"a old"}, 5)...)
		o.fail(a, nil)
		o.notify("new")
		o.want(t, "a new", "a old")
	})
}

// unreliable is a database that can't be read for a while.
type unreliable struct {
	store.DBTX
	broken atomic.Bool
}

func (u *unreliable) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if u.broken.Load() {
		return nil, errors.New("disk I/O error")
	}
	return u.DBTX.QueryContext(ctx, query, args...)
}

func TestWaitingMessagesAreReadLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOffice(t, a)
		o.fail(a, ErrDeliveryFailed)
		o.notify("x")
		o.want(t, "a x")
		o.Close()
		o.fail(a, nil)

		o.Service = New(o.db, &live.Hub{})
		o.build = o.open
		reader := &unreliable{DBTX: o.db.Read()}
		reader.broken.Store(true)
		o.read = store.New(reader)
		o.Resume(t.Context())
		time.Sleep(30 * time.Second)
		synctest.Wait()
		o.want(t)
		reader.broken.Store(false)
		time.Sleep(time.Minute)
		o.want(t, "a x")
	})
}
