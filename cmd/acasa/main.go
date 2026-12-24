// Command acasa is the command line for the person who runs the server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

const (
	defaultHostSocket = "/run/acasa/hostd.sock"
	rpcTimeout        = 10 * time.Second
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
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
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "acasa admin reset takes no positional arguments")
		return 2
	}
	if err := resetAdmins(ctx, socket, stdout, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func resetAdmins(ctx context.Context, socket string, stdout, stderr io.Writer) error {
	if _, err := os.Stat(socket); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("acasa-hostd is not running (socket %s does not exist)", socket)
		}
		if errors.Is(err, fs.ErrPermission) {
			return errors.New("permission denied; run this command as root: sudo acasa admin reset")
		}
		return fmt.Errorf("cannot inspect %s: %w", socket, err)
	}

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
		if ok && st.Code() == codes.PermissionDenied {
			return errors.New("acasa-hostd refused the reset: run as root with sudo acasa admin reset")
		}
		if ok && st.Code() == codes.Unavailable {
			return fmt.Errorf("could not reach acasa-hostd at %s: %s", socket, st.Message())
		}
		return fmt.Errorf("admin reset failed: %w", err)
	}

	_, _ = fmt.Fprintln(stdout, "All admin passwords were removed and active admin sessions will end.")
	_, _ = fmt.Fprintf(stdout, "Setup code: %s\n", resp.GetSetupCode())
	_, _ = fmt.Fprintln(stdout, "Open acasa in your browser and enter this code to set a new admin password.")
	if resp.GetAuditIncomplete() {
		_, _ = fmt.Fprintln(stderr, "warning: the reset succeeded, but its result could not be written to the audit log")
	}
	return nil
}
