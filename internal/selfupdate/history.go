package selfupdate

import (
	"context"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

// hostTime is how long acasa-hostd may take for an answer.
const hostTime = 5 * time.Second

// Result is how an update ended.
type Result struct {
	Number   int64 // in the audit log
	From, To string
	Worked   bool
	Reason   string // why it went back, in English, for somebody who knows servers
	At       time.Time
}

// history reads the ends of all updates from the audit log of acasa-hostd. That
// is the only place that stays right when an update goes back, because acasa.db
// is then an old copy.
type history struct {
	mu    sync.Mutex
	after int64
	went  went
}

type went struct {
	last   *Result
	failed map[string]bool // versions that went back on this server
}

// last returns the number of the newest entry that is known.
func (h *history) last() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.after
}

func (h *history) read(ctx context.Context, host hostdv1.HostServiceClient) (went, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ctx, stop := context.WithTimeout(ctx, hostTime)
	defer stop()
	for {
		res, err := host.ListAuditEntries(ctx, &hostdv1.ListAuditEntriesRequest{After: h.after})
		if err != nil || len(res.GetEntries()) == 0 {
			return h.went, err
		}
		for _, e := range res.GetEntries() {
			h.after = max(h.after, e.GetNumber())
			if e.GetAction() != "update-acasa" {
				continue
			}
			about := e.GetDetails()
			r := &Result{
				Number: e.GetNumber(), From: about["from"], To: about["to"], Worked: e.GetResult() == "done",
				Reason: about["reason"], At: e.GetTime().AsTime(),
			}
			failed := map[string]bool{r.To: !r.Worked} // a new map, because others read the old one
			for version, is := range h.went.failed {
				if version != r.To {
					failed[version] = is
				}
			}
			h.went = went{last: r, failed: failed}
		}
	}
}
