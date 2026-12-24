// Command acasa is the command line for the person who runs the server.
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

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/service"
)

const (
	defaultHostSocket = "/run/acasa/hostd.sock"
	rpcTimeout        = 10 * time.Second
)

func main() {
	ctx, stop := service.Context()
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	switch args[0] {
	case "version":
		if len(args) != 1 {
			printUsage(stderr)
			return 2
		}
		_, _ = fmt.Fprintln(stdout, "acasa", brand.Version())
		return 0
	case "admin":
		if len(args) < 2 || args[1] != "reset" {
			_, _ = fmt.Fprintln(stderr, "usage: acasa admin reset [--host-socket path]")
			return 2
		}
		return runAdminReset(ctx, args[2:], stdout, stderr)
	default:
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage: acasa <version|admin reset> [flags]")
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

func resetAdmins(ctx context.Context, socket string, stdout, stderr io.Writer) error {
	info, err := os.Stat(socket)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("acasa-hostd is not running (socket %s does not exist); start acasa-hostd and try again", socket)
		}
		if isPermErr(err) {
			return errors.New("permission denied; run this command as root: sudo acasa admin reset")
		}
		return fmt.Errorf("cannot inspect %s: %w", socket, err)
	}
	if info.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%s is not a Unix socket; check --host-socket", socket)
	}

	// Probe the Unix socket directly first so EACCES on connect() or ECONNREFUSED
	// on a stale socket gives clear guidance instead of raw gRPC transport text.
	dialCtx, dialCancel := context.WithTimeout(ctx, rpcTimeout)
	defer dialCancel()
	var d net.Dialer
	probe, err := d.DialContext(dialCtx, "unix", socket)
	if err != nil {
		if isPermErr(err) {
			return errors.New("permission denied; run this command as root: sudo acasa admin reset")
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("acasa-hostd is not running (nothing is listening on %s); start acasa-hostd and try again", socket)
		}
		return fmt.Errorf("could not connect to acasa-hostd at %s: %w", socket, err)
	}
	_ = probe.Close()

	absSocket, err := filepath.Abs(socket)
	if err != nil {
		return err
	}
	conn, err := grpc.NewClient("unix:"+absSocket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("connect to acasa-hostd: %w", err)
	}
	defer func() { _ = conn.Close() }()

	callCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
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
		_, _ = fmt.Fprintln(stderr, "warning: the reset succeeded, but its result could not be written to the audit log")
	}
	return nil
}

func isPermErr(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)
}
