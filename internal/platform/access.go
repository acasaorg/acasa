package platform

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// FirewallAdvice returns the command that opens a port, if a firewall of the
// distribution keeps other devices out. acasa never changes a firewall itself.
func FirewallAdvice(ctx context.Context, port int) string {
	ctx, stop := context.WithTimeout(ctx, 5*time.Second) // acasa runs already, so nobody waits for this
	defer stop()
	tcp := strconv.Itoa(port) + "/tcp"
	switch {
	case exec.CommandContext(ctx, "firewall-cmd", "--quiet", "--state").Run() == nil:
		if exec.CommandContext(ctx, "firewall-cmd", "--quiet", "--query-port="+tcp).Run() == nil { //nolint:gosec // a number
			return ""
		}
		if port == 80 && exec.CommandContext(ctx, "firewall-cmd", "--quiet", "--query-service=http").Run() == nil {
			return ""
		}
		return fmt.Sprintf("sudo firewall-cmd --permanent --add-port=%s && sudo firewall-cmd --reload", tcp)
	case ufwKeepsOut(ctx, tcp):
		return "sudo ufw allow " + tcp
	}
	return ""
}

func ufwKeepsOut(ctx context.Context, tcp string) bool {
	cmd := exec.CommandContext(ctx, "ufw", "status")
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	return err == nil && ufwBlocks(string(out), tcp)
}

// ufwBlocks reads lines such as "80/tcp   ALLOW   Anywhere".
func ufwBlocks(status, tcp string) bool {
	if !strings.Contains(status, "Status: active") {
		return false
	}
	port, _, _ := strings.Cut(tcp, "/")
	for line := range strings.Lines(status) {
		f := strings.Fields(line)
		if len(f) < 3 || f[1] != "ALLOW" {
			continue
		}
		ports, protocol, _ := strings.Cut(f[0], "/") // such as 80,443/tcp
		if f[0] == "Anywhere" || protocol != "udp" && slices.Contains(strings.Split(ports, ","), port) {
			return false
		}
	}
	return true
}

// labelRule is the name of acasa's rule in SELinux. A different rule needs a
// different name, because a server that has this one keeps it.
const labelRule = "acasa"

// KnowsLabels says whether SELinux has acasa's rule.
func KnowsLabels(ctx context.Context) (bool, error) {
	out, err := exec.CommandContext(ctx, "semodule", "--list-modules").Output()
	if err != nil {
		return false, fmt.Errorf("semodule: %w", err)
	}
	return slices.Contains(strings.Fields(string(out)), labelRule), nil
}

// TeachLabels gives SELinux the rule in a file called acasa.cil. SELinux then
// works out all of its rules again, which takes some seconds.
func TeachLabels(ctx context.Context, file string) error {
	return run(ctx, "semodule", "--install", file)
}

// ForgetLabels takes the rule away again.
func ForgetLabels(ctx context.Context) error {
	return run(ctx, "semodule", "--remove", labelRule)
}
