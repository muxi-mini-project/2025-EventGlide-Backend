#!/usr/bin/env bash
# CI entry point; public host key must have been obtained through a trusted channel.
set -euo pipefail
export LC_ALL=C
umask 077
[[ ${VERSION:-} =~ ^[0-9a-f]{7}$ ]] || { echo 'Invalid commit version' >&2; exit 1; }
[[ ${SERVER:-} =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || { echo 'Invalid SSH host' >&2; exit 1; }
[[ -n ${EVENTGLIDE_DEPLOY_SSH_KEY:-} && -n ${EVENTGLIDE_DEPLOY_KNOWN_HOSTS:-} ]] ||
    { echo 'Deployment SSH key and pinned host key are required' >&2; exit 1; }
keys=$(mktemp -d)
trap 'rm -rf -- "$keys"' EXIT
printf '%s\n' "$EVENTGLIDE_DEPLOY_SSH_KEY" > "$keys/deploy_key"
printf '%s\n' "$EVENTGLIDE_DEPLOY_KNOWN_HOSTS" > "$keys/known_hosts"
unset EVENTGLIDE_DEPLOY_SSH_KEY EVENTGLIDE_DEPLOY_KNOWN_HOSTS
timeout --kill-after=15s 13m ssh -F /dev/null -i "$keys/deploy_key" \
    -o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=15 -o ServerAliveCountMax=4 \
    -o IdentitiesOnly=yes -o IdentityAgent=none -o StrictHostKeyChecking=yes -o HostKeyAlias=eventglide-ci-host -o UpdateHostKeys=no \
    -o UserKnownHostsFile="$keys/known_hosts" -o GlobalKnownHostsFile=/dev/null -o ClearAllForwardings=yes -T \
    -l eventglide-deploy -- "$SERVER" "deploy $VERSION"
