#!/usr/bin/env bash
# Builds the iPhone app from a clean checkout, without any secret and unsigned:
#
#   build/App.xcarchive      the archive
#   build/App.entitlements   what the signing step has to give to codesign; an
#                            unsigned archive does not carry it
#
# Needs a Mac with Xcode 26 or newer (Apple asks for the iOS 26 SDK) and, when
# Node or CocoaPods are missing, Homebrew. The signed TestFlight build is the
# job `release` of .github/workflows/ios.yml.
set -euo pipefail
cd "$(dirname "$0")/.."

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
for file in "$app/$name" "$app/main.jsbundle" "$app/Info.plist"; do
  if [ ! -s "$file" ]; then
    echo "ios-build: $file is missing" >&2
    exit 1
  fi
done
echo "ios-build: build/App.xcarchive is ready"
