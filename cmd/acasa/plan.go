package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

const planUsage = "usage: acasa plan show [--host-socket path] [--json] <plan-id>"

type planView struct {
	PlanID    string            `json:"plan_id"`
	Action    string            `json:"action"`
	Details   map[string]string `json:"details,omitempty"`
	ExpiresAt time.Time         `json:"expires_at"`
}

func runPlan(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 || args[0] != "show" {
		_, _ = fmt.Fprintln(stderr, planUsage)
		return 2
	}
	return runPlanShow(ctx, args[1:], stdout, stderr)
}

func runPlanShow(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plan show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var socket string
	var asJSON bool
	fs.StringVar(&socket, "host-socket", defaultHostSocket, "Unix socket of acasa-hostd")
	fs.BoolVar(&asJSON, "json", false, "write the plan as JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		_, _ = fmt.Fprintln(stderr, planUsage)
		return 2
	}
	if socket == "" {
		_, _ = fmt.Fprintln(stderr, "--host-socket must not be empty")
		return 2
	}
	if err := showPlan(ctx, socket, fs.Arg(0), asJSON, stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func showPlan(ctx context.Context, socket, planID string, asJSON bool, stdout io.Writer) error {
	conn, err := dialHostd(ctx, socket, "sudo acasa plan show <plan-id>")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	callCtx, cancel := context.WithTimeout(ctx, adminRPCTimeout)
	defer cancel()
	resp, err := hostdv1.NewHostServiceClient(conn).GetPlan(callCtx, &hostdv1.GetPlanRequest{PlanId: planID})
	if err != nil {
		st, ok := status.FromError(err)
		if ok {
			switch st.Code() {
			case codes.PermissionDenied:
				return errors.New("acasa-hostd refused the request: run as root with sudo acasa plan show <plan-id>")
			case codes.NotFound:
				return errors.New("plan does not exist or has expired")
			case codes.DeadlineExceeded:
				return errors.New("acasa-hostd did not answer in time; try again")
			case codes.Unavailable:
				return fmt.Errorf("could not reach acasa-hostd at %s; check that acasa-hostd is running and try again", socket)
			default:
				return fmt.Errorf("could not inspect plan: %s", st.Message())
			}
		}
		return fmt.Errorf("could not inspect plan: %w", err)
	}

	view := planView{
		PlanID:    resp.GetPlanId(),
		Action:    resp.GetAction(),
		Details:   resp.GetDetails(),
		ExpiresAt: resp.GetExpiresAt().AsTime().UTC(),
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(view)
	}

	if _, err := fmt.Fprintf(stdout, "Plan:    %s\nAction:  %s\nExpires: %s\n",
		cleanTerminal(view.PlanID), cleanTerminal(view.Action), view.ExpiresAt.Format(time.RFC3339)); err != nil {
		return err
	}
	if len(view.Details) > 0 {
		if _, err := fmt.Fprintln(stdout, "Details:"); err != nil {
			return err
		}
		for _, k := range slices.Sorted(maps.Keys(view.Details)) {
			if _, err := fmt.Fprintf(stdout, "  %s: %s\n", cleanTerminal(k), cleanTerminal(view.Details[k])); err != nil {
				return err
			}
		}
	}
	return nil
}

// cleanTerminal strips control and bidirectional override characters before
// writing untrusted strings to a terminal.
func cleanTerminal(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}
