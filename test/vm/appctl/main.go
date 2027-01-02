// Command appctl is a test-only gRPC client used inside VM tests to exercise
// acasa-hostd's curated app lifecycle RPCs before acasad's store UI is wired.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/catalogue/testsign"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/lists"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("appctl", flag.ContinueOnError)
	sock := fs.String("socket", "/run/acasa/hostd.sock", "hostd Unix socket")
	badSig := fs.Bool("bad-sig", false, "corrupt catalogue signature for install")
	deleteData := fs.Bool("delete-data", false, "delete app data on remove")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return errors.New("usage: appctl [flags] <install|start|stop|remove|get> <app-id> [args...]")
	}
	cmd, appID := rest[0], rest[1]

	conn, err := grpc.NewClient("unix://"+*sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	client := hostdv1.NewHostServiceClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Minute)
	defer cancel()

	switch cmd {
	case "install":
		if len(rest) != 6 {
			return errors.New("usage: appctl install <app-id> <version> <seq> <manifest.json> <compose.yaml>")
		}
		version := rest[2]
		seq, err := strconv.ParseUint(rest[3], 10, 64)
		if err != nil {
			return err
		}
		mRaw, err := os.ReadFile(rest[4]) //nolint:gosec // test helper
		if err != nil {
			return err
		}
		cRaw, err := os.ReadFile(rest[5]) //nolint:gosec // test helper
		if err != nil {
			return err
		}
		envRaw, err := testsign.SignRelease(seq, appID, version, mRaw, cRaw, time.Now().UTC())
		if err != nil {
			return err
		}
		if *badSig {
			var env map[string]any
			if err := json.Unmarshal(envRaw, &env); err != nil {
				return err
			}
			env["signature"] = "00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000"
			envRaw, err = json.Marshal(env)
			if err != nil {
				return err
			}
		}
		// As if GitHub had this list. Only root can write there.
		if err := errors.Join(os.MkdirAll(lists.Folder, 0o700), lists.Apps.Put(lists.Folder, envRaw)); err != nil {
			return err
		}
		res, err := client.InstallApp(ctx, &hostdv1.InstallAppRequest{
			AppId:        appID,
			Version:      version,
			ManifestJson: mRaw,
			ComposeYaml:  cRaw,
		})
		if err != nil {
			return formatRPCError(err)
		}
		fmt.Printf("port=%d\n", res.GetHostPort())
		return nil

	case "start":
		res, err := client.StartApp(ctx, &hostdv1.StartAppRequest{AppId: appID})
		if err != nil {
			return formatRPCError(err)
		}
		fmt.Printf("port=%d\n", res.GetHostPort())
		return nil

	case "stop":
		if _, err := client.StopApp(ctx, &hostdv1.StopAppRequest{AppId: appID}); err != nil {
			return formatRPCError(err)
		}
		fmt.Println("stopped")
		return nil

	case "remove":
		if _, err := client.RemoveApp(ctx, &hostdv1.RemoveAppRequest{AppId: appID, DeleteData: *deleteData}); err != nil {
			return formatRPCError(err)
		}
		fmt.Println("removed")
		return nil

	case "get":
		res, err := client.GetApp(ctx, &hostdv1.GetAppRequest{AppId: appID})
		if err != nil {
			return formatRPCError(err)
		}
		out, err := json.Marshal(map[string]any{
			"app_id":           res.GetAppId(),
			"version":          res.GetVersion(),
			"host_port":        res.GetHostPort(),
			"state":            res.GetState().String(),
			"docker_available": res.GetDockerAvailable(),
			"ever_finished":    res.GetEverFinished(),
		})
		if err != nil {
			return err
		}
		fmt.Println(string(out))
		return nil

	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func formatRPCError(err error) error {
	st := status.Convert(err)
	reason := ""
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			reason = info.GetReason()
		}
	}
	if reason != "" {
		return fmt.Errorf("rpc %s %s: %s", st.Code(), reason, st.Message())
	}
	return fmt.Errorf("rpc %s: %s", st.Code(), st.Message())
}
