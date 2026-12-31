#!/bin/sh
# Builds audio2note and installs `audio2note runner` as a login item (launchd
# agent), so MacWhisper is available to the container. Safe to run again after
# an update. To remove it:
#   launchctl bootout gui/$(id -u)/audio2note.runner
#   rm ~/Library/LaunchAgents/audio2note.runner.plist
set -eu

label=audio2note.runner
root=$(cd "$(dirname "$0")/../.." && pwd)
bin="$HOME/.local/bin/audio2note"
plist="$HOME/Library/LaunchAgents/$label.plist"
log="$HOME/Library/Logs/audio2note-runner.log"

command -v mw >/dev/null || { echo "The mw command isn't installed. Install it from MacWhisper's settings first." >&2; exit 1; }
mkdir -p "$(dirname "$bin")" "$(dirname "$plist")" "$(dirname "$log")"
(cd "$root" && go build -o "$bin" .)

cat > "$plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$label</string>
  <key>ProgramArguments</key>
  <array><string>$bin</string><string>runner</string></array>
  <key>EnvironmentVariables</key>
  <dict><key>PATH</key><string>$(dirname "$(command -v mw)"):/usr/bin:/bin</string></dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$log</string>
  <key>StandardErrorPath</key><string>$log</string>
</dict>
</plist>
PLIST
plutil -lint -s "$plist"

launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
# bootout returns before the old process is gone; bootstrap fails until it is.
n=0
until launchctl bootstrap "gui/$(id -u)" "$plist" 2>/dev/null; do
  n=$((n + 1))
  [ "$n" -lt 10 ] || { echo "Couldn't start $label. Is another copy running?" >&2; exit 1; }
  sleep 1
done
echo "Runner installed. Log: $log"
