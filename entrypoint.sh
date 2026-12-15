#!/bin/sh
# Replace placeholders in .rsc script with env values
# Uses .orig copy to support container restarts and config changes
[ ! -f /mikrotik/remote-hook.rsc.orig ] && cp /mikrotik/remote-hook.rsc /mikrotik/remote-hook.rsc.orig
cp /mikrotik/remote-hook.rsc.orig /mikrotik/remote-hook.rsc

if [ -n "$HOST_IP" ]; then
    sed -i "s|your-server|${HOST_IP}|g" /mikrotik/remote-hook.rsc
fi
if [ -n "$AUTH_TOKEN" ] && ! printf '%s' "$AUTH_TOKEN" | grep -Eq '^[A-Za-z0-9._~+=-]+$'; then
    echo "WARN: AUTH_TOKEN has characters unsafe for RouterOS (allowed: A-Z a-z 0-9 . _ ~ + = -);" >&2
    echo "WARN: the served remote-hook.rsc would be broken on the router - use a different token" >&2
fi
if [ -n "$AUTH_TOKEN" ]; then
    escaped_token=$(printf '%s' "$AUTH_TOKEN" | sed 's/[&|\\/"]/\\&/g')
    sed -i "s|:local token \"\"|:local token \"${escaped_token}\"|g" /mikrotik/remote-hook.rsc
fi
exec /hook-server
