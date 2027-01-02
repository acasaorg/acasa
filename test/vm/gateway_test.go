package vm

import "testing"

// TestGateway opens an app through acasad as it is installed: with a port from
// systemd, as its own user and with its limits.
func TestGateway(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withRelease(t, system)
		const name, phrase = "Ana", "seven quiet windows at night"
		const serve = "systemd-run --quiet --unit=app python3 -m http.server 9000 --bind 127.0.0.1 --directory /root/app && " +
			"curl -sS --max-time 10 --retry 10 --retry-connrefused -o /dev/null http://127.0.0.1:9000/" // until it runs
		if got := m.send("setup", "code", codeIn(t, m.run(install)), "name", name, "password", phrase); got != "200" {
			t.Fatalf("setup answers %s", got)
		}
		// A small web server in place of an app. Nothing is installed here, so the
		// test writes it into the database while acasad is off.
		m.run("mkdir /root/app && echo photos > /root/app/index.html && " + serve)
		m.run("systemctl stop acasad.socket acasad.service")
		m.run("runuser -u acasa -- python3 -c " + quote(`import sqlite3
db = sqlite3.connect("`+home+`/core/acasa.db")
db.execute("INSERT INTO apps (id, port, target, open) VALUES ('photos', 8100, '127.0.0.1:9000', 1)")
db.commit()`))
		// acasa-hostd knows it too. Otherwise acasad forgets it when it starts.
		m.run("mkdir -p " + home + "/apps/photos/.acasa && echo " + quote(`{"format": 1, "app": "photos", "version": "1.0.0", "secrets": {}, "ever_finished": true}`) + " > " + home + "/apps/photos/.acasa/app.json")
		m.run("systemctl start acasad.socket acasad.service")

		const app = "curl -sS --max-time 10 --retry 10 --retry-connrefused http://10.0.2.15:8100/"
		m.want(app, `{"code":"signed_out"}`)
		m.want(app+" -o /dev/null -H 'Accept: text/html' -w '%{http_code} %{redirect_url}'", "303 http://10.0.2.15/?app=photos")
		m.run("curl -sS --max-time 10 -c /root/cookies -o /dev/null http://10.0.2.15/api/v1/session -H 'Content-Type: application/json' --data " + quote(`{"name": "`+name+`", "password": "`+phrase+`"}`))
		m.want(app+" -b /root/cookies", "photos")

		m.restart()
		m.run(serve)
		m.want(app+" -b /root/cookies", "photos")
	})
}
