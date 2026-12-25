#!/usr/bin/env bash
# Builds the app for the simulator and walks through it twice, from a clean checkout and
# without any secret: .maestro/00-all.yaml signed out and with no server, then
# .maestro/20-signed-in.yaml against our own server code, started here with an empty
# database (api/testing/walk says what is real and what is played). Leaves
# build/simulator.tar.gz with
#
#   exit           0 when every flow passed, the server answered and the app did not crash
#   junit*.xml     the flows of the two walks
#   server/        what the server wrote
#   maestro/       Maestro's own record, with the pictures the flows took and one of
#                  the moment a flow failed
#   app.log        the app's log, and how iOS says that it ended
#   *.ips          the report of each crash of the app
#
# Ends with the number in `exit`. With RESULT_IN_FILE=yes it ends with 0 even if a flow
# failed, for a builder that brings nothing back from a failed command: whoever orders
# has to read `exit` then. When the app cannot be built or installed, the script fails either way.
#
# IPHONE=iPhone-17-Pro-Max takes that one instead of an iPhone 16 Pro: the pictures of the
# second walk then have the other size that the App Store wants.
#
# Needs a Mac with Xcode 26 or newer and, when Node, CocoaPods, Java, Go or PostgreSQL are
# missing, Homebrew.
set -euo pipefail
cd "$(dirname "$0")/.."
MAESTRO_VERSION=2.14.0
MAESTRO_SHA256=8ec4d45b57d8fe1cabac5063fba93fe8badd1b0768a01918be2c192b28b96500
# Where the app looks for its server. The 9 at the front is how a left-behind app.json is
# known, here and in ios-build.sh.
server=127.0.0.1:9180

xcode=$(xcodebuild -version | awk 'NR == 1 { print int($2) }')
if [ "$xcode" -lt 26 ]; then
  echo "ios-simulator: Xcode 26 or newer is needed, xcode-select points to $xcode" >&2
  exit 1
fi
node=0
if command -v node >/dev/null; then node=$(node -p 'process.versions.node.split(".")[0]'); fi
if [ "$node" -lt 22 ]; then
  brew install node@22
  PATH="$(brew --prefix node@22)/bin:$PATH"
fi
command -v pod >/dev/null || brew install cocoapods
# macOS has a `java` that only says where to get one.
if ! java -version >/dev/null 2>&1; then
  brew install openjdk@21
  JAVA_HOME="$(brew --prefix openjdk@21)/libexec/openjdk.jdk/Contents/Home"
  export JAVA_HOME PATH="$JAVA_HOME/bin:$PATH"
fi
command -v go >/dev/null || brew install go
if ! command -v initdb >/dev/null; then
  brew install postgresql@16
  PATH="$(brew --prefix postgresql@16)/bin:$PATH"
fi

rm -rf ios build
out=$PWD/build/simulator
mkdir -p "$out"
work=$(mktemp -d)
# After a run that was killed the changed file is still there.
if grep -q 'http://127.0.0.1:9' app.json; then
  echo "ios-simulator: app.json is still the one of a test: git checkout app.json" >&2
  exit 1
fi
cp app.json "$work/app.json"
phone=
walk=
cleanup() {
  set +e
  cp "$work/app.json" app.json
  [ -z "$walk" ] || kill "$walk" 2>/dev/null
  [ ! -d "$work/db" ] || pg_ctl -D "$work/db" -m immediate stop
  rm -rf "$work"
  [ -z "$phone" ] || { xcrun simctl shutdown "$phone"; xcrun simctl delete "$phone"; }
}
trap cleanup EXIT

curl -fsSL --retry 3 -o "$work/maestro.zip" \
  "https://github.com/mobile-dev-inc/maestro/releases/download/cli-$MAESTRO_VERSION/maestro.zip"
echo "$MAESTRO_SHA256  $work/maestro.zip" | shasum -a 256 -c -
unzip -q "$work/maestro.zip" -d "$work"
(cd api && go build -ldflags "-X main.linkedInWeb=http://$server -X main.linkedInAPI=http://$server" \
  -o "$work/bin/" ./services/vcard-api ./services/pass-signer ./services/linkedin-oauth ./testing/walk)

npm ci
# The flows make a card. Against the live API every run would leave a public test card
# behind that nobody can delete. Nothing listens on this port during the first walk; the
# screens in it work without a server.
sed -E 's#"(apiBase|cdnBase)": "[^"]*"#"\1": "http://'$server'"#' "$work/app.json" > app.json
test "$(grep -c "http://$server" app.json)" = 2
npx expo prebuild --platform ios --no-install --clean
python3 scripts/ios_podfile.py
(cd ios && pod install)

# The first start of a simulator on a fresh machine is slow until the libraries of iOS
# are prepared. Only a matter of speed.
xcrun simctl runtime dyld_shared_cache update --all || true
read -r type runtime < <(python3 - <<'PY'
import json, os, subprocess
def have(what):
    return json.loads(subprocess.check_output(['xcrun', 'simctl', 'list', what, '-j']))[what]
newest = max((r for r in have('runtimes') if r['isAvailable'] and r['name'].startswith('iOS')),
             key=lambda r: [int(n) for n in r['version'].split('.')])
fits = [t['identifier'] for t in newest['supportedDeviceTypes']]
wanted = os.environ.get('IPHONE', 'iPhone-16-Pro iPhone-17-Pro iPhone-16 iPhone-17').split()
print(next(f for w in wanted for f in fits if f.endswith('.' + w)), newest['identifier'])
PY
)
echo "ios-simulator: $type, $runtime"
phone=$(xcrun simctl create vcard-test "$type" "$runtime")

# The workspace has the schemes of all Pods too. The app's has its name. Nothing is said
# about signing: Xcode signs for this one machine, or the app could not use the keychain.
workspace=$(ls -d ios/*.xcworkspace)
name=$(basename "$workspace" .xcworkspace)
xcodebuild build \
  -workspace "$workspace" \
  -scheme "$name" \
  -configuration Release \
  -sdk iphonesimulator \
  -destination "platform=iOS Simulator,id=$phone" \
  -derivedDataPath "$work/derived" \
  ONLY_ACTIVE_ARCH=YES ARCHS=arm64
app="$work/derived/Build/Products/Release-iphonesimulator/$name.app"
for file in "$app/$name" "$app/main.jsbundle"; do
  if [ ! -s "$file" ]; then
    echo "ios-simulator: $file is missing" >&2
    exit 1
  fi
done

touch "$work/start"
xcrun simctl boot "$phone"
xcrun simctl bootstatus "$phone" -b
xcrun simctl install "$phone" "$app"
# Or iOS asks in the middle of a flow.
for what in photos camera contacts; do
  xcrun simctl privacy "$phone" grant "$what" io.dynolabs.vcard || true
done
xcrun simctl addmedia "$phone" assets/images/icon.png || true

# SpringBoard writes how the app ended.
xcrun simctl spawn "$phone" log stream --predicate "process == \"$name\" OR (process == \"SpringBoard\" AND eventMessage CONTAINS \"app<io.dynolabs.vcard>\" AND eventMessage CONTAINS \"Process exited\")" > "$out/app.log" 2>&1 &
log=$!
code=0
bad() {
  echo "ios-simulator: $1" >&2
  [ "$code" != 0 ] || code=1
}
# Its helper on the phone can take minutes to start on a cold machine.
export MAESTRO_CLI_NO_ANALYTICS=1 MAESTRO_DRIVER_STARTUP_TIMEOUT=600000
maestro=("$work/maestro/bin/maestro" --device "$phone" test --format=junit)
"${maestro[@]}" --output="$out/junit.xml" .maestro/00-all.yaml || code=$?

# Everything it needs is made for this run. The database can only be reached through a
# socket in a folder that only this user can open.
serve() {
  mkdir "$out/server" &&
    initdb -D "$work/db" -U walk -A trust -E UTF8 --locale=C > "$out/server/postgres.log" &&
    LC_ALL=C pg_ctl -D "$work/db" -l "$out/server/postgres.log" -o "-h '' -k $work -p 5432" -w start || return 1
  DATABASE_URL="postgres://walk@/postgres?host=$work" "$work/bin/walk" \
    -listen "$server" -bin "$work/bin" -logs "$out/server" -phone "$phone" > "$out/server/walk.log" 2>&1 &
  walk=$!
  curl -fsS --retry 60 --retry-delay 1 --retry-connrefused "http://$server/walk/ready"
}
if serve; then
  # Some of the pictures are for the App Store.
  xcrun simctl status_bar "$phone" override --time 9:41 --batteryState charged --batteryLevel 100 \
    --cellularMode active --cellularBars 4 --wifiBars 3 || true
  "${maestro[@]}" --output="$out/junit-signed-in.xml" -e WALK="http://$server" .maestro/20-signed-in.yaml ||
    bad "the signed-in walk did not pass"
  kill "$walk" || bad "the server ended before the walk did"
else
  bad "the server never answered"
fi
# Ends the app, so that one such line has to be there whatever the flows did.
xcrun simctl terminate "$phone" io.dynolabs.vcard || true
sleep 5
kill "$log" || bad "the log ended before the flows did"
if [ -d ~/.maestro/tests ]; then cp -R ~/.maestro/tests "$out/maestro"; fi
# The flows can pass although the app crashed: a later one starts it again. Stopped by a
# flow it ends with runningboard(15) code:0, by the line above with force-quit. Everything
# else is a crash: a signal, a missing permission text or library, no answer in time.
if grep 'Process exited:' "$out/app.log" | grep -v -E 'domain:(runningboard\(15\) code:0|frontboard\(10\) code:force-quit\(0xfbfbfbfb\))>' ||
  grep -m 10 'Terminating app due to uncaught exception' "$out/app.log"; then
  bad "the app crashed"
  # The report says where. macOS took 45 seconds to write one.
  for _ in $(seq 60); do
    find ~/Library/Logs/DiagnosticReports -name "$name*.ips" -newer "$work/start" -exec cp {} "$out" \; || true
    if ls "$out"/*.ips 2>/dev/null; then break; fi
    sleep 2
  done
fi
# No log, no report: no pass. (The log's first line repeats the filter above.)
grep -q "$name: " "$out/app.log" || bad "the app wrote no log"
grep -q 'Process exited:' "$out/app.log" || bad "iOS does not say how the app ended: a crash would not be seen"
for file in "$out/junit.xml" "$out/junit-signed-in.xml"; do
  grep -q '<testcase' "$file" || bad "Maestro reports no flow in ${file##*/}"
  if grep -q 'failures="[1-9]' "$file"; then bad "Maestro reports a failure in ${file##*/}"; fi
done
echo "$code" > "$out/exit"
tar -czf build/simulator.tar.gz -C build simulator
echo "ios-simulator: ended with $code"
if [ "${RESULT_IN_FILE:-}" = yes ]; then exit 0; fi
exit "$code"
