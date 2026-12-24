#!/usr/bin/env bash
# Builds the iPhone app from a clean checkout, without any secret and unsigned:
#
#   build/App.xcarchive      the archive
#   build/App.entitlements   what the signing step has to give to codesign; an
#                            unsigned archive does not carry it
#
# INSTALL_WAY=own-account: for testers who sign it with a free Apple account of their
# own, see app.config.js. Without it, or with `team`: for the team's certificate.
#
# Needs a Mac with Xcode 26 or newer (Apple asks for the iOS 26 SDK) and, when
# Node or CocoaPods are missing, Homebrew. The signed TestFlight build is the
# job `release` of .github/workflows/ios.yml.
set -euo pipefail
cd "$(dirname "$0")/.."

# scripts/ios-simulator.sh changes app.json for its test. Killed, it leaves that file behind.
if grep -q 'http://127.0.0.1:9' app.json; then
  echo "ios-build: app.json is still the one of a test: git checkout app.json" >&2
  exit 1
fi

export INSTALL_WAY=${INSTALL_WAY:-team}
case "$INSTALL_WAY" in
  team) apple=yes ;;
  own-account) apple=no ;;
  *) echo "ios-build: INSTALL_WAY is team or own-account, not $INSTALL_WAY" >&2; exit 1 ;;
esac

xcode=$(xcodebuild -version | awk 'NR == 1 { print int($2) }')
if [ "$xcode" -lt 26 ]; then
  echo "ios-build: Xcode 26 or newer is needed, xcode-select points to $xcode" >&2
  exit 1
fi
node=0
if command -v node >/dev/null; then node=$(node -p 'process.versions.node.split(".")[0]'); fi
if [ "$node" -lt 22 ]; then
  brew install node@22
  PATH="$(brew --prefix node@22)/bin:$PATH"
fi
command -v pod >/dev/null || brew install cocoapods

rm -rf ios build
npm ci
npx expo prebuild --platform ios --no-install --clean
# A higher number for each build, or an iPhone that has the app does not take the next
# one for newer. The rule is that of `release`: the time in UTC, 2026.1224.200.
read -r year day minute <<< "$(date -u +'%Y %m%d %H%M')"
build="$year.$((10#$day)).$((10#$minute))"
/usr/libexec/PlistBuddy -c "Set :CFBundleVersion $build" ios/*/Info.plist
python3 scripts/ios_podfile.py
(cd ios && pod install)

# The workspace has the schemes of all Pods too. The app's has its name.
workspace=$(ls -d ios/*.xcworkspace)
name=$(basename "$workspace" .xcworkspace)
xcodebuild archive \
  -workspace "$workspace" \
  -scheme "$name" \
  -configuration Release \
  -destination "generic/platform=iOS" \
  -archivePath build/App.xcarchive \
  CODE_SIGNING_ALLOWED=NO CODE_SIGNING_REQUIRED=NO CODE_SIGN_IDENTITY=""
cp "ios/$name/$name.entitlements" build/App.entitlements

# xcodebuild also ends with 0 when the archive holds no app, or one without
# its JavaScript.
app="build/App.xcarchive/Products/Applications/$name.app"
settings="$app/EXConstants.bundle/app.config"
for file in "$app/$name" "$app/main.jsbundle" "$app/Info.plist" "$settings"; do
  if [ ! -s "$file" ]; then
    echo "ios-build: $file is missing" >&2
    exit 1
  fi
done
# `pod install` writes this file again, with what the packages use.
if ! grep -q NSPrivacyCollectedDataTypeName "$app/PrivacyInfo.xcprivacy"; then
  echo "ios-build: the privacy manifest does not say what the app collects" >&2
  exit 1
fi
# A free account cannot sign an app that asks for Sign in with Apple, and without the
# permission the button only fails.
asks=yes shows=yes
grep -q com.apple.developer.applesignin build/App.entitlements || asks=no
if grep -q '"appleSignIn":false' "$settings"; then shows=no; fi
if [ "$asks $shows" != "$apple $apple" ]; then
  echo "ios-build: Sign in with Apple: permission $asks, button $shows, both have to be $apple" >&2
  exit 1
fi
has=$(/usr/libexec/PlistBuddy -c "Print :CFBundleVersion" "$app/Info.plist")
if [ "$has" != "$build" ]; then
  echo "ios-build: the app has the build number $has, not $build" >&2
  exit 1
fi
echo "ios-build: build/App.xcarchive is ready ($INSTALL_WAY, build $build)"
