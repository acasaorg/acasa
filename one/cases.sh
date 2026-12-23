#!/usr/bin/env bash
# The good file must be accepted and every bad one refused.
cd "$(dirname "$0")" || exit 1
python3 cases.py
CGO_ENABLED=0 go build -o guard . || exit 1
failed=0
for f in t/good.yaml t/bad-*.yaml; do
  name=$(basename "$f")
  if answer=$(./guard "$f" "t/out-$name" 2>&1); then ok=yes; else ok=no; fi
  echo "$name: $answer"
  case "$name$ok" in good.yamlyes | bad-*no) ;; *) failed=1; echo "  WRONG" ;; esac
done
exit $failed
