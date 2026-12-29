#!/bin/sh
# Starts the screen, the egress proxy, Chromium and the live view inside one container.
set -eu
export DISPLAY=:0
mkdir -p /tmp/out /profile
chown -R browser:browser /profile /tmp/out
# Left by a container that was killed: Chromium would refuse the profile.
rm -f /profile/Singleton*

# Only ever called with &, so exec replaces that subshell and $! is the program itself.
as() { exec setpriv --reuid=browser --regid=browser --init-groups env HOME=/home/browser "$@"; }

printf '%s' "$OB_VNC_PASSWORD" > /tmp/vncpass
chown browser /tmp/vncpass && chmod 400 /tmp/vncpass
unset OB_VNC_PASSWORD

as Xvfb :0 -screen 0 1366x768x24 -nolisten tcp &
as orbit-browser egress &
for i in $(seq 1 50); do [ -e /tmp/.X11-unix/X0 ] && break; sleep 0.1; done
as openbox >/dev/null 2>&1 &
as x11vnc -display :0 -forever -shared -localhost -rfbport 5900 -passwdfile /tmp/vncpass -quiet >/dev/null 2>&1 &
as websockify --web /usr/share/novnc 0.0.0.0:6080 127.0.0.1:5900 >/dev/null 2>&1 &

browser=""
# A plain stop still asks Chromium to close first, so that it writes its cookies.
trap 'orbit-browser quit 2>/dev/null; wait "$browser" 2>/dev/null; exit 0' TERM INT

flags=""
[ -n "${OB_NO_SANDBOX:-}" ] && flags="--no-sandbox"
[ -n "${OB_LOCALE:-}" ] && flags="$flags --lang=$OB_LOCALE --accept-lang=$OB_LOCALE"
# <-loopback> sends loopback requests to the proxy too, which refuses them: a page
# can then not reach the debugging port.
while :; do
  as chromium $flags \
    --user-data-dir=/profile --remote-debugging-port=9222 \
    --proxy-server=http://127.0.0.1:3128 --proxy-bypass-list='<-loopback>' \
    --force-webrtc-ip-handling-policy=disable_non_proxied_udp --disable-quic \
    --window-position=0,0 --window-size=1366,768 \
    --no-first-run --no-default-browser-check --password-store=basic --hide-crash-restore-bubble \
    about:blank &
  browser=$!
  # A clean exit was asked for. A crash starts it again.
  wait "$browser" && exit 0
  sleep 1
done
