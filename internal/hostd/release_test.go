package hostd

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/channel/testsign"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/lists"
	"github.com/acasaorg/acasa/internal/release"
)

// archive is what the website has. acasa-hostd never looks inside.
var archive = func() []byte {
	text := make([]byte, 100_000)
	_, _ = rand.Read(text)
	return text
}()

func (h *host) list(number uint64, change func(*channel.List)) []byte {
	sum := sha256.Sum256(archive)
	good := map[string]channel.Archive{channel.Processor: {Size: int64(len(archive)), SHA256: hex.EncodeToString(sum[:])}}
	news := map[string]string{"en": "New."}
	l := channel.List{
		Number: number, Channel: "stable", Made: h.clock, Ends: h.clock.Add(30 * 24 * time.Hour), Withdrawn: []string{"v1.0.5"},
		Releases: []channel.Release{
			{Version: "v1.1.0", Archives: good, News: news},
			{Version: "v1.0.5", Archives: good, News: news},
			{Version: "v0.9.0", Archives: good, News: news},
			{Version: "v2.0.0", From: "v1.1.0", Archives: good, News: news},
		},
	}
	if change != nil {
		change(&l)
	}
	return testsign.File(1, l)
}

// gives puts a list where acasa-hostd has the ones from GitHub.
func gives(t *testing.T, s *Server, l lists.List, text []byte) {
	t.Helper()
	if err := l.Put(s.lists.Folder, text); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(s.lists.Folder, "*"))
	for _, file := range files {
		err = errors.Join(err, os.Chtimes(file, s.now(), s.now()))
	}
	if err != nil {
		t.Fatal(err)
	}
}

// update asks for a version while GitHub has this list.
func (h *host) update(list []byte, version string) *hostdv1.MakePlanRequest {
	h.t.Helper()
	gives(h.t, h.server, lists.Versions, list)
	return updateTo(version)
}

func updateTo(version string) *hostdv1.MakePlanRequest {
	return &hostdv1.MakePlanRequest{Action: &hostdv1.MakePlanRequest_UpdateAcasa{UpdateAcasa: &hostdv1.UpdateAcasa{Version: version}}}
}

// do makes a plan and proves it.
func (h *host) do(req *hostdv1.MakePlanRequest, proof *hostdv1.ConfirmPlanRequest) error {
	h.t.Helper()
	id, err := h.makePlan(req)
	h.want("", err)
	return h.confirm(id, proof)
}

func (h *host) approve() {
	h.t.Helper()
	id, err := h.makePlan(h.update(h.list(7, nil), "v1.1.0"))
	h.want("", err)
	h.want("", h.confirm(id, withPassword(ana, anaPassword)))
}

// deliver sends some bytes, as acasad does.
func (h *host) deliver(offset int, data []byte) (started bool, err error) {
	h.t.Helper()
	stream, err := h.client.SendRelease(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	for len(data) > 0 && err == nil {
		part := data[:min(len(data), 32<<10)]
		err = stream.Send(&hostdv1.SendReleaseRequest{Offset: int64(offset), Data: part})
		data, offset = data[len(part):], offset+len(part)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		h.t.Fatal(err)
	}
	res, err := stream.CloseAndRecv()
	return res.GetStarted(), err
}

func (h *host) state() *hostdv1.GetUpdateResponse {
	h.t.Helper()
	res, err := h.client.GetUpdate(h.t.Context(), &hostdv1.GetUpdateRequest{})
	h.want("", err)
	return res
}

func (h *host) logged(action, result string) (n int) {
	h.t.Helper()
	res, err := h.client.ListAuditEntries(h.t.Context(), &hostdv1.ListAuditEntriesRequest{})
	h.want("", err)
	for _, e := range res.GetEntries() {
		if e.GetAction() == action && e.GetResult() == result {
			n++
		}
	}
	return n
}

func TestAnApprovedUpdate(t *testing.T) {
	h := claimed(t)
	_, err := h.deliver(0, archive)
	h.want("NOT_APPROVED", err)
	h.approve()
	if s := h.state(); s.GetState() != hostdv1.UpdateState_UPDATE_STATE_APPROVED || s.GetVersion() != "v1.1.0" || s.GetSize() != int64(len(archive)) || s.GetReceived() != 0 {
		t.Errorf("approved: %v", s)
	}

	// The connection breaks, and the download goes on later.
	if started, err := h.deliver(0, archive[:40_000]); err != nil || started {
		t.Fatal(started, err)
	}
	if s := h.state(); s.GetReceived() != 40_000 {
		t.Errorf("a part is here: %v", s)
	}
	_, err = h.deliver(0, archive)
	h.want("WRONG_OFFSET", err)
	started, err := h.deliver(40_000, archive[40_000:])
	if err != nil || !started || h.updates != 1 {
		t.Fatal(started, err, h.updates)
	}
	if text, err := os.ReadFile(release.Archive(h.dir, "v1.1.0")); err != nil || !bytes.Equal(text, archive) {
		t.Errorf("the archive: %d bytes, %v", len(text), err)
	}
	if path, version, err := release.Downloaded(h.dir); err != nil || version != "v1.1.0" || path != release.Archive(h.dir, version) {
		t.Errorf("found %s %s, %v", path, version, err)
	}
	if s := h.state(); s.GetState() != hostdv1.UpdateState_UPDATE_STATE_INSTALLING {
		t.Errorf("started: %v", s)
	}
	_, err = h.deliver(0, archive)
	h.want("UPDATE_OPEN", err)
	_, err = h.makePlan(h.update(h.list(7, nil), "v1.1.0"))
	h.want("UPDATE_OPEN", err)
	_, err = h.client.CancelUpdate(t.Context(), &hostdv1.CancelUpdateRequest{})
	h.want("UPDATE_OPEN", err)
	if h.logged(actionApprove, resultDone) != 1 || h.logged(actionStart, resultDone) != 1 {
		t.Error("it isn't in the audit log")
	}
}

func TestAnUpdateThatEnded(t *testing.T) {
	root := t.TempDir()
	dir, updater := filepath.Join(root, "hostd"), filepath.Join(root, "updater")
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Mkdir(updater, 0o700)); err != nil {
		t.Fatal(err)
	}
	code, err := CreateSetupCode(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, dir)
	h.want("", h.claim(code, ana, anaPassword))
	h.approve()
	if started, err := h.deliver(0, archive); err != nil || !started {
		t.Fatal(started, err)
	}
	if err := (release.Result{ID: "one", From: "v1.0.0", To: "v1.1.0", Reason: "it hangs", Time: h.clock}).Save(updater); err != nil {
		t.Fatal(err)
	}
	if s := h.state(); s.GetState() != hostdv1.UpdateState_UPDATE_STATE_NONE || h.logged(actionUpdate, resultFailed) != 1 {
		t.Errorf("after its end: %v", s)
	}
	h.approve() // trying again

	// "acasa update" died without a word.
	if started, err := h.deliver(0, archive); err != nil || !started {
		t.Fatal(started, err)
	}
	h.clock = h.clock.Add(longestStart)
	if s := h.state(); s.GetState() != hostdv1.UpdateState_UPDATE_STATE_NONE {
		t.Errorf("a dead start: %v", s)
	}
}

func TestWhatAcasaHostdDoesNotApprove(t *testing.T) {
	h := claimed(t)
	h.approve() // it knows the list with the number 7 now
	for name, c := range map[string]struct {
		list    []byte
		version string
		want    string
	}{
		"nothing":               {nil, "v1.1.0", "LIST_MISSING"},
		"one byte changed":      {bytes.Replace(h.list(8, nil), []byte("content\":\"ey"), []byte("content\":\"ez"), 1), "v1.1.0", "LIST_UNTRUSTED"},
		"an older list":         {h.list(6, nil), "v1.1.0", "LIST_UNTRUSTED"},
		"another channel":       {h.list(8, func(l *channel.List) { l.Channel = "beta" }), "v1.1.0", "LIST_UNTRUSTED"},
		"past its end":          {h.list(8, func(l *channel.List) { l.Ends = h.clock }), "v1.1.0", "LIST_ENDED"},
		"from the future":       {h.list(8, func(l *channel.List) { l.Made = h.clock.Add(48 * time.Hour) }), "v1.1.0", "LIST_CLOCK"},
		"an older version":      {h.list(7, nil), "v0.9.0", "NOT_OFFERED"},
		"a withdrawn version":   {h.list(7, nil), "v1.0.5", "NOT_OFFERED"},
		"a version too far":     {h.list(7, nil), "v2.0.0", "NOT_OFFERED"},
		"a version that is not": {h.list(7, nil), "v1.1.1", "NOT_OFFERED"},
		"another processor": {h.list(7, func(l *channel.List) {
			l.Releases[0].Archives = map[string]channel.Archive{"other": l.Releases[0].Archives[channel.Processor]}
		}), "v1.1.0", "NOT_OFFERED"},
	} {
		_, err := h.makePlan(h.update(c.list, c.version))
		if got := reason(err); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	if h.logged(actionApprove, resultRefused)+h.logged(actionApprove, resultLocked) == 0 {
		t.Error("a refused list isn't in the audit log")
	}

	// Seeing a list is enough to refuse all older ones, also after a restart.
	_, err := h.makePlan(h.update(h.list(8, nil), ""))
	h.want("NOT_OFFERED", err)
	_, err = h.makePlan(h.update(h.list(7, nil), "v1.1.0"))
	h.want("LIST_UNTRUSTED", err)
	h = h.again()
	_, err = h.makePlan(h.update(h.list(7, nil), "v1.1.0"))
	h.want("LIST_UNTRUSTED", err)
	h.server.version = "v1.0.0-0.20261224-abc"
	_, err = h.makePlan(h.update(h.list(9, nil), "v1.1.0"))
	h.want("NO_CHANNEL", err)
}

func TestAnUpdateNeedsProof(t *testing.T) {
	h := claimed(t)
	id, err := h.makePlan(h.update(h.list(7, nil), "v1.1.0"))
	h.want("", err)
	h.want("WRONG_PROOF", h.confirm(id, withPassword(ana, ionPassword)))
	_, err = h.deliver(0, archive)
	h.want("NOT_APPROVED", err)
	h.want("PLAN_GONE", h.confirm(id, withPassword(ana, anaPassword)))

	// The list ends between the plan and the proof.
	id, err = h.makePlan(h.update(h.list(7, func(l *channel.List) { l.Ends = h.clock.Add(time.Minute) }), "v1.1.0"))
	h.want("", err)
	h.clock = h.clock.Add(2 * time.Minute)
	h.want("LIST_ENDED", h.confirm(id, withPassword(ana, anaPassword)))
}

// acasad was taken over, and sends something else than the admin has approved.
func TestAnotherArchive(t *testing.T) {
	h := claimed(t)
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"one byte changed": {append(bytes.Clone(archive[:len(archive)-1]), archive[len(archive)-1]^1), "WRONG_CHECKSUM"},
		"one byte more":    {append(bytes.Clone(archive), 0), "TOO_LONG"},
		"much more":        {bytes.Repeat(archive, 5), "TOO_LONG"},
	} {
		h.approve()
		started, err := h.deliver(0, c.data)
		if got := reason(err); got != c.want || started {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
		if s := h.state(); s.GetReceived() != 0 {
			t.Errorf("%s: %d bytes stay", name, s.GetReceived())
		}
	}
	if h.updates != 0 {
		t.Error("it started")
	}
	if h.logged(actionStart, resultRefused) == 0 {
		t.Error("it isn't in the audit log")
	}
	// The right one still works, without another password.
	if started, err := h.deliver(0, archive); err != nil || !started {
		t.Error(started, err)
	}
}

func TestAnApprovalEnds(t *testing.T) {
	ended := map[string]func(h *host) *host{
		"after an hour": func(h *host) *host { h.clock = h.clock.Add(approvalLifetime); return h },
		"by a restart":  func(h *host) *host { return h.again() },
		"by the admin": func(h *host) *host {
			_, err := h.client.CancelUpdate(h.t.Context(), &hostdv1.CancelUpdateRequest{})
			h.want("", err)
			return h
		},
		"by a reset of the admins": func(h *host) *host {
			_, err := h.client.ResetAdmins(h.t.Context(), &hostdv1.ResetAdminsRequest{})
			h.want("", err)
			return h
		},
	}
	ended["by removing the admin who gave it"] = func(h *host) *host {
		h.want("", h.do(addAdmin(ion, ionPassword), withPassword(ana, anaPassword)))
		h.want("", h.do(removeAdmin(ana), withPassword(ion, ionPassword)))
		return h
	}
	// acasad shows each new list, and asks for no version.
	newer := func(change func(l *channel.List)) func(h *host) *host {
		return func(h *host) *host {
			_, err := h.makePlan(h.update(h.list(8, change), ""))
			h.want("NOT_OFFERED", err)
			return h
		}
	}
	ended["by a newer list that withdraws it"] = newer(func(l *channel.List) { l.Withdrawn = append(l.Withdrawn, "v1.1.0") })
	ended["by a newer list with another archive"] = newer(func(l *channel.List) {
		l.Releases[0].Archives = map[string]channel.Archive{channel.Processor: {Size: 5, SHA256: strings.Repeat("a", 64)}}
	})
	for name, end := range ended {
		h := claimed(t)
		h.approve()
		if _, err := h.deliver(0, archive[:50_000]); err != nil {
			t.Fatal(err)
		}
		h = end(h)
		if _, err := h.deliver(50_000, archive[50_000:]); reason(err) != "NOT_APPROVED" || h.updates != 0 {
			t.Errorf("%s: %v", name, err)
		}
		if strings.HasPrefix(name, "by a newer list") || strings.HasPrefix(name, "by removing") || name == "by a reset of the admins" {
			continue // ana can't approve it again
		}
		// With another proof, it goes on where it was, unless the admin stopped it.
		want := int64(50_000)
		if strings.HasSuffix(name, "admin") {
			want = 0
		}
		h.approve()
		if got := h.state().GetReceived(); got != want {
			t.Errorf("%s: %d bytes are left, want %d", name, got, want)
		}
	}
}

func TestAnUpdateThatCannotStart(t *testing.T) {
	h := claimed(t)
	h.startFails = errors.New("systemd says no")
	h.approve()
	_, err := h.deliver(0, archive)
	h.want("FAILED", err)
	if s := h.state(); s.GetState() != hostdv1.UpdateState_UPDATE_STATE_NONE || h.logged(actionStart, resultFailed) != 1 {
		t.Errorf("got %v", s)
	}
	if _, err := os.Stat(release.Archive(h.dir, "v1.1.0")); err == nil {
		t.Error("the archive stays")
	}
}

func TestAnApprovalThatStays(t *testing.T) {
	h := claimed(t)
	h.want("", h.do(addAdmin(ion, ionPassword), withPassword(ana, anaPassword)))
	h.approve()
	h.want("", h.do(removeAdmin(ion), withPassword(ana, anaPassword)))
	_, err := h.makePlan(h.update(h.list(8, nil), ""))
	h.want("NOT_OFFERED", err)
	if started, err := h.deliver(0, archive); err != nil || !started {
		t.Error(started, err)
	}
}

// A plan can wait for its proof while a newer list arrives.
func TestAPlanForAWithdrawnVersion(t *testing.T) {
	h := claimed(t)
	id, err := h.makePlan(h.update(h.list(7, nil), "v1.1.0"))
	h.want("", err)
	_, err = h.makePlan(h.update(h.list(8, func(l *channel.List) { l.Withdrawn = append(l.Withdrawn, "v1.1.0") }), ""))
	h.want("NOT_OFFERED", err)
	h.want("NOT_OFFERED", h.confirm(id, withPassword(ana, anaPassword)))
	_, err = h.deliver(0, archive)
	h.want("NOT_APPROVED", err)
}

func TestWithoutAReleaseKey(t *testing.T) {
	h := claimed(t)
	h.server.releaseKey = nil
	_, err := h.makePlan(h.update(h.list(7, nil), "v1.1.0"))
	h.want("NO_CHANNEL", err)
	if h.logged(actionApprove, resultRefused) != 0 {
		t.Error("it read the list")
	}
}

// The approval counts for each part, and not only when the download begins.
func TestAnApprovalEndsDuringTheDownload(t *testing.T) {
	h := claimed(t)
	h.approve()
	stream, err := h.client.SendRelease(t.Context())
	h.want("", err)
	h.want("", stream.Send(&hostdv1.SendReleaseRequest{Data: archive[:10_000]}))
	for end := time.Now().Add(10 * time.Second); h.state().GetReceived() != 10_000; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the first part never arrives")
		}
	}
	_, err = h.client.CancelUpdate(t.Context(), &hostdv1.CancelUpdateRequest{})
	h.want("", err)
	h.want("", stream.Send(&hostdv1.SendReleaseRequest{Offset: 10_000, Data: archive[10_000:20_000]}))
	// It doesn't wait for the end of the download.
	h.want("NOT_APPROVED", stream.RecvMsg(&hostdv1.SendReleaseResponse{}))
}
