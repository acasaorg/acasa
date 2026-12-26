package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

const (
	defaultHostSocket = "/run/acasa/hostd.sock"
	adminRPCTimeout   = 10 * time.Second
)

func runAdmin(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 || args[0] != "reset" {
		_, _ = fmt.Fprintln(stderr, "usage: acasa admin reset [--host-socket path]")
		return 2
	}
	return runAdminReset(ctx, args[1:], stdout, stderr)
}

func runAdminReset(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("admin reset", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var socket string
	fs.StringVar(&socket, "host-socket", defaultHostSocket, "Unix socket of acasa-hostd")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "acasa admin reset takes no positional arguments")
		return 2
	}
	if socket == "" {
		_, _ = fmt.Fprintln(stderr, "--host-socket must not be empty")
		return 2
	}
	if err := resetAdmins(ctx, socket, stdout, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func dialHostd(ctx context.Context, socket, cmdHint string) (*grpc.ClientConn, error) {
	info, err := os.Stat(socket)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("acasa-hostd is not running (socket %s does not exist); start acasa-hostd and try again", socket)
		}
		if isPermErr(err) {
			return nil, fmt.Errorf("permission denied; run this command as root: %s", cmdHint)
		}
		return nil, fmt.Errorf("cannot inspect %s: %w", socket, err)
	}
	if info.Mode().Type() != fs.ModeSocket {
		return nil, fmt.Errorf("%s is not a Unix socket; check --host-socket", socket)
	}

	// Probe the Unix socket directly first so EACCES on connect() or ECONNREFUSED
	// on a stale socket gives clear guidance instead of raw gRPC transport text.
	dialCtx, dialCancel := context.WithTimeout(ctx, adminRPCTimeout)
	defer dialCancel()
	var d net.Dialer
	probe, err := d.DialContext(dialCtx, "unix", socket)
	if err != nil {
		if isPermErr(err) {
			return nil, fmt.Errorf("permission denied; run this command as root: %s", cmdHint)
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("acasa-hostd is not running (nothing is listening on %s); start acasa-hostd and try again", socket)
		}
		return nil, fmt.Errorf("could not connect to acasa-hostd at %s: %w", socket, err)
	}
	_ = probe.Close()

	absSocket, err := filepath.Abs(socket)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient("unix:"+absSocket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("connect to acasa-hostd: %w", err)
	}
	return conn, nil
}

func resetAdmins(ctx context.Context, socket string, stdout, stderr io.Writer) error {
	conn, err := dialHostd(ctx, socket, "sudo acasa admin reset")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	callCtx, cancel := context.WithTimeout(ctx, adminRPCTimeout)
	defer cancel()
	resp, err := hostdv1.NewHostServiceClient(conn).ResetAdmins(callCtx, &hostdv1.ResetAdminsRequest{})
	if err != nil {
		st, ok := status.FromError(err)
		if ok {
			switch st.Code() {
			case codes.PermissionDenied:
				return errors.New("acasa-hostd refused the reset: run as root with sudo acasa admin reset")
			case codes.DeadlineExceeded:
				return errors.New("acasa-hostd did not answer in time; the reset may still have completed — run sudo acasa admin reset again to get a fresh setup code")
			case codes.Unavailable:
				return fmt.Errorf("could not reach acasa-hostd at %s; check that acasa-hostd is running and try again", socket)
			default:
				return fmt.Errorf("admin reset failed: %s", st.Message())
			}
		}
		return fmt.Errorf("admin reset failed: %w", err)
	}

	code := resp.GetSetupCode()
	if code == "" {
		return errors.New("acasa-hostd completed the reset without returning a setup code; run sudo acasa admin reset again")
	}
	if _, err := fmt.Fprintf(stdout, "All admin passwords were removed and active admin sessions will end.\nSetup code: %s\nOpen acasa in your browser and enter this code to set a new admin password.\n", code); err != nil {
		return fmt.Errorf("admin passwords were reset, but the setup code could not be written (%w); run sudo acasa admin reset again to generate a new code", err)
	}
	if resp.GetAuditIncomplete() {
		_, _ = fmt.Fprintln(stderr, "warning: the reset succeeded, but it could not be written to the audit log, /var/lib/acasa/hostd/audit.jsonl. Until that file can be written again, admins cannot be added, changed or removed. This says why: journalctl -u acasa-hostd")
	}
	if resp.GetUpdateJournalDamaged() {
		_, _ = fmt.Fprintln(stderr, "warning: the reset succeeded, but the journal of an update, /var/lib/acasa/updater/journal.json, is damaged. Repair it before you restart the server, because acasa will not start with it. If you put back the old data by hand, the old admins come back with it: then run sudo acasa admin reset again. This says more: sudo acasa doctor")
	}
	return nil
}

func isPermErr(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)
}
