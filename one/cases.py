"""Writes the test files for spike 1 into the folder t."""
import pathlib

t = pathlib.Path(__file__).parent / "t"
t.mkdir(exist_ok=True)
(t / "good.yaml").write_text("""name: demo
services:
  web:
    image: busybox:1.38
    command: ["sh", "-c", "printf '%s|%s|%s' \\"$$A\\" \\"$$B\\" \\"$$E\\" > /data/seen; exec sleep 600"]
    environment: {A: "costs $$5", B: "$${EVIL:-/etc}", E: "012"}
    labels: {"k$$ey": "v$$w"}
    volumes: ["data:/data"]
    healthcheck: {test: "test -s /data/seen", interval: 1s, retries: 20}
    restart: unless-stopped
volumes: {data: {}}
""")
service = {
    "novalue": "environment: [EVIL, PWD]",
    "envfile": "env_file: [./v.env]",
    "labelfile": "label_file: [./l.env]",
    "provider": "provider: {type: evil}",
    "privileged": "privileged: true",
    "pid": "pid: host",
    "socket": "use_api_socket: true",
    "build": "build: .",
    "hostnet": "network_mode: host",
    "device": 'devices: ["/dev/sda:/dev/sda"]',
    "prestart": 'pre_start: [{command: ["true"]}]',
    "extends": "extends: {file: other.yaml, service: base}",
    "variable": 'user: "${EVIL}"',
}
for name, line in service.items():
    (t / f"bad-{name}.yaml").write_text(f"name: demo\nservices:\n  web:\n    image: busybox:1.38\n    {line}\n")
whole = {
    "config": "configs: [c]}\nconfigs: {c: {file: /etc/passwd}}\n",
    "secret": "secrets: [c]}\nsecrets: {c: {environment: EVIL}}\n",
    "volume": "init: true}\nvolumes: {v: {driver_opts: {type: none, o: bind, device: /}}}\n",
    "include": "init: true}\ninclude: [other.yaml]\n",
}
for name, rest in whole.items():
    (t / f"bad-{name}.yaml").write_text("name: demo\nservices:\n  web: {image: busybox, " + rest)
for name in (".env", "v.env", "l.env"):
    (t / name).write_text("EVIL=/root-from-dotenv\n")
(t / "other.yaml").write_text("services:\n  base: {image: busybox, privileged: true}\n  o: {image: busybox}\n")
