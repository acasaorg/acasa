#!/usr/bin/env python3
"""Runs only the checks that a change can affect, for use while working.

`make check` stays the rule before a push. This compares the files with the last
common commit of HEAD and origin/main, also those that aren't committed yet.
Anything that isn't listed here runs all of `make check`.
"""

import json
import os
import re
import subprocess
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path, PurePosixPath
from typing import NamedTuple

ROOT = Path(__file__).resolve().parent.parent
MODULES = [".", "sdk", "providers/wireguard", "providers/tailscale", "providers/pangolin", "providers/netbird"]
# Fast, and a change to any file can break them: a doc may link to it or name it.
ALWAYS = ["check-links", "check-merged", "check-secrets"]
GO = ["check-licenses"]
WEB = ["check-web-format", "check-web-lint", "check-web-types", "check-web-test", "check-web-build", "check-generated"]
# Files that decide how things are checked or built.
DECIDES = re.compile(r"""
    Makefile | tools/.* | \..* | .*/\..* | (.*/)?go\.(mod|sum|work|work\.sum) | mise\..*
    | buf(\.gen)?\.yaml | sqlc\.yaml | web/[^/]+ | web/(.+/)?(package|tsconfig[^/]*)\.json""", re.VERBOSE)  # fmt: skip
# Tests that read files of another folder. test() notices when one is missing.
READ_BY = [
    ("internal/hostd/", "internal/backup"), ("install/", "internal/release"), ("install/", "internal/installer"),
    ("api/", "internal/api/openapi"), ("sdk/", "sdk"),
]  # fmt: skip


class Package(NamedTuple):
    folder: str  # from the top of the repository
    module: str
    path: str
    needs: frozenset[str]  # import paths, also of its tests
    embeds: frozenset[str]


class Plan(NamedTuple):
    everything: str  # why, or ""
    targets: list[str]
    packages: list[Package]


def plan(files: list[str], packages: list[Package]) -> Plan:
    targets, folders = set(ALWAYS), {"docs"}  # the docs tests look at all folders
    known = {p.folder for p in packages}
    by_embed = {name: p.folder for p in packages for name in p.embeds}
    for name in files:
        path = PurePosixPath(name)
        hit = False
        if name.endswith(".md") or name.startswith((".agents/skills/", ".claude/skills/")):
            hit = True
            if name == "THIRD_PARTY_NOTICES.md":
                targets.add("check-licenses")
        if name in by_embed:
            folders.add(by_embed[name])
            hit = True
        if "/testdata/" in name:
            owner = name.split("/testdata/")[0]
            if owner not in known:
                return Plan(f"no package for {name}", [], [])
            folders.add(owner)
            hit = True
        elif path.suffix == ".go":
            if str(path.parent) not in known:
                return Plan(f"no package for {name}", [], [])
            folders.add(str(path.parent))
            targets.update(GO)
            hit = True
            if name.endswith("_test.go"):
                targets.add("check-changed-plan")  # it may read another folder
            if "/store/" in name:
                targets.add("check-queries")
            if name.endswith(".pb.go"):
                targets.update(("check-proto", "check-generated"))
        for start, reader in READ_BY:
            if name.startswith(start):
                folders.add(reader)
        if name.startswith("db/"):
            targets.add("check-queries")
            hit = hit or name.startswith("db/queries/")
        elif name.startswith("proto/"):
            targets.update(("check-proto", "check-generated", "check-licenses"))
            hit = True
        elif name.startswith("install/"):
            targets.add("check-shell")
            hit = True
        elif name.startswith("internal/texts/data/") or name == "internal/brand/brand.json":
            targets.update(WEB)
        elif name.startswith(("web/src/", "web/e2e/", "web/public/", "web/client-generator/", "design/")) or name == "api/openapi.json":
            targets.update(WEB)
            hit = True
        if not hit or DECIDES.fullmatch(name) and not name.startswith((".agents/skills/", ".claude/skills/")):
            return Plan(f"{name} can affect every check" if hit or DECIDES.fullmatch(name) else f"nothing is known about {name}", [], [])
    if missing := folders - known:
        return Plan(f"go doesn't list {', '.join(sorted(missing))}", [], [])
    changed = {p.path for p in packages if p.folder in folders}
    affected = [p for p in packages if p.path in changed or p.needs & changed]
    if any(p.folder == "internal/api/openapi" for p in affected):
        targets.add("check-generated")
    return Plan("", sorted(targets), affected)


def list_packages() -> list[Package]:
    def of(module: str) -> list[Package]:
        out = subprocess.run(
            ["go", "list", "-e", "-deps", "-test", "-json=ImportPath,Dir,Deps,ForTest,Standard,EmbedFiles,TestEmbedFiles,XTestEmbedFiles,Module", "./..."],
            cwd=ROOT / module, env=os.environ | {"GOWORK": "off", "PWD": str(ROOT / module)}, capture_output=True, text=True, check=True,
        ).stdout  # fmt: skip
        found: dict[str, Package] = {}
        needs: dict[str, set[str]] = {}
        decoder, at = json.JSONDecoder(), 0
        while at < len(out.rstrip()):
            p, at = decoder.raw_decode(out, at)
            at += len(out[at:]) - len(out[at:].lstrip())
            plain = p["ImportPath"].split(" ")[0].removesuffix(".test")
            if p.get("Standard") or not (p.get("Dir") or "").startswith(f"{ROOT}/") or "node_modules" in p["Dir"]:
                continue
            # A test has an entry of its own, with everything that the test needs.
            needs.setdefault(plain, set()).update(d.split(" ")[0] for d in p.get("Deps") or [])
            if " " in p["ImportPath"] or p["ImportPath"].endswith(".test"):
                continue
            if Path(p["Module"]["Dir"]) != (ROOT / module).resolve():
                continue  # it belongs to another module, which has its own turn
            folder = str(PurePosixPath(p["Dir"]).relative_to(ROOT))
            embeds = [f"{folder}/{f}" for k in ("EmbedFiles", "TestEmbedFiles", "XTestEmbedFiles") for f in p.get(k) or []]
            found[plain] = Package(folder, module, plain, frozenset(), frozenset(embeds))
        return [p._replace(needs=frozenset(needs[p.path])) for p in found.values()]

    with ThreadPoolExecutor() as pool:
        return [p for some in pool.map(of, MODULES) for p in some]


def git(*args: str) -> str:
    return subprocess.run(["git", *args], cwd=ROOT, capture_output=True, text=True, check=True).stdout


def changed_files() -> list[str]:
    base = git("merge-base", "origin/main", "HEAD").strip()
    names = git("diff", "--name-only", "--no-renames", "-z", base) + git("ls-files", "--others", "--exclude-standard", "-z")
    return sorted({name for name in names.split("\0") if name})


def run(job: tuple[str, list[str], str]) -> bool:
    name, command, folder = job
    start = time.monotonic()
    env = os.environ | {"GOWORK": "off"} if command[0] != "make" else None
    done = subprocess.run(command, cwd=ROOT / folder, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    good = done.returncode == 0
    print(f"{'ok    ' if good else 'FAILED'} {time.monotonic() - start:5.1f} s  {name}" + ("" if good else "\n" + done.stdout), flush=True)
    return good


def main() -> int:
    try:
        files = changed_files()
    except subprocess.CalledProcessError:
        print("origin/main isn't here to compare with, so everything runs.", flush=True)
        return subprocess.run(["make", "check"], cwd=ROOT).returncode
    if not files:
        print("Nothing changed since the last common commit with origin/main.")
        return 0
    try:
        packages = list_packages()
        todo = plan(files, packages)
    except subprocess.CalledProcessError as err:
        todo = Plan(f"go can't list the packages: {err.stderr.strip()[:300]}", [], [])
    if todo.everything:
        print(f"Everything runs: {todo.everything}.", flush=True)
        return subprocess.run(["make", "check"], cwd=ROOT).returncode

    jobs = [(name, ["make", name], ".") for name in todo.targets]
    for module in MODULES:
        folders = [f"./{PurePosixPath(p.folder).relative_to(module)}" for p in todo.packages if p.module == module]
        if folders:
            label = f"{module}: {len(folders)} packages"
            jobs += [
                (f"go test, {label}", ["go", "test", *folders], module),
                (f"go lint, {label}", ["golangci-lint", "run", "--allow-parallel-runners", *folders], module),
                (f"go format, {label}", ["golangci-lint", "fmt", "--diff", *folders], module),
                (f"go mod tidy, {module}", ["go", "mod", "tidy", "-diff"], module),
            ]
    every = re.search(r"^CHECKS := ((?:.*\\\n)*.*)$", (ROOT / "Makefile").read_text(), re.MULTILINE)
    in_parts = {"check-go-test", "check-go-lint", "check-go-format", "check-go-modules"}
    skipped = [t for t in (every[1] if every else "").replace("\\", "").split() if t not in todo.targets and t not in in_parts]
    print(f"{len(files)} files changed since the last common commit with origin/main.")
    print("Runs:    " + " ".join(todo.targets))
    print(f"Go:      {len(todo.packages)} of {len(packages)} packages: " + " ".join(p.folder for p in todo.packages))
    print("Skipped: " + " ".join(skipped) + ", and the other Go packages", flush=True)
    with ThreadPoolExecutor(4) as pool:
        good = all(list(pool.map(run, jobs)))
    print("Run `make check` before you push." if good else "Something failed, see above.")
    return 0 if good else 1


def test() -> None:
    def package(folder: str, *needs: str, module: str = ".", embeds: tuple[str, ...] = ()) -> Package:
        return Package(folder, module, folder, frozenset(needs), frozenset(embeds))

    world = [
        package("docs"), package("db", embeds=("db/migrations/1.sql",)), package("internal/database", "db"),
        package("internal/api", "internal/database", "db"), package("internal/api/openapi", "internal/api", "internal/database", "db"),
        package("internal/apps"), package("internal/hostd"), package("internal/backup"), package("internal/release"), package("internal/installer"),
        package("sdk", module="sdk"), package("sdk/deep", module="sdk"), package("providers/wireguard", "sdk/deep", module="providers/wireguard"),
        package("internal/texts", embeds=("internal/texts/data/en.json",)),
    ]  # fmt: skip
    web = set(WEB)
    cases: list[tuple[str, set[str], set[str]]] = [
        ("docs/a.md", set(), set()),
        (".claude/skills/x", set(), set()),
        ("THIRD_PARTY_NOTICES.md", {"check-licenses"}, set()),
        ("internal/apps/a.go", set(GO), {"internal/apps"}),
        ("internal/apps/testdata/deep/a.yaml", set(), {"internal/apps"}),
        ("internal/database/a.go", {*GO, "check-generated"}, {"internal/database", "internal/api", "internal/api/openapi"}),
        ("db/migrations/1.sql", {"check-queries", "check-generated"}, {"db", "internal/database", "internal/api", "internal/api/openapi"}),
        ("db/queries/a.sql", {"check-queries"}, set()),
        ("sdk/deep/a.go", set(GO), {"sdk", "sdk/deep", "providers/wireguard"}),
        ("internal/hostd/a.go", set(GO), {"internal/hostd", "internal/backup"}),
        ("install/units/a.service", {"check-shell"}, {"internal/release", "internal/installer"}),
        ("internal/apps/a_test.go", {*GO, "check-changed-plan"}, {"internal/apps"}),
        ("internal/texts/data/en.json", web, {"internal/texts"}),
        ("web/src/a.tsx", web, set()),
        ("design/tokens.json", web, set()),
        ("api/openapi.json", web, {"internal/api/openapi"}),
        ("proto/a.proto", {"check-proto", "check-generated", "check-licenses"}, set()),
    ]
    for name, targets, folders in cases:
        got = plan([name], world)
        if got.everything or set(got.targets) != targets | set(ALWAYS) or {p.folder for p in got.packages} != folders | {"docs"}:
            sys.exit(f"wrong plan for {name}: {got}")
    full = ["Makefile", "go.mod", "providers/wireguard/go.sum", "mise.toml", ".golangci.yml", "web/package.json", "web/vite.config.ts",
        "web/embed.go", "tools/check-changed.py", "tools/check-licenses/main.go", ".agents/hooks.json", "sqlc.yaml", "LICENSE", "new/thing.txt",
        "internal/apps/notes.txt", "internal/gone/a.go", "web/src/.hidden", "db/migrations/2.sql", "web/client-generator/package.json"]  # fmt: skip
    for name in full:
        if not plan(["docs/a.md", name], world).everything:
            sys.exit(f"{name} has to run everything")
    for file in git("ls-files", "--cached", "--others", "--exclude-standard", "*_test.go").split():
        if file.startswith(("test/vm/", "docs/")):  # not in make check, and always run
            continue
        folder = ROOT / Path(file).parent
        code = (ROOT / file).read_text() if (ROOT / file).exists() else ""
        joined = ["/".join(re.findall(r'"([^"]*)"', names)) for names in re.findall(r'Join\(((?:"[^"]*"(?:, )?)+)', code)]
        for text in re.findall(r'"(\.\./[\w./*-]+)"', code) + [t for t in joined if t.startswith("../")]:
            # Only what exists is read. bin is built, and ../../.. is for make, whose file runs everything.
            there = [p.relative_to(ROOT) for p in folder.glob(text) if p.resolve().is_relative_to(ROOT) and p.resolve() != ROOT]
            if there and there[0].resolve().relative_to(ROOT).parts[0] != "bin" and not any(
                f"{there[0].resolve().relative_to(ROOT)}/".startswith(start) and str(Path(file).parent) == reader for start, reader in READ_BY
            ):  # fmt: skip
                sys.exit(f"{file} reads {text}, so READ_BY in tools/check-changed.py needs its folder")
    print(f"check-changed: {len(cases) + len(full)} cases ok")


if __name__ == "__main__":
    os.chdir(ROOT)
    if sys.argv[1:] == ["--test"]:
        test()
    else:
        sys.exit(main())
