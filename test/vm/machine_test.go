// Package vm tries acasa on real systems, each in a virtual machine of its own.
//
// Nothing here touches the computer that it runs on: QEMU runs without root,
// and every disk is a file that disappears with the test.
package vm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	bootTimeout    = 4 * time.Minute
	commandTimeout = 5 * time.Minute
	dialTimeout    = 10 * time.Second
	retryPause     = 200 * time.Millisecond
	systemDisk     = 12 << 30 // the file grows only with what the test writes
)

//go:embed systems.json
var systemsFile []byte

type image struct{ URL, SHA256, SHA512 string }

// onEachSystem runs a scenario on every system in ACASA_VM, one at a time.
func onEachSystem(t *testing.T, scenario func(t *testing.T, system string)) {
	t.Helper()
	names := strings.Fields(os.Getenv("ACASA_VM"))
	if len(names) == 0 {
		t.Skip("runs only through: make vm-test")
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) { scenario(t, name) })
	}
}

// machine is one running virtual machine.
type machine struct {
	t      *testing.T
	ctx    context.Context
	qmp    io.Writer // where QEMU takes orders
	events *bufio.Scanner
	addr   string
	login  *ssh.ClientConfig
	client *ssh.Client
}

// boot starts a fresh system, with empty extra disks of the given sizes.
func boot(t *testing.T, system string, disks ...int64) *machine {
	t.Helper()
	return bootWithMemory(t, system, 1024, disks...)
}

// bootWithMemory starts a fresh system with the requested RAM in MiB.
func bootWithMemory(t *testing.T, system string, memMB int, disks ...int64) *machine {
	t.Helper()
	folder, err := filepath.Abs("../../.dev/vm")
	must(t, err)
	must(t, os.MkdirAll(folder, 0o700))
	disk := download(t, folder, system)

	ctx, stop := context.WithCancel(context.Background()) // t.Context ends before the cleanup
	m := &machine{t: t, ctx: ctx, addr: freeAddress(t)}
	source := "nocloud"
	if system == "debian-12" { // its cloud-init is older, and wants another name
		source = "nocloud-net"
	}
	seed := source + ";s=" + m.seed()
	console := filepath.Join(folder, strings.ReplaceAll(t.Name(), "/", "-")+".log")

	args := []string{
		"-machine", "q35,accel=kvm", "-cpu", "host", "-smp", "2", "-m", fmt.Sprintf("%d", memMB),
		"-nodefaults", "-display", "none", "-vga", "std", // Debian restarts forever without one
		"-serial", "file:" + console,
		"-S", "-qmp", "stdio", // waits until its disk is large enough
		"-device", "virtio-rng-pci",
		"-netdev", "user,id=net,hostfwd=tcp:" + m.addr + "-:22", "-device", "virtio-net-pci,netdev=net",
		"-smbios", "type=1,serial=ds=" + seed,
		"-drive", "if=none,id=system,format=qcow2,snapshot=on,file=" + disk, "-device", "virtio-blk-pci,drive=system",
	}
	for i, size := range disks {
		file := filepath.Join(t.TempDir(), fmt.Sprintf("disk%d", i))
		must(t, os.WriteFile(file, nil, 0o600))
		must(t, os.Truncate(file, size))
		args = append(args, "-drive", fmt.Sprintf("if=none,id=extra%d,format=raw,file=%s", i, file),
			"-device", fmt.Sprintf("virtio-blk-pci,drive=extra%d,serial=extra%d", i, i))
	}
	cmd := exec.CommandContext(ctx, "qemu-system-x86_64", args...)
	cmd.Env = append(os.Environ(), "TMPDIR="+folder) // for what the system writes, and /tmp can be memory
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	var problems bytes.Buffer
	cmd.Stderr = &problems
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	t.Cleanup(func() {
		if t.Failed() {
			if m.client != nil {
				log, _ := m.within(20*time.Second, "journalctl --boot --no-pager --lines 150 --output short-precise --unit 'acasa*' --unit init.scope; journalctl --boot --no-pager --lines 60 --output short-precise --unit docker --unit containerd; docker ps --all --no-trunc; systemctl list-units --all --no-pager --no-legend 'acasa*'", nil)
				t.Logf("The end of the journal:\n%s", log)
			}
			t.Logf("QEMU: %s\nThe end of the console, all of it is in %s:\n%s", problems.String(), console, tail(console, 40))
		}
		stop()
		_ = cmd.Wait()
	})
	m.qmp, m.events = in, bufio.NewScanner(out)
	m.order("qmp_capabilities", nil)
	m.order("block_resize", map[string]any{"device": "system", "size": int64(systemDisk)})
	m.order("cont", nil)
	m.settle()
	return m
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func tail(file string, lines int) string {
	text, err := os.ReadFile(file)
	if err != nil {
		return err.Error()
	}
	all := strings.Split(strings.TrimSpace(string(text)), "\n")
	return strings.Join(all[max(0, len(all)-lines):], "\n")
}

func freeAddress(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	must(t, err)
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

// download keeps the untouched image of a system in folder.
func download(t *testing.T, folder, system string) string {
	t.Helper()
	var systems map[string]image
	must(t, json.Unmarshal(systemsFile, &systems))
	img, ok := systems[system]
	if !ok {
		t.Fatalf("unknown system %q", system)
	}
	file := filepath.Join(folder, path.Base(img.URL))
	if check(file, img) == nil {
		return file
	}
	t.Logf("downloading %s", img.URL)
	part, err := os.Create(file + ".part")
	must(t, err)
	must(t, errors.Join(fetch(t.Context(), img.URL, part), part.Close(), check(part.Name(), img)))
	must(t, os.Rename(part.Name(), file)) //nolint:forbidigo // tests may lose it in a power cut
	return file
}

// check compares a file with the pinned checksum. It does so before every test,
// because the file may come from the cache of an earlier run.
func check(file string, img image) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	sum, want := sha256.New(), img.SHA256
	if img.SHA512 != "" {
		sum, want = sha512.New(), img.SHA512
	}
	if _, err := io.Copy(sum, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != want {
		return fmt.Errorf("%s has the checksum %s, want %s", file, got, want)
	}
	return nil
}

// fetch downloads a file in pieces, eight at a time. The server of Ubuntu gives
// some connections almost nothing for an hour, so a slow piece goes on with a new one.
func fetch(ctx context.Context, url string, to io.WriterAt) error {
	ctx, stop := context.WithTimeoutCause(ctx, 20*time.Minute, errors.New("the download took too long"))
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength <= 0 {
		return fmt.Errorf("%s: %s with %d bytes", url, res.Status, res.ContentLength)
	}
	const size = 8 << 20
	starts := make(chan int64)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for start := range starts {
				for end := min(start+size, res.ContentLength); start < end && ctx.Err() == nil; {
					n, err := piece(ctx, url, to, start, end)
					if start += n; err != nil || n == 0 {
						time.Sleep(retryPause)
					}
				}
			}
		})
	}
	for start := int64(0); start < res.ContentLength; start += size {
		starts <- start
	}
	close(starts)
	workers.Wait()
	return context.Cause(ctx)
}

// piece returns how much it has got, also when it fails.
func piece(ctx context.Context, url string, to io.WriterAt, start, end int64) (int64, error) {
	ctx, stop := context.WithTimeout(ctx, 40*time.Second)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end-1))
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}} // a new connection each time
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusPartialContent {
		return 0, errors.New(res.Status)
	}
	return io.Copy(io.NewOffsetWriter(to, start), io.LimitReader(res.Body, end-start))
}

// seed offers the machine its first settings: a user, and keys for both sides.
func (m *machine) seed() string {
	m.t.Helper()
	newKey := func() (ssh.Signer, string) {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		must(m.t, err)
		signer, err := ssh.NewSignerFromKey(private)
		must(m.t, err)
		block, err := ssh.MarshalPrivateKey(private, "")
		must(m.t, err)
		return signer, string(pem.EncodeToMemory(block))
	}
	mine, _ := newKey()
	host, hostPrivate := newKey()
	public := func(s ssh.Signer) string { return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey()))) }
	m.login = &ssh.ClientConfig{
		User: "tester", Auth: []ssh.AuthMethod{ssh.PublicKeys(mine)},
		HostKeyCallback: ssh.FixedHostKey(host.PublicKey()), HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
	}
	settings, err := json.Marshal(map[string]any{ // JSON is also YAML
		"users": []any{map[string]any{
			"name": "tester", "shell": "/bin/bash", "sudo": "ALL=(ALL) NOPASSWD:ALL", "ssh_authorized_keys": []string{public(mine)},
		}},
		"ssh_keys": map[string]string{"ed25519_private": hostPrivate, "ed25519_public": public(host)},
	})
	must(m.t, err)
	files := map[string]string{
		"/user-data":   "#cloud-config\n" + string(settings),
		"/meta-data":   "instance-id: test\nlocal-hostname: test\n",
		"/vendor-data": "",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		text, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, text)
	}))
	m.t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	must(m.t, err)
	return "http://10.0.2.2:" + port + "/" // how the machine sees this computer
}

// order tells QEMU to do something, and waits until it did.
func (m *machine) order(name string, arguments map[string]any) {
	m.t.Helper()
	order := map[string]any{"execute": name}
	if arguments != nil {
		order["arguments"] = arguments
	}
	must(m.t, json.NewEncoder(m.qmp).Encode(order))
	for m.events.Scan() {
		var answer struct {
			Return json.RawMessage
			Error  *struct{ Desc string }
		}
		must(m.t, json.Unmarshal(m.events.Bytes(), &answer))
		switch {
		case answer.Error != nil:
			m.t.Fatalf("%s: %s", name, answer.Error.Desc)
		case answer.Return != nil:
			return
		}
	}
	m.t.Fatalf("QEMU stopped before %s", name)
}

// settle waits for the first start to end. The system may set up its network
// again meanwhile, and then the connection hangs forever.
func (m *machine) settle() {
	m.t.Helper()
	var last error
	for end := time.Now().Add(bootTimeout); time.Now().Before(end); _ = m.client.Close() {
		m.connect("")
		_, last = m.within(30*time.Second, "cloud-init status --wait >/dev/null || test $? = 2", nil) // 2 is done, with a warning
		if last == nil {
			return
		}
		m.t.Log("connecting again: ", last)
	}
	m.t.Fatalf("cloud-init didn't end: %v", last)
}

// connect signs in, as soon as the machine runs with another boot ID than old.
func (m *machine) connect(old string) {
	m.t.Helper()
	var last error
	for end := time.Now().Add(bootTimeout); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		var client *ssh.Client
		if client, last = m.dial(); last != nil {
			continue
		}
		m.client = client
		var id string
		id, last = m.within(dialTimeout, "cat /proc/sys/kernel/random/boot_id", nil)
		if last == nil && id != old {
			return
		}
		_ = client.Close()
	}
	m.t.Fatalf("the machine didn't start: %v", last)
}

// dial gives up after a while. QEMU accepts a connection also when the system
// behind it doesn't answer yet, and ssh.Dial would then wait forever.
func (m *machine) dial() (*ssh.Client, error) {
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(m.ctx, "tcp", m.addr)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(dialTimeout))
	c, channels, requests, err := ssh.NewClientConn(conn, m.addr, m.login)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(c, channels, requests), nil
}

// try runs a script as root and returns what it printed.
func (m *machine) try(script string) (string, error) {
	return m.within(commandTimeout, script, nil)
}

func (m *machine) within(limit time.Duration, script string, input io.Reader) (string, error) {
	client := m.client
	tooLong := time.AfterFunc(limit, func() { _ = client.Close() })
	defer tooLong.Stop()
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer func() { _ = session.Close() }()
	session.Stdin = input
	// sudo doesn't look into /usr/local/bin everywhere, and ls sorts by language.
	const same = "export PATH=$PATH:/usr/local/bin LC_ALL=C.UTF-8\n"
	out, err := session.CombinedOutput("sudo bash -euo pipefail -c " + quote(same+script))
	text := strings.TrimSpace(string(out))
	if err != nil {
		return text, fmt.Errorf("%s\n%s\n%w", script, text, err)
	}
	return text, nil
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// run is try for scripts that must work.
func (m *machine) run(script string) string {
	m.t.Helper()
	out, err := m.try(script)
	must(m.t, err)
	return out
}

func (m *machine) want(script, want string) {
	m.t.Helper()
	if got := m.run(script); got != want {
		m.t.Errorf("%s\ngot  %q\nwant %q", script, got, want)
	}
}

// put copies a file from this computer.
func (m *machine) put(from, to string) {
	m.t.Helper()
	f, err := os.Open(from)
	must(m.t, err)
	defer func() { _ = f.Close() }()
	_, err = m.within(commandTimeout, "cat > "+quote(to), f)
	must(m.t, err)
}

// restart is what a person does.
func (m *machine) restart() {
	m.t.Helper()
	old := m.run("cat /proc/sys/kernel/random/boot_id")
	_, _ = m.within(dialTimeout, "systemctl reboot", nil) // the answer can get lost
	_ = m.client.Close()
	m.connect(old)
}

// powerCut ends everything at once. What the system hasn't written to its disk
// yet is lost.
func (m *machine) powerCut() {
	m.t.Helper()
	old := m.run("cat /proc/sys/kernel/random/boot_id")
	m.order("system_reset", nil)
	_ = m.client.Close()
	m.connect(old)
}
