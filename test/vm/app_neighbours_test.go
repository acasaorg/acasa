package vm

import (
	"testing"
	"time"
)

// TestAppNeighbours looks at what must stay as it is: the files of an app when
// acasa-hostd starts again, and somebody's own project with the name of an app.
func TestAppNeighbours(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := bootWithMemory(t, system, 1536)
		m.put("../../.dev/releases/acasa-v99.1.0-linux-amd64.tar.gz", "/root/acasa.tar.gz")
		m.run("tar -C /root -xzf /root/acasa.tar.gz")
		m.owns(m.run(install))
		const data = home + "/apps/some-app/data"
		m.run("mkdir -p " + data + "; touch " + data + "/file; chown 1000:1001 " + data + "/file; systemctl restart acasa-hostd")
		m.want("stat -c '%u:%g' "+data+"/file", "1000:1001")
		m.run("rm -r " + home + "/apps/some-app")

		m.put("../../.dev/appctl-test", "/root/appctl")
		m.run("chmod 0700 /root/appctl; cat > /root/manifest.json <<'EOF'\n" + uptimeKumaManifestJSON + "\nEOF")
		m.run("cat > /root/compose.yaml <<'EOF'\n" + uptimeKumaComposeYAML + "EOF")
		_, err := m.within(10*time.Minute, "export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq --no-install-recommends docker.io; "+
			"[ -e /usr/bin/docker ] || apt-get install -y -qq docker-cli", nil)
		must(t, err)
		m.run(`mkdir /root/uptime-kuma; cd /root/uptime-kuma
			printf 'services:\n  mine:\n    image: docker.io/library/busybox:1.37\n    command: [sleep, infinity]\n' > compose.yaml
			/root/acasa/bin/acasa-compose up --detach 2>/dev/null`)
		const mine = "docker ps --quiet --no-trunc --filter label=com.docker.compose.service=mine"
		before := m.run(mine)
		if before == "" {
			t.Fatal("the other project doesn't run")
		}
		_, err = m.within(15*time.Minute, "/root/appctl install uptime-kuma 2.5.13 6 /root/manifest.json /root/compose.yaml", nil)
		must(t, err)
		m.want(mine, before)
		m.run("/root/appctl remove uptime-kuma")
		m.want(mine, before)
	})
}
