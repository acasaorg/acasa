#!/usr/bin/env python3
"""Stops Antigravity from running commands that can erase this PC.

Reads the planned tool call as JSON and answers with a decision. Anything
unexpected is refused. The same commands are blocked in .claude/settings.json
and opencode.json.
"""

import json
import re
import sys

BLOCKED = re.compile(
    r"(?<![\w.-])(sudo(edit)?|mkfs(\.\w+)?|wipefs|sfdisk|parted|dd|mount(\.[\w-]+)?|btrfs\s+(-\S+\s+(\S+\s+)?){0,4}[db][a-z]*)(?![\w.-])"
)


def decide(text: str) -> dict[str, str]:
    try:
        args = json.loads(text)["toolCall"]["args"]
        parts = [args[name] for name in ("CommandLine", "Input") if name in args]
        if not parts or not all(isinstance(part, str) for part in parts):
            raise ValueError("no command")
        command = "\n".join(parts)
    except (ValueError, KeyError, TypeError, AttributeError):
        return {"decision": "deny", "reason": "The disk command block could not read this call."}
    # Antigravity runs the command when this script takes too long.
    if len(command) > 20_000:
        return {"decision": "deny", "reason": "This command is too long to check. Put it in a file."}
    # Quotes and backslashes don't change which program a shell starts.
    found = BLOCKED.search(re.sub(r"[\"'\\]", "", command))
    if found:
        return {
            "decision": "deny",
            "reason": f"'{found[0]}' is never run on this PC. Use a test VM, or give the command to the developer.",
        }
    return {"decision": "allow"}


def test() -> None:
    def call(command: str) -> str:
        return json.dumps({"toolCall": {"name": "run_command", "args": {"CommandLine": command}}})

    refused = [
        "sudo ls", "mkfs.ext4 /dev/sda", "/usr/sbin/mkfs.btrfs x", "wipefs -a x", "sfdisk x", "parted x", "dd if=a of=b",
        "mount x y", "btrfs device add x", "btrfs  balance start x", "btrfs dev add x", "btrfs bal start x", "btrfs -q device add x",
        "btrfs --log quiet device add x", "mount.nfs x y", "sudoedit x", "x" * 20_001,
        "make check && sudo rm x", "true;dd if=a", "s\\udo ls",
        "'mount' x", "$(mount)", "sh -c 'dd if=a'",
    ]
    allowed = ["make check", "git add -A", "go test ./...", "ls mounts", "bun add x", "btrfs filesystem df /", "umount-x",
        "btrfs" + " -/btrfs" * 2000]
    wrong = [c for c in refused if decide(call(c))["decision"] != "deny"]
    wrong += [c for c in allowed if decide(call(c))["decision"] != "allow"]
    wrong += [t for t in ("", "{}", "[]", "null", '{"toolCall": 1}', '{"toolCall": {"args": {}}}',
        '{"toolCall": {"args": {"command": "dd if=a"}}}',
        '{"toolCall": {"args": {"CommandLine": ["dd"], "Input": "x"}}}') if decide(t)["decision"] != "deny"]
    if wrong:
        sys.exit(f"wrong decision for: {[w[:80] for w in wrong]}")
    print(f"disk command block: {len(refused) + len(allowed) + 8} cases ok")


if __name__ == "__main__":
    if sys.argv[1:] == ["--test"]:
        test()
    else:
        print(json.dumps(decide(sys.stdin.read())))
