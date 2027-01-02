package hostd

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/lists"
)

const (
	// A list that is older is loaded again before it decides anything.
	listIsNew = time.Hour
	// GitHub limits how often one address may ask.
	shortestPause = time.Minute
	longestPause  = time.Hour // after it has refused again and again
	longestLook   = 45 * time.Second
)

// Lists is where the lists of versions and apps are. See the package lists.
type Lists struct {
	Folder string
	Load   func(context.Context) error // returns when somebody has tried it, or nil
	Pause  time.Duration               // at least, between two looks

	mu     sync.Mutex // one look at a time
	looked time.Time
	rest   time.Duration // instead of Pause, while GitHub refuses
	silent bool          // the program didn't run at the last look
}

// ListsOnServer are loaded by a program that systemd starts, because acasa-hostd has
// no internet and can't start units. dir is the folder of acasa-hostd.
func ListsOnServer(dir string) *Lists {
	return &Lists{Folder: lists.Folder, Pause: shortestPause, Load: func(ctx context.Context) error {
		before := lists.Looked(lists.Folder)
		if err := os.WriteFile(filepath.Join(dir, lists.Ask), []byte(time.Now().Format(time.RFC3339Nano)+"\n"), 0o600); err != nil {
			return err
		}
		ctx, stop := context.WithTimeout(ctx, longestLook)
		defer stop()
		for lists.Looked(lists.Folder).Equal(before) {
			select {
			case <-ctx.Done():
				return errors.New("it takes too long")
			case <-time.After(100 * time.Millisecond):
			}
		}
		return nil
	}}
}

// ConfigureLists says where the lists are, before the server starts.
func (s *Server) ConfigureLists(l *Lists) { s.lists = l }

// look loads the lists again and waits for the end. What came of it is in the folder.
func (s *Server) look(ctx context.Context) {
	l := s.lists
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.Load == nil || !l.looked.IsZero() && time.Since(l.looked) < max(l.Pause, l.rest) {
		return
	}
	before := lists.Looked(l.Folder)
	if err := l.Load(ctx); err != nil {
		slog.Warn("looking for new versions didn't work", "error", err)
	}
	if ctx.Err() == nil { // else nobody has waited for the end
		l.looked = time.Now()
		l.silent = lists.Looked(l.Folder).Equal(before)
		if lists.Refused(l.Folder) {
			l.rest = min(2*max(l.Pause, l.rest), longestPause)
		} else {
			l.rest = 0
		}
	}
}

// newList returns a list that may decide what gets onto this server.
func (s *Server) newList(ctx context.Context, l lists.List) ([]byte, error) {
	if s.lists == nil {
		return nil, refuse(codes.FailedPrecondition, "LIST_MISSING", "this server doesn't look for new versions")
	}
	text, loaded, err := l.Read(s.lists.Folder)
	if age := s.now().Sub(loaded); err != nil || age < 0 || age >= listIsNew {
		s.look(ctx)
		text, loaded, err = l.Read(s.lists.Folder)
	}
	if err != nil {
		return nil, refuse(codes.Unavailable, "LIST_MISSING", "there is no list from GitHub yet")
	}
	if s.now().Sub(loaded) >= lists.Oldest {
		return nil, refuse(codes.FailedPrecondition, "LIST_ENDED", "GitHub hasn't answered for a week, so the list may be old")
	}
	return text, nil
}

// GetLists implements the contract.
func (s *Server) GetLists(ctx context.Context, req *hostdv1.GetListsRequest) (*hostdv1.GetListsResponse, error) {
	if s.lists == nil {
		return &hostdv1.GetListsResponse{}, nil
	}
	if req.GetLook() {
		s.look(ctx)
	}
	return &hostdv1.GetListsResponse{Versions: s.shownList(lists.Versions), Apps: s.shownList(lists.Apps)}, nil
}

func (s *Server) shownList(l lists.List) *hostdv1.LoadedList {
	text, loaded, err := l.Read(s.lists.Folder)
	if err != nil {
		return nil
	}
	s.lists.mu.Lock()
	silent := s.lists.silent
	s.lists.mu.Unlock()
	return &hostdv1.LoadedList{Text: text, Loaded: timestamppb.New(loaded), Newest: !silent && !loaded.Before(lists.Began(s.lists.Folder))}
}
