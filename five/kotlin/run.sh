#!/usr/bin/env bash
# usage: run.sh <openapi.json>. Needs Java and Gradle, and the sample server running.
set -euo pipefail
cd "$(dirname "$0")"
jar=openapi-generator-cli-7.28.0.jar
[ -f $jar ] || curl -fsSO https://repo1.maven.org/maven2/org/openapitools/openapi-generator-cli/7.28.0/$jar
echo "a10cb96f3df8ce586151cb1dc8d6b00d566a0a8a  $jar" | sha1sum -c -
out=out-$(basename "$1" .json)
java -jar $jar generate -i "$1" -g kotlin -o "$out" \
  --additional-properties=serializationLibrary=kotlinx_serialization,enumUnknownDefaultCase=true,dateLibrary=java8 >gen.log 2>&1 || { tail -20 gen.log; exit 1; }
grep -iE 'warn|3\.1|beta' gen.log | cut -c1-200 | sort -u | head -5
cp Main.kt "$out/src/main/kotlin/"
cd "$out"
grep -nE 'plugins|kotlin_version|id |application' build.gradle | head
cat >>build.gradle <<'E'
apply plugin: 'application'
application { mainClass = 'MainKt' }
E
grep -rn 'fun getFolder(\|val propertySize\|val size' src/main/kotlin/org | head -4 | cut -c1-220
gradle --no-daemon --console=plain -q run 2>&1 | grep -vE '^w: |^$' | tail -40
