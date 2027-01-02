package hostd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/release"
)

const (
	// approvalLifetime is how long the download may take before the admin has to
	// prove again who they are. What has arrived stays.
	approvalLifetime = time.Hour
	// longestStart is far more than unpacking takes. After that, an update that
	// never opened its journal counts as dead.
	longestStart = 10 * time.Minute

	actionApprove = "approve-update"
	actionStart   = "start-update"
	badList       = "release-list" // counts refused lists. It is no account ID
	badArchive    = "release-archive"
)

// approval is the one version that an admin has proved to want. Only memory has
// it, so a restart of acasa-hostd forgets it. It ends early when the admin is
// removed, and when a newer list no longer has the version.
type approval struct {
	version, checksum string
	size              int64
	expires           time.Time
	provenBy          string
}

func (a *approval) about() details { return details{"version": a.version, "sha256": a.checksum} }

func (s *Server) seenFile() string { return filepath.Join(s.dir, channel.SeenFile) }

// hasChannel says whether there can be a newer version for this one at all.
func (s *Server) hasChannel() bool { return channel.Of(s.version) != "" && s.lists != nil }

// planUpdate believes nothing that acasad says: the size and the checksum come from
// the list that acasa-hostd has from our GitHub.
func (s *Server) planUpdate(version string, versions []byte) (plan, error) {
	if s.isInstalling() {
		return plan{}, errUpdateOpen()
	}
	if len(s.appBusy) > 0 {
		return plan{}, refuse(codes.FailedPrecondition, "APP_BUSY", "an app operation is currently running")
	}
	name := channel.Of(s.version)
	if !s.hasChannel() {
		return plan{}, refuse(codes.FailedPrecondition, "NO_CHANNEL", "this version belongs to no channel, or looks for no other")
	}
	seen, err := channel.LoadSeen(s.seenFile(), name)
	if err != nil {
		return plan{}, internal(err)
	}
	l, err := channel.Open(versions, name, seen, s.now())
	if errors.Is(err, channel.ErrOld) {
		return plan{}, refuse(codes.Unavailable, "LIST_OLD", "GitHub still shows an older list, which takes some minutes")
	}
	if err != nil {
		s.recordRefusal(badList, actionApprove, details{"problem": err.Error()})
		return plan{}, errList(err)
	}
	if l.Number != seen {
		if err := channel.SaveSeen(s.seenFile(), name, l.Number); err != nil {
			return plan{}, internal(err)
		}
	}
	s.newestList = l // it can end an approval that is older
	r := l.Offers(version, s.version, channel.Processor)
	if r == nil {
		return plan{}, errNotOffered()
	}
	archive := r.Archives[channel.Processor]
	if err := s.wantSpace(archive.Size); err != nil {
		return plan{}, err
	}
	a := &approval{version: r.Version, checksum: archive.SHA256, size: archive.Size}
	return plan{
		action: actionApprove, about: a.about(),
		allowed: func(string) error {
			if s.isInstalling() {
				return errUpdateOpen()
			}
			if !s.isOffered(a) {
				return errNotOffered()
			}
			return nil
		},
		run: func(provenBy string) error {
			if err := s.keepOnly(a); err != nil {
				return err
			}
			a.provenBy, a.expires = provenBy, s.now().Add(approvalLifetime)
			s.approved = a
			return nil
		},
	}, nil
}

func errNotOffered() error {
	return refuse(codes.NotFound, "NOT_OFFERED", "the list has no such version for this server")
}

// isOffered says whether the newest list still has exactly this archive. The
// version may be withdrawn since the admin saw it.
func (s *Server) isOffered(a *approval) bool {
	r := s.newestList.Offers(a.version, s.version, channel.Processor)
	return r != nil && r.Archives[channel.Processor].SHA256 == a.checksum
}

func errList(err error) error {
	reason := "LIST_UNTRUSTED"
	if errors.Is(err, channel.ErrClock) {
		reason = "LIST_CLOCK"
	}
	return refuse(codes.FailedPrecondition, reason, err.Error())
}

// wantSpace is for the archive and the release in it. "acasa update" looks again,
// and also counts the database, which acasa-hostd has no right to see.
func (s *Server) wantSpace(archive int64) error {
	var disk unix.Statfs_t
	if err := unix.Statfs(s.dir, &disk); err != nil {
		return internal(err)
	}
	if free := int64(disk.Bavail) * int64(disk.Bsize); free < archive+release.MaxSize { //nolint:gosec,unconvert // no disk is that large
		return refuse(codes.ResourceExhausted, "NO_SPACE", fmt.Sprintf("only %d MB are free", free>>20))
	}
	return nil
}

func (s *Server) partFile(a *approval) string {
	return filepath.Join(release.Downloads(s.dir), a.checksum+".part")
}

// keepOnly makes the folder ready for an archive, and deletes all others. What
// has arrived of this one stays, also after an hour or a restart.
func (s *Server) keepOnly(a *approval) error {
	folder := release.Downloads(s.dir)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if path := filepath.Join(folder, e.Name()); a == nil || path != s.partFile(a) {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Server) isInstalling() bool {
	if j, err := release.OpenUpdate(s.updater); err != nil || j != nil {
		return true // a damaged journal is an open update, too
	}
	return !s.installing.IsZero() && s.now().Before(s.installing.Add(longestStart))
}

// current returns the approval while it counts.
func (s *Server) current() *approval {
	if s.approved != nil && (!s.now().Before(s.approved.expires) || !s.isOffered(s.approved)) {
		s.approved = nil
	}
	return s.approved
}

func errNotApproved() error {
	return refuse(codes.FailedPrecondition, "NOT_APPROVED", "no admin has approved an update, or it was too long ago")
}

// GetUpdate implements the contract.
func (s *Server) GetUpdate(context.Context, *hostdv1.GetUpdateRequest) (*hostdv1.GetUpdateResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noteUpdate() // before saying that it no longer runs
	if s.isInstalling() {
		return &hostdv1.GetUpdateResponse{State: hostdv1.UpdateState_UPDATE_STATE_INSTALLING}, nil
	}
	a := s.current()
	if a == nil {
		return &hostdv1.GetUpdateResponse{State: hostdv1.UpdateState_UPDATE_STATE_NONE}, nil
	}
	var received int64
	if info, err := os.Lstat(s.partFile(a)); err == nil {
		received = info.Size()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, internal(err)
	}
	return &hostdv1.GetUpdateResponse{
		State: hostdv1.UpdateState_UPDATE_STATE_APPROVED, Version: a.version, Size: a.size,
		Received: received, ExpiresAt: timestamppb.New(a.expires),
	}, nil
}

// CancelUpdate implements the contract. It needs no proof: whoever downloads can
// stop doing so anyway.
func (s *Server) CancelUpdate(context.Context, *hostdv1.CancelUpdateRequest) (*hostdv1.CancelUpdateResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isInstalling() {
		return nil, errUpdateOpen()
	}
	s.approved = nil
	if err := s.keepOnly(nil); err != nil {
		return nil, internal(err)
	}
	return &hostdv1.CancelUpdateResponse{}, nil
}

// SendRelease implements the contract. It holds the lock only for moments,
// because a download can take an hour.
func (s *Server) SendRelease(stream grpc.ClientStreamingServer[hostdv1.SendReleaseRequest, hostdv1.SendReleaseResponse]) error {
	a, err := s.beginReceiving()
	if err != nil {
		return err
	}
	defer s.endReceiving()
	f, err := os.OpenFile(s.partFile(a), os.O_RDWR|os.O_CREATE|os.O_APPEND|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return internal(err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return internal(err)
	}
	have := info.Size()
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.Join(err, f.Sync()) // it goes on later
		}
		if err := s.stillApproved(a); err != nil {
			return err
		}
		if req.GetOffset() != have {
			return refuse(codes.OutOfRange, "WRONG_OFFSET", fmt.Sprintf("%d bytes are here", have))
		}
		if have+int64(len(req.GetData())) > a.size {
			return s.refuseArchive(a, "TOO_LONG", "it is longer than the list says")
		}
		n, err := f.Write(req.GetData())
		have += int64(n)
		if err != nil {
			if errors.Is(err, unix.ENOSPC) {
				return refuse(codes.ResourceExhausted, "NO_SPACE", err.Error())
			}
			return internal(err)
		}
	}
	if err := f.Sync(); err != nil {
		return internal(err)
	}
	if have < a.size {
		return stream.SendAndClose(&hostdv1.SendReleaseResponse{})
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, io.NewSectionReader(f, 0, a.size)); err != nil {
		return internal(err)
	}
	if hex.EncodeToString(sum.Sum(nil)) != a.checksum {
		return s.refuseArchive(a, "WRONG_CHECKSUM", "it isn't what the list says")
	}
	if err := s.install(a); err != nil {
		return err
	}
	return stream.SendAndClose(&hostdv1.SendReleaseResponse{Started: true})
}

func (s *Server) beginReceiving() (*approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isInstalling() {
		return nil, errUpdateOpen()
	}
	a := s.current()
	if a == nil {
		return nil, errNotApproved()
	}
	if s.receiving {
		return nil, refuse(codes.Aborted, "BUSY", "somebody sends it already")
	}
	s.receiving = true
	return a, nil
}

func (s *Server) endReceiving() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.receiving = false
}

func (s *Server) stillApproved(a *approval) error {
	select {
	case <-s.stopping:
		return refuse(codes.Unavailable, "STOPPING", "acasa-hostd is stopping")
	default:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current() != a {
		return errNotApproved()
	}
	return nil
}

// refuseArchive deletes what has arrived, because no byte of it can be trusted.
func (s *Server) refuseArchive(a *approval, reason, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	about := a.about()
	about["problem"] = message
	s.recordRefusal(badArchive, actionStart, about)
	if err := removeFile(s.partFile(a)); err != nil {
		return internal(err)
	}
	return refuse(codes.DataLoss, reason, message)
}

// install starts the update. acasa-hostd itself will be replaced by it, so
// another service does the work.
func (s *Server) install(a *approval) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current() != a {
		return errNotApproved()
	}
	if s.isInstalling() {
		return errUpdateOpen()
	}
	if len(s.appBusy) > 0 {
		return refuse(codes.FailedPrecondition, "APP_BUSY", "an app operation is currently running")
	}
	s.approved = nil // one attempt
	_, err := s.record(actionStart, a.provenBy, a.about(), func() error {
		if err := release.Replace(s.partFile(a), release.Archive(s.dir, a.version)); err != nil {
			return err
		}
		// It must not end because acasad goes away.
		if err := s.startUpdate(context.Background()); err != nil {
			return errors.Join(err, removeFile(release.Archive(s.dir, a.version)))
		}
		s.installing = s.now()
		return nil
	})
	if err != nil {
		slog.Error("the update can't start", "version", a.version, "error", err)
	}
	return err
}
