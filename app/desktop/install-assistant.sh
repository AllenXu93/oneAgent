#!/bin/sh
# First install only. Never replace a running app, login item or its state.
set -eu
umask 077
src=${1:?path to the signed oneAgent.app}
app="$HOME/Applications/oneAgent 助理.app"
label=com.allenxu.oneagent.assistant
plist="$HOME/Library/LaunchAgents/$label.plist"
logs="$HOME/Library/Logs/oneAgent"
if [ -e "$app" ] || [ -e "$plist" ]; then
  echo "已有助理应用或启动项，保留原文件。" >&2
  exit 1
fi
codesign --verify --deep --strict "$src"
test -x "$src/Contents/Resources/bin/oneagent-assistant"
test -f "$src/Contents/Resources/assistant/src/main.mjs"
node -e 'const [major,minor]=process.versions.node.split(".").map(Number); if(major<22 || (major===22 && minor<19)) throw Error("Node 22.19+ required")'
mkdir -p "$HOME/Applications" "$HOME/Library/LaunchAgents" "$logs"
ditto "$src" "$app"
codesign --verify --deep --strict "$app"
plutil -create xml1 "$plist"
plutil -insert Label -string "$label" "$plist"
plutil -insert ProgramArguments -json '[]' "$plist"
plutil -insert ProgramArguments.0 -string "$app/Contents/Resources/bin/oneagent-assistant" "$plist"
plutil -insert EnvironmentVariables -json '{}' "$plist"
plutil -insert EnvironmentVariables.PATH -string "$(dirname "$(command -v node)"):/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin" "$plist"
plutil -insert KeepAlive -bool YES "$plist"
plutil -insert RunAtLoad -bool YES "$plist"
plutil -insert ThrottleInterval -integer 10 "$plist"
plutil -insert StandardErrorPath -string "$logs/assistant.log" "$plist"
plutil -insert StandardOutPath -string "$logs/assistant.log" "$plist"
plutil -lint "$plist"
launchctl bootstrap "gui/$(id -u)" "$plist"
